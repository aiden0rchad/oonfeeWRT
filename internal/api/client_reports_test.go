package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

const (
	clientA = "aa:bb:cc:00:00:0a"
	clientB = "aa:bb:cc:00:00:0b" // wired: in the inventory, never in a hostapd line
	clientC = "aa:bb:cc:00:00:0c"
)

type presenceFixture struct {
	h         *harness
	t0        time.Time
	ap1, ap2  int64
	gateway   int64
	ap1Before int64 // AP1's span to 3h30
	ap2Whole  int64
	minute    int64
}

// seedPresence builds a four-hour period over two access points and a gateway
// whose logs the controller reads, with log gaps: the gateway's log is broken
// from 2h30 to 2h45 and AP1's from 3h30 to 3h40.
func seedPresence(t *testing.T) presenceFixture {
	t.Helper()
	h := newHarness(t)
	h.setup()
	t0 := reportNow.Add(-4 * time.Hour)
	h.srv.Now = func() time.Time { return reportNow.Add(time.Minute) }
	f := presenceFixture{h: h, t0: t0, minute: 60_000}
	adopted := t0.Add(-48 * time.Hour).Unix()
	f.ap1 = reportDevice(t, h, "aa:bb:cc:00:01:01", "Hall AP", adopted).ID
	f.ap2 = reportDevice(t, h, "aa:bb:cc:00:01:02", "Office AP", adopted).ID
	f.gateway = reportDevice(t, h, "aa:bb:cc:00:01:03", "Gateway", adopted).ID
	f.ap1Before = f.span(f.ap1, -60, 210)
	f.span(f.ap1, 220, 240)
	f.ap2Whole = f.span(f.ap2, -60, 240)
	f.span(f.gateway, -60, 150)
	f.span(f.gateway, 165, 240)
	return f
}

func (f presenceFixture) at(minutes float64) int64 {
	return f.t0.UnixMilli() + int64(minutes*float64(f.minute))
}

// span records a stretch of a device's log read without a break, making the
// device a current reader from the first span's start.
func (f presenceFixture) span(device int64, fromMin, toMin float64) int64 {
	f.h.t.Helper()
	var reader, id int64
	err := f.h.db.SQL().QueryRow(`SELECT id FROM association_readers WHERE device_id=? AND removed_ms IS NULL`, device).Scan(&reader)
	if errors.Is(err, sql.ErrNoRows) {
		err = f.h.db.SQL().QueryRow(`INSERT INTO association_readers (device_id, since_ms, wireless) VALUES (?,?,1) RETURNING id`,
			device, f.at(fromMin)).Scan(&reader)
	}
	if err != nil {
		f.h.t.Fatal(err)
	}
	if err := f.h.db.SQL().QueryRow(`INSERT INTO association_coverage (reader_id, start_ms, end_ms) VALUES (?,?,?) RETURNING id`,
		reader, f.at(fromMin), f.at(toMin)).Scan(&id); err != nil {
		f.h.t.Fatal(err)
	}
	return id
}

// event stores a transition as AppendLogPage would: a roam names the current
// reader of the access point it left.
func (f presenceFixture) event(minutes float64, mac, action string, device, from, coverage int64, fast bool) {
	f.h.t.Helper()
	f.eventRead(minutes, minutes, mac, action, device, from, coverage, fast)
}

// eventRead is event with the controller time its page was read.
func (f presenceFixture) eventRead(minutes, readMinutes float64, mac, action string, device, from, coverage int64, fast bool) {
	f.h.t.Helper()
	var fromDevice, span any
	if from != 0 {
		fromDevice = from
	}
	if coverage != 0 {
		span = coverage
	}
	if _, err := f.h.db.SQL().Exec(`INSERT INTO association_events
 (at_ms, ingested_at, client_mac, action, device_id, iface, from_device_id, fast_transition, coverage_id, from_reader_id)
 VALUES (?,?,?,?,?,?,?,?,?,(SELECT id FROM association_readers WHERE device_id=? AND removed_ms IS NULL))`,
		f.at(minutes), f.at(readMinutes), mac, action, device, "phy0-ap0", fromDevice, fast, span, fromDevice); err != nil {
		f.h.t.Fatal(err)
	}
}

func (f presenceFixture) report() clientReport {
	f.h.t.Helper()
	w := f.h.do(http.MethodGet, fmt.Sprintf("/api/v1/reports/clients?from=%d&to=%d", f.t0.Unix(), reportNow.Unix()), nil)
	if w.Code != http.StatusOK {
		f.h.t.Fatalf("client report: %d %s", w.Code, w.Body.String())
	}
	var out clientReport
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.h.t.Fatal(err)
	}
	return out
}

func clientRow(t *testing.T, report clientReport, mac string) clientReportRow {
	t.Helper()
	for _, row := range report.Clients {
		if row.MAC == mac {
			return row
		}
	}
	t.Fatalf("no row for %s in %+v", mac, report.Clients)
	return clientReportRow{}
}

// seedClientA: connects to AP1 at 10 min, roams to AP2 at 60 min with AP1's
// disconnect logged ten seconds first (break before make), leaves at 2h and
// comes back to AP1 at 3h.
func (f presenceFixture) seedClientA() {
	f.event(10, clientA, "connect", f.ap1, 0, f.ap1Before, false)
	f.event(60-10.0/60, clientA, "disconnect", f.ap1, 0, f.ap1Before, false)
	f.event(60, clientA, "roam", f.ap2, f.ap1, f.ap2Whole, true)
	f.event(120, clientA, "disconnect", f.ap2, 0, f.ap2Whole, false)
	f.event(180, clientA, "connect", f.ap1, 0, f.ap1Before, false)
}

// The phase's rules on one client: a roam (break-before-make included) is
// never time away; a disconnect is absence only until the first break in any
// read router's log, after which only a fresh line says where the client is;
// presence lasts only while its access point's log does; time before the
// first transition is a gap.
func TestClientAvailabilityCountsRoamsAsPresentAndLogGapsAsGaps(t *testing.T) {
	f := seedPresence(t)
	f.seedClientA()
	got := clientRow(t, f.report(), clientA)
	m := f.minute
	// Present 10 min to 2h (the roam included) and 3h to 3h30, when AP1's
	// log breaks; absent 2h to 2h30, when the gateway's log breaks: the
	// client may have joined anywhere in the gap.
	wantPresent, wantAbsent := 110*m+30*m, 30*m
	a := got.Availability
	if got.State != "measured" || a.PresentMS != wantPresent || a.AbsentMS != wantAbsent ||
		a.ObservedMS != wantPresent+wantAbsent || a.ExpectedMS != 240*m {
		t.Fatalf("availability %+v, want present %d absent %d of %d", a, wantPresent, wantAbsent, 240*m)
	}
	if a.Value == nil || math.Abs(*a.Value-float64(wantPresent)/float64(wantPresent+wantAbsent)) > 1e-12 {
		t.Fatalf("value %v", a.Value)
	}
	if got.Roams != 1 || got.FastRoams != 1 || got.Disconnects != 1 {
		t.Fatalf("roams %d fast %d disconnects %d", got.Roams, got.FastRoams, got.Disconnects)
	}
}

// AP1's log restarts at 3h40 and the first page carries a connect its router
// stamped 3h38: presence is known only from 3h40, never inside the gap.
func TestClientAvailabilityNeverBackfillsPresenceIntoALogGap(t *testing.T) {
	f := seedPresence(t)
	after := f.span(f.ap1, 220, 240) // the post-gap span, as the page saw it
	f.event(218, clientC, "connect", f.ap1, 0, after, false)
	got := clientRow(t, f.report(), clientC).Availability
	if got.PresentMS != 20*f.minute || got.AbsentMS != 0 {
		t.Fatalf("availability %+v, want 20 minutes present", got)
	}
}

// A disconnect 100 ms before the period ends and the roam away from the same
// access point 500 ms after it: the roam decides, so the period's end does
// not turn it into time away or a disconnect.
func TestClientAvailabilityReadsPastThePeriodToClassifyADeparture(t *testing.T) {
	f := seedPresence(t)
	f.event(200, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	f.event(240-0.1/60, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
	f.event(240+0.5/60, clientC, "roam", f.ap1, f.ap2, 0, false)
	got := clientRow(t, f.report(), clientC)
	if got.Availability.AbsentMS != 0 || got.Disconnects != 0 || got.Roams != 0 {
		t.Fatalf("row %+v", got)
	}
}

// Name lookups for history-only clients are batched: 10,001 of them still
// make a bounded report, not a store error.
func TestClientReportBoundsManyHistoryOnlyClients(t *testing.T) {
	f := seedPresence(t)
	if _, err := f.h.db.SQL().Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i < 10000)
INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id, iface)
SELECT ?, ?, printf('02:00:00:%02x:%02x:%02x', i/65536, (i/256)%256, i%256), 'connect', ?, 'phy0-ap0' FROM n`,
		f.at(30), f.at(30), f.ap2); err != nil {
		t.Fatal(err)
	}
	report := f.report()
	if len(report.Clients) != clientReportMaxClients || !report.ClientsTruncated {
		t.Fatalf("%d clients, truncated %v", len(report.Clients), report.ClientsTruncated)
	}
}

// A disconnect read late from the access point a client had already roamed
// away from is not absence.
func TestClientAvailabilityIgnoresALateDisconnectFromTheOldAccessPoint(t *testing.T) {
	f := seedPresence(t)
	f.event(20, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	f.event(30, clientC, "roam", f.ap1, f.ap2, f.ap1Before, false)
	f.event(30+5.0/60, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
	got := clientRow(t, f.report(), clientC).Availability
	if got.AbsentMS != 0 || got.PresentMS != 190*f.minute || got.Value == nil || *got.Value != 1 {
		t.Fatalf("availability %+v", got)
	}
}

// A client last seen on AP1 just before AP1's log breaks, then a disconnect
// from AP2 once logs are whole again: the attachment to AP1 ended with its
// evidence, so the fresh disconnect counts once and the time between is a
// gap, neither presence nor absence.
func TestClientAvailabilityExpiresAnAttachmentWithItsEvidence(t *testing.T) {
	f := seedPresence(t)
	f.event(200, clientC, "connect", f.ap1, 0, f.ap1Before, false)
	f.event(230, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
	got := clientRow(t, f.report(), clientC)
	m := f.minute
	if got.Disconnects != 1 || got.Availability.PresentMS != 10*m || got.Availability.AbsentMS != 10*m {
		t.Fatalf("row %+v, want 10 min present, 10 min absent, one disconnect", got)
	}
}

// A departure ten seconds before the period ends counts as absence only once
// every router was read a roam window past it, through the lookahead rather
// than up to the period's end; until then it is a gap. A departure read late
// needs every router read a roam window past the time it was read.
func TestClientAvailabilitySettlesADepartureThroughTheLookahead(t *testing.T) {
	for _, tc := range []struct {
		name          string
		read, covered float64 // minutes: the departure's page read, every router's log read to
		want          int64
	}{
		{"unsettled", 240 - 10.0/60, 240, 0},
		{"settled", 240 - 10.0/60, 241, 10_000},
		{"read late, settled past the period's lookahead only", 240 + 50.0/60, 240 + 40.0/60, 0},
		{"read late, settled past its read", 240 + 50.0/60, 241.5, 10_000},
	} {
		f := seedPresence(t)
		f.h.srv.Now = func() time.Time { return reportNow.Add(5 * time.Minute) }
		f.event(200, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
		f.eventRead(240-10.0/60, tc.read, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
		if _, err := f.h.db.SQL().Exec(`UPDATE association_coverage SET end_ms=? WHERE end_ms=?`, f.at(tc.covered), f.at(240)); err != nil {
			t.Fatal(err)
		}
		got := clientRow(t, f.report(), clientC)
		if got.Availability.AbsentMS != tc.want || got.Disconnects != 1 {
			t.Fatalf("%s: row %+v, want %d ms absent and one disconnect", tc.name, got, tc.want)
		}
	}
}

// Removing a router keeps the part its log played: the same past period
// reads the same after the access point that recorded a client's lines and
// the one a roam left are removed, and after another device takes a removed
// device's ID. The gateway's break at 2h30 ends the absence after a
// disconnect at 20 min throughout.
func TestClientAvailabilityIsUnchangedByRemovingARouter(t *testing.T) {
	f := seedPresence(t)
	f.seedClientA()
	f.event(10, clientC, "connect", f.ap1, 0, f.ap1Before, false)
	f.event(20, clientC, "disconnect", f.ap1, 0, f.ap1Before, false)
	report := f.report()
	beforeA, beforeC := clientRow(t, report, clientA), clientRow(t, report, clientC)
	if beforeC.Availability.AbsentMS != 130*f.minute || beforeC.Availability.PresentMS != 10*f.minute {
		t.Fatalf("before removal %+v, want 10 min present and 130 min absent", beforeC)
	}
	same := func(stage string) {
		t.Helper()
		report := f.report()
		for _, before := range []clientReportRow{beforeA, beforeC} {
			after := clientRow(t, report, before.MAC)
			if after.Availability.PresentMS != before.Availability.PresentMS || after.Availability.AbsentMS != before.Availability.AbsentMS ||
				after.Availability.ObservedMS != before.Availability.ObservedMS || after.Roams != before.Roams || after.Disconnects != before.Disconnects {
				t.Fatalf("%s: %+v, before %+v", stage, after, before)
			}
		}
	}
	ctx := context.Background()
	tx, err := f.h.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, device := range []int64{f.ap1, f.gateway} {
		if err := store.RemoveAssociationReaderOn(ctx, tx, device, f.at(239)); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE id=?`, device); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	same("after removing the recording access point and the gateway")
	reused := reportDevice(t, f.h, "aa:bb:cc:00:01:09", "New AP", reportNow.Unix()).ID
	if reused != f.gateway {
		t.Fatalf("new device has ID %d, want the removed gateway's %d", reused, f.gateway)
	}
	f.span(reused, 239.5, 240)
	same("after another device took the gateway's ID")
}

// A client that leaves an access point and comes back to the same one ten
// seconds later, with no join anywhere between: one disconnect, no roam, and
// ten seconds away.
func TestClientAvailabilityCountsAShortReconnectToTheSameAccessPoint(t *testing.T) {
	f := seedPresence(t)
	f.event(100, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	f.event(110, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
	f.event(110+10.0/60, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	got := clientRow(t, f.report(), clientC)
	if got.Disconnects != 1 || got.Roams != 0 || got.Availability.AbsentMS != 10_000 ||
		got.Availability.PresentMS != 140*f.minute-10_000 {
		t.Fatalf("row %+v, want one disconnect, no roam, 10 s away", got)
	}
}

// A→B→A within one poll: the client leaves AP1 at +10 s, is on AP2 from +12 s
// to +48 s, and is back on AP1 at +50 s. Whichever router's page is read first,
// none of it is time away and there is no disconnect. Read AP2 first, the
// correlator records both roams and AP1's departure, older than them, is kept
// as logged; read AP1 first, AP2's lines are kept as logged (Late) and the
// two-second handoffs are gaps.
func TestClientAvailabilityReadsABackAndForthRoamTheSameInEitherPageOrder(t *testing.T) {
	s := func(seconds float64) float64 { return 100 + seconds/60 }
	for _, ap2First := range []bool{true, false} {
		f := seedPresence(t)
		f.event(s(0), clientC, "connect", f.ap1, 0, f.ap1Before, false)
		if ap2First {
			f.event(s(10), clientC, "disconnect", f.ap1, 0, f.ap1Before, false)
			f.event(s(12), clientC, "roam", f.ap2, f.ap1, f.ap2Whole, false)
			f.event(s(48), clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
			f.event(s(50), clientC, "roam", f.ap1, f.ap2, f.ap1Before, false)
		} else {
			f.event(s(10), clientC, "disconnect", f.ap1, 0, f.ap1Before, false)
			f.event(s(50), clientC, "connect", f.ap1, 0, f.ap1Before, false)
			f.event(s(12), clientC, "connect", f.ap2, 0, f.ap2Whole, false)
			f.event(s(48), clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
		}
		got := clientRow(t, f.report(), clientC)
		wantPresent := 110 * f.minute // to AP1's break at 3h30
		wantRoams := 2
		if !ap2First {
			wantPresent, wantRoams = wantPresent-4_000, 0
		}
		if got.Availability.AbsentMS != 0 || got.Disconnects != 0 || got.Availability.PresentMS != wantPresent || got.Roams != wantRoams {
			t.Fatalf("AP2 first %v: row %+v, want no time away, no disconnect, %d ms present", ap2First, got, wantPresent)
		}
	}
}

// A departure stamped by a fast router clock after the end of the stretch of
// its log that carried it is placed by nothing, even where a later stretch of
// every log is whole: its count stands, but no time away follows it.
func TestClientAvailabilityPlacesNoAbsenceOutsideTheCarryingSpan(t *testing.T) {
	f := seedPresence(t)
	var span int64
	if err := f.h.db.SQL().QueryRow(`SELECT c.id FROM association_coverage c JOIN association_readers r ON r.id=c.reader_id
 WHERE r.device_id=? ORDER BY c.start_ms LIMIT 1`, f.gateway).Scan(&span); err != nil {
		t.Fatal(err)
	}
	f.event(100, clientC, "connect", f.gateway, 0, span, false)
	f.event(170, clientC, "disconnect", f.gateway, 0, span, false) // fleet whole from 2h45 to 3h30
	got := clientRow(t, f.report(), clientC)
	if got.Disconnects != 1 || got.Availability.AbsentMS != 0 || got.Availability.PresentMS != 50*f.minute {
		t.Fatalf("row %+v, want one disconnect, 50 min present, no time away", got)
	}
}

// A join logged before its router's clock stepped back on the same page (no
// span) is counted but places nothing: it cannot cancel the time away after
// the departure logged after the step.
func TestClientAvailabilityKeepsAPreStepLineFromChangingState(t *testing.T) {
	f := seedPresence(t)
	f.event(100, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	f.event(110, clientC, "disconnect", f.ap2, 0, f.ap2Whole, false)
	f.event(120, clientC, "connect", f.ap2, 0, 0, false)
	got := clientRow(t, f.report(), clientC)
	if got.Disconnects != 1 || got.Availability.AbsentMS != 40*f.minute || got.Availability.PresentMS != 10*f.minute {
		t.Fatalf("row %+v, want 10 min present then 40 min away to the gateway's break", got)
	}
}

// A wired or non-hostapd client has no association line: unknown, with no
// value and no observed time, never absent.
func TestClientAvailabilityReadsWiredClientsAsUnknown(t *testing.T) {
	f := seedPresence(t)
	f.seedClientA()
	if _, err := f.h.db.SQL().Exec(`INSERT INTO clients (mac, name, first_seen, last_seen) VALUES (?,?,?,?)`,
		clientB, "Desk PC", f.t0.Unix(), reportNow.Unix()); err != nil {
		t.Fatal(err)
	}
	report := f.report()
	got := clientRow(t, report, clientB)
	if got.State != "unknown" || got.Reason == "" || got.Availability.Value != nil ||
		got.Availability.ObservedMS != 0 || got.Availability.AbsentMS != 0 || got.Name != "Desk PC" {
		t.Fatalf("wired client %+v", got)
	}
	if report.Clients[0].MAC != clientA {
		t.Fatalf("measured clients come first: %+v", report.Clients)
	}
}

// Retention that reached into the period marks the report truncated, and the
// time up to the deletion is a gap: a transition there may be gone. A roam
// retained at the deletion's instant (a tie the cap left) is still counted,
// as the roam listing counts it.
func TestClientAvailabilityTreatsRetainedTruncationAsAGap(t *testing.T) {
	f := seedPresence(t)
	f.seedClientA()
	f.event(30, clientC, "roam", f.ap1, f.ap2, f.ap1Before, false)
	if _, err := f.h.db.SQL().Exec(`INSERT INTO association_retention (id, pruned_through_ms, pruned_ingested_through_ms) VALUES (1, ?, ?)`, f.at(30), f.at(30)); err != nil {
		t.Fatal(err)
	}
	report := f.report()
	got := clientRow(t, report, clientA).Availability
	m := f.minute
	// The connect at 10 min is past retention's reach, so presence is known
	// only from the roam at 60 min.
	if !report.Truncated || report.PrunedThroughMS == nil || got.PresentMS != 60*m+30*m || got.AbsentMS != 30*m {
		t.Fatalf("truncated report %+v / %+v", report, got)
	}
	if c := clientRow(t, report, clientC); c.Roams != 1 || c.Availability.ObservedMS != 0 {
		t.Fatalf("tied roam %+v", c)
	}
}

func TestRoamReportListsPairsAndFilters(t *testing.T) {
	f := seedPresence(t)
	f.seedClientA()
	f.event(20, clientC, "connect", f.ap2, 0, f.ap2Whole, false)
	f.event(30, clientC, "roam", f.ap1, f.ap2, f.ap1Before, false)
	get := func(query string) roamReport {
		t.Helper()
		w := f.h.do(http.MethodGet, fmt.Sprintf("/api/v1/reports/roams?from=%d&to=%d%s", f.t0.Unix(), reportNow.Unix(), query), nil)
		if w.Code != http.StatusOK {
			t.Fatalf("roam report %q: %d %s", query, w.Code, w.Body.String())
		}
		var out roamReport
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	all := get("")
	if all.Total != 2 || len(all.Roams) != 2 || all.Roams[0].ClientMAC != clientA || !all.Roams[0].FastTransition ||
		all.Roams[0].FromName != "Hall AP" || all.Roams[0].ToName != "Office AP" || len(all.Pairs) != 2 || all.Truncated {
		t.Fatalf("all roams %+v", all)
	}
	if one := get("&client=AA-BB-CC-00-00-0C"); one.Total != 1 || one.Roams[0].ClientMAC != clientC {
		t.Fatalf("client filter %+v", one)
	}
	if limited := get(fmt.Sprintf("&device=%d&limit=1", f.ap2)); limited.Total != 2 || len(limited.Roams) != 1 {
		t.Fatalf("device filter and limit %+v", limited)
	}
	for _, bad := range []string{"&client=nope", "&device=0", "&limit=0", "&limit=1001"} {
		w := f.h.do(http.MethodGet, fmt.Sprintf("/api/v1/reports/roams?from=%d&to=%d%s", f.t0.Unix(), reportNow.Unix(), bad), nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", bad, w.Code)
		}
	}
}

// The roam rule's evidence. A roam is recorded on the page of the router the
// client roamed to, so the count needs every Wi-Fi router's log: no log read,
// a log that never names a Wi-Fi association, an hour any Wi-Fi router did
// not read without a break, a Wi-Fi router whose last read broke continuity,
// and retention inside the hour are each no evidence. The window ends where
// every Wi-Fi router was read, so a late page cannot give a fresh zero, and
// roams count by the controller time their page was read.
func TestAlertRoamEvidenceNeedsEveryWiFiRoutersWholeHour(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	now := time.Now()
	recent := now.Unix()
	device := h.seedDevice("roam-fixture", true, &recent)
	other := h.seedDevice("roam-other", true, &recent)
	rules := []alerts.RuleRecord{{Rule: alerts.Rule{Config: alerts.Config{DeviceID: device.ID, Condition: alerts.RoamRate}, ID: 1}, TargetIdentity: device.MAC}}
	read := func() alerts.Evidence {
		t.Helper()
		evidence, err := h.srv.alertEvidence(ctx, rules, now)
		if err != nil {
			t.Fatal(err)
		}
		return evidence[1]
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.db.SQL().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	end := now.Add(-30 * time.Second).UnixMilli()
	if e := read(); e.Known || !strings.Contains(e.Reason, "not been read") {
		t.Fatalf("no log read: %+v", e)
	}
	exec(`INSERT INTO association_readers (id, device_id, since_ms) VALUES (1,?,?)`, device.ID, end-3*3600_000)
	exec(`INSERT INTO association_coverage (id, reader_id, start_ms, end_ms) VALUES (1,1,?,?)`, end-30*60_000, end)
	if e := read(); e.Known || !strings.Contains(e.Reason, "No Wi-Fi association") {
		t.Fatalf("silent log: %+v", e)
	}
	// Router time far off the controller's: only ingested_at places a roam.
	roam := func(ingested int64, to, from any) {
		exec(`INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id, from_device_id)
 VALUES (?,?,?,?,?,?)`, ingested-7*86_400_000, ingested, clientA, "roam", to, from)
	}
	roam(end-90*60_000, device.ID, nil) // before the hour
	roam(end-50*60_000, device.ID, nil)
	roam(end-10*60_000, device.ID, nil)
	roam(end, device.ID, nil)
	exec(`UPDATE association_readers SET wireless=1 WHERE id=1`) // as AppendLogPage marks it
	if e := read(); e.Known || !strings.Contains(e.Reason, "whole last hour") {
		t.Fatalf("half an hour of log: %+v", e)
	}
	exec(`UPDATE association_coverage SET start_ms=? WHERE id=1`, end-2*3600_000)
	if e := read(); !e.Known || e.Value != 3 || e.ObservedAt != end/1000 || e.MaxAge != roamEvidenceMaxAge || e.MaxGap != roamEvidenceMaxAge {
		t.Fatalf("whole hour: %+v", e)
	}
	// A second Wi-Fi router, whose page with a roam away from the target has
	// not been read as far: the window ends at its last read, five minutes
	// back, so the roam it has yet to deliver cannot be a missing zero.
	exec(`INSERT INTO association_readers (id, device_id, since_ms, wireless) VALUES (2,?,?,1)`, other.ID, end-3*3600_000)
	exec(`INSERT INTO association_coverage (id, reader_id, start_ms, end_ms) VALUES (2,2,?,?)`, end-3*3600_000, end-5*60_000)
	roam(end-20*60_000, other.ID, device.ID)
	if e := read(); !e.Known || e.Value != 3 || e.ObservedAt != (end-5*60_000)/1000 {
		t.Fatalf("late second router: %+v", e)
	}
	exec(`UPDATE association_coverage SET start_ms=? WHERE id=2`, end-30*60_000)
	if e := read(); e.Known || !strings.Contains(e.Reason, "whole last hour") {
		t.Fatalf("second router's broken hour: %+v", e)
	}
	// Its last read did not extend its span (an empty ring): unproven since.
	exec(`UPDATE association_coverage SET start_ms=?, end_ms=? WHERE id=2`, end-3*3600_000, end)
	exec(`INSERT INTO ingest_cursors (device_id, source, boot_id, cursor, updated_at) VALUES (?,?,?,?,?)`,
		other.ID, "openwrt-logd", "b", "empty", end+1)
	if e := read(); e.Known || !strings.Contains(e.Reason, "roam-other") {
		t.Fatalf("second router read empty: %+v", e)
	}
	exec(`UPDATE ingest_cursors SET updated_at=? WHERE device_id=?`, end, other.ID)
	if e := read(); !e.Known || e.Value != 4 {
		t.Fatalf("both routers whole: %+v", e)
	}
	// The second router is removed ten minutes ago: it is no longer read,
	// but its last minutes before the removal never were, so the hour is
	// incomplete until the removal is an hour back.
	exec(`UPDATE association_readers SET removed_ms=? WHERE id=2`, end-10*60_000)
	if e := read(); e.Known || !strings.Contains(e.Reason, "removed") {
		t.Fatalf("Wi-Fi router removed inside the hour: %+v", e)
	}
	exec(`UPDATE association_readers SET removed_ms=? WHERE id=2`, end-61*60_000)
	if e := read(); !e.Known || e.Value != 4 {
		t.Fatalf("Wi-Fi router removed over an hour ago: %+v", e)
	}
	exec(`UPDATE association_readers SET removed_ms=NULL WHERE id=2`)
	// Retention removes the second router's only association row: it is
	// still a Wi-Fi router, so its broken hour still leaves the rule waiting.
	exec(`DELETE FROM association_events WHERE device_id=?`, other.ID)
	exec(`UPDATE association_coverage SET start_ms=? WHERE id=2`, end-30*60_000)
	if e := read(); e.Known || !strings.Contains(e.Reason, "whole last hour") {
		t.Fatalf("second router after its last row expired: %+v", e)
	}
	exec(`UPDATE association_coverage SET start_ms=? WHERE id=2`, end-3*3600_000)
	// Retention deleted a row read twenty minutes ago that its router had
	// stamped a month back: the router-time mark is far outside the hour,
	// but the controller-time mark, the clock roams count by, is inside it.
	exec(`INSERT INTO association_retention (id, pruned_through_ms, pruned_ingested_through_ms) VALUES (1,?,?)`,
		end-30*86_400_000, end-20*60_000)
	if e := read(); e.Known || !strings.Contains(e.Reason, "Retention") {
		t.Fatalf("truncated hour: %+v", e)
	}
}
