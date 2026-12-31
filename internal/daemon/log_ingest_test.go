package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

type fakeLogIngestStore struct {
	cursors  map[int64]store.IngestCursor
	attempts [][]store.Event
	pages    []store.LogPage
	seed     []store.AssociationEvent
	failNext bool
}

func TestLogIngestRejectsFuturePageWithoutAdvancingState(t *testing.T) {
	for _, timestamp := range []uint64{uint64(time.Unix(100, 0).Add(24*time.Hour).UnixMilli()) + 1, 8_640_000_000_000_001, math.MaxInt64} {
		db := &fakeLogIngestStore{}
		ingestor := newLogIngestor(db)
		epoch := observability.LogEpoch{BootID: "boot", PID: 7}
		rows := []observability.LogEntry{
			{ID: 1, TimeMS: 100_000, Message: "ordinary row"},
			{ID: 2, TimeMS: timestamp, Message: "hostapd: AP-STA-CONNECTED aa:bb:cc:11:22:33"},
		}
		if err := ingestor.record(context.Background(), 1, time.Unix(100, 0), epoch, rows); err == nil {
			t.Fatalf("accepted future timestamp %d", timestamp)
		}
		if len(db.attempts) != 0 || len(ingestor.cursors) != 0 || ingestor.restored {
			t.Fatalf("rejected page advanced state: db=%+v ingestor=%+v", db, ingestor)
		}
		rows[1].TimeMS = uint64(time.Unix(100, 0).Add(24 * time.Hour).UnixMilli())
		if err := ingestor.record(context.Background(), 1, time.Unix(100, 0), epoch, rows); err != nil {
			t.Fatalf("day-ahead boundary: %v", err)
		}
		if len(db.pages) != 1 || len(db.pages[0].Events) != 2 {
			t.Fatalf("valid retry not stored: %+v", db.pages)
		}
	}
}

func TestLogStoreEventAmendsOriginalAttachmentAfterRepeat(t *testing.T) {
	c := observability.NewAssociationCorrelator()
	row := observability.LogEntry{TimeMS: 100_000, Message: "phy0-ap0: AP-STA-CONNECTED aa:bb:cc:11:22:33"}
	_, original := logStoreEvent(1, 100_000, "boot", row, c)
	row.TimeMS = 200_000
	logStoreEvent(1, 200_000, "boot", row, c)
	row.TimeMS = 200_050
	row.Message += " auth_alg=ft"
	_, amendment := logStoreEvent(1, 201_000, "boot", row, c)
	if original == nil || amendment == nil || !amendment.AmendFast || amendment.AtMS != original.AtMS {
		t.Fatalf("original=%+v amendment=%+v", original, amendment)
	}
}

func (f *fakeLogIngestStore) AssociationSeed(context.Context) ([]store.AssociationEvent, error) {
	return append([]store.AssociationEvent(nil), f.seed...), nil
}

func (f *fakeLogIngestStore) LoadIngestCursor(_ context.Context, deviceID int64,
	_ string) (store.IngestCursor, error) {
	if cursor, ok := f.cursors[deviceID]; ok {
		return cursor, nil
	}
	return store.IngestCursor{}, store.ErrNotFound
}

func (f *fakeLogIngestStore) AppendLogPage(_ context.Context, page store.LogPage) (int, error) {
	f.attempts = append(f.attempts, append([]store.Event(nil), page.Events...))
	if f.failNext {
		f.failNext = false
		return 0, errors.New("injected commit failure")
	}
	f.pages = append(f.pages, page)
	if f.cursors == nil {
		f.cursors = map[int64]store.IngestCursor{}
	}
	f.cursors[page.Cursor.DeviceID] = page.Cursor
	return len(page.Events), nil
}

func TestLogIngestCursorAndRoamStateAdvanceOnlyAfterCommit(t *testing.T) {
	ctx := context.Background()
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{
		BootID: "11111111-2222-4333-8444-555555555555", PID: 81,
	}

	connectOne := observability.LogEntry{ID: 1, TimeMS: 100_000, Priority: 30,
		Message: "phy0-ap0: AP-STA-CONNECTED 02:00:00:00:00:01"}
	if err := ingestor.record(ctx, 1, time.UnixMilli(101_000), epoch,
		[]observability.LogEntry{connectOne}); err != nil {
		t.Fatal(err)
	}
	if got := db.attempts[0][0].Event; got != "client.connect" {
		t.Fatalf("first event=%q", got)
	}

	connectTwo := observability.LogEntry{ID: 7, TimeMS: 110_000, Priority: 30,
		Message: "phy1-ap0: AP-STA-CONNECTED 02:00:00:00:00:01"}
	db.failNext = true
	if err := ingestor.record(ctx, 2, time.UnixMilli(111_000), epoch,
		[]observability.LogEntry{connectTwo}); err == nil {
		t.Fatal("commit failure was ignored")
	}
	if _, ok := db.cursors[2]; ok {
		t.Fatal("failed page advanced the durable cursor")
	}
	if err := ingestor.record(ctx, 2, time.UnixMilli(112_000), epoch,
		[]observability.LogEntry{connectTwo}); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range db.attempts[1:] {
		if len(attempt) != 1 || attempt[0].Event != "client.roam" {
			t.Fatalf("retry lost roam correlation: %+v", attempt)
		}
		detail := attempt[0].Detail.(map[string]any)
		if detail["from_device_id"] != int64(1) || detail["to_device_id"] != int64(2) {
			t.Fatalf("roam detail=%+v", detail)
		}
	}
}

// Coverage is extended only by a page that proves the log ran on without a
// break since the last one; a lost-row page or one whose router clock steps
// back anywhere in it starts a new span and records the break, and an empty
// ring proves nothing (it only joins a router not yet read). Accepted
// transitions travel with their page.
func TestLogIngestCoverageFollowsProvenContinuity(t *testing.T) {
	ctx := context.Background()
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "11111111-2222-4333-8444-555555555555", PID: 81}
	row := func(id uint32, message string) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: 100_000 + uint64(id)*1_000, Priority: 30, Message: message}
	}
	connect := row(1, "phy0-ap0: AP-STA-CONNECTED 02:00:00:00:00:01")
	stepped := row(7, "ordinary")
	stepped.TimeMS = 90_000 // the clock steps back between rows 6 and 7
	steps := [][]observability.LogEntry{
		{connect},                     // first read: starts a span
		{connect, row(2, "ordinary")}, // contiguous
		{connect, row(2, "ordinary")}, // nothing new: the same newest row again
		{row(5, "ordinary")},          // rows 3 and 4 lost
		{row(5, "ordinary"), row(6, "ordinary"), stepped},
		nil, // empty ring
	}
	for i, rows := range steps {
		if err := ingestor.record(ctx, 1, time.UnixMilli(int64(200_000+i*60_000)), epoch, rows); err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
	}
	want := []store.CoverageStep{store.CoverageExtend, store.CoverageExtend, store.CoverageExtend,
		store.CoverageRestart, store.CoverageRestart, store.CoverageJoin}
	if len(db.pages) != len(want) {
		t.Fatalf("pages=%d", len(db.pages))
	}
	for i, page := range db.pages {
		if page.Coverage != want[i] {
			t.Fatalf("page %d coverage=%d, want %d", i, page.Coverage, want[i])
		}
	}
	if gap := db.pages[4].Cursor.ContinuityGapAt; gap != 440_000 {
		t.Fatalf("clock-step page recorded gap at %d, want 440000", gap)
	}
	first := db.pages[0].Associations
	if len(first) != 1 || first[0].Event != 0 || first[0].Action != "connect" || first[0].AtMS != 101_000 ||
		first[0].DeviceID != 1 || first[0].Iface != "phy0-ap0" {
		t.Fatalf("association records=%+v", first)
	}
}

func TestLogIngestPersistsObservedEmptyCoverageAndResumesAfterRestart(t *testing.T) {
	ctx := context.Background()
	epoch := observability.LogEpoch{
		BootID: "11111111-2222-4333-8444-555555555555", PID: 81,
	}
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	if err := newLogIngestor(db).record(ctx, 1, time.UnixMilli(100_000), epoch, nil); err != nil {
		t.Fatal(err)
	}
	if len(db.attempts) != 1 || len(db.attempts[0]) != 0 ||
		db.cursors[1].Cursor != emptyLogCursorPosition || db.cursors[1].UpdatedAt != 100_000 {
		t.Fatalf("empty observation was not persisted distinctly: attempts=%+v cursor=%+v", db.attempts, db.cursors[1])
	}

	row := observability.LogEntry{ID: 9, TimeMS: 101_000, Priority: 30, Message: "ordinary row"}
	if err := newLogIngestor(db).record(ctx, 1, time.UnixMilli(102_000), epoch,
		[]observability.LogEntry{row}); err != nil {
		t.Fatal(err)
	}
	if len(db.attempts) != 2 || len(db.attempts[1]) != 1 ||
		db.cursors[1].Cursor != "9:101000" || db.cursors[1].ContinuityGapAt != 102_000 {
		t.Fatalf("first row after empty restart was not ingested: attempts=%+v cursor=%+v", db.attempts, db.cursors[1])
	}
	detail := db.attempts[1][0].Detail.(map[string]any)
	if detail["ingest_gap"] != true ||
		detail["continuity_reason"] != "continuity after an observed-empty log page cannot be proven" {
		t.Fatalf("first page after empty did not disclose possible ring loss: %+v", detail)
	}
}

func TestLogIngestEmptyRingImmediatelyPersistsContinuityLoss(t *testing.T) {
	ctx := context.Background()
	epochA := observability.LogEpoch{
		BootID: "11111111-2222-4333-8444-555555555555", PID: 81,
	}
	epochB := observability.LogEpoch{
		BootID: "66666666-7777-4888-8999-aaaaaaaaaaaa", PID: 82,
	}
	for _, tc := range []struct {
		name  string
		empty observability.LogEpoch
	}{
		{name: "same producer epoch", empty: epochA},
		{name: "new producer epoch", empty: epochB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
			ingestor := newLogIngestor(db)
			row := observability.LogEntry{ID: 1, TimeMS: 100_000, Priority: 30,
				Message: "ordinary row"}
			if err := ingestor.record(ctx, 1, time.UnixMilli(101_000), epochA,
				[]observability.LogEntry{row}); err != nil {
				t.Fatal(err)
			}

			db.failNext = true
			if err := ingestor.record(ctx, 1, time.UnixMilli(102_000), tc.empty, nil); err == nil {
				t.Fatal("failed empty-page commit advanced continuity state")
			}
			if got := db.cursors[1]; got.Cursor != "1:100000" || got.ContinuityGapAt != 0 {
				t.Fatalf("failed commit changed cursor: %+v", got)
			}
			if err := ingestor.record(ctx, 1, time.UnixMilli(103_000), tc.empty, nil); err != nil {
				t.Fatal(err)
			}
			got := db.cursors[1]
			wantBoot := (observability.LogCursor{Epoch: tc.empty, Generation: 1}).SourceBoot()
			if got.Cursor != emptyLogCursorPosition || got.BootID != wantBoot ||
				got.ContinuityGapAt != 103_000 {
				t.Fatalf("empty ring cursor=%+v, want boot=%q gap=103000", got, wantBoot)
			}
		})
	}
}

func TestLogIngestMarksGapsAndRedactsMessages(t *testing.T) {
	epoch := observability.LogEpoch{
		BootID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", PID: 9,
	}
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{
		3: {DeviceID: 3, Source: openWRTLogSource, BootID: epoch.BootID + ":9:0",
			Cursor: "10:100000", UpdatedAt: 100_000},
	}}
	ingestor := newLogIngestor(db)
	rows := []observability.LogEntry{
		{ID: 20, TimeMS: 120_000, Priority: 27,
			Message: "daemon: password=secret token=abc Authorization=Bearer-value"},
		{ID: 21, TimeMS: 121_000, Priority: 28, Message: "ordinary warning"},
		{ID: 22, TimeMS: 122_000, Priority: 30,
			Message: `{"password":"persist-sentinel","wpa_passphrase":"persist-sentinel-two"}`},
		{ID: 23, TimeMS: 123_000, Priority: 30,
			Message: "-----BEGIN OPEN" + "SSH PRIVATE KEY-----"},
	}
	if err := ingestor.record(context.Background(), 3, time.UnixMilli(122_000), epoch, rows); err != nil {
		t.Fatal(err)
	}
	if len(db.attempts) != 1 || len(db.attempts[0]) != 4 {
		t.Fatalf("attempts=%+v", db.attempts)
	}
	detail := db.attempts[0][0].Detail.(map[string]any)
	if detail["ingest_gap"] != true || detail["continuity_reason"] == "" {
		t.Fatalf("gap detail=%+v", detail)
	}
	message := detail["message"].(string)
	if strings.Contains(message, "secret") || strings.Contains(message, "abc") ||
		strings.Contains(message, "Bearer-value") {
		t.Fatalf("sensitive message survived redaction: %q", message)
	}
	if db.attempts[0][0].Severity != "error" || db.attempts[0][1].Severity != "warning" {
		t.Fatalf("severities=%q,%q", db.attempts[0][0].Severity, db.attempts[0][1].Severity)
	}
	for _, event := range db.attempts[0] {
		blob, err := json.Marshal(event.Detail)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(blob), "persist-sentinel") || strings.Contains(string(blob), "PRIVATE KEY") {
			t.Fatalf("durable detail retained secret material: %s", blob)
		}
	}
}

func TestLogIngestClassifiesOnlyTheKnownIPv6RAWarning(t *testing.T) {
	deviceID := int64(7)
	correlator := observability.NewAssociationCorrelator()
	for _, tc := range []struct {
		name     string
		priority uint32
		message  string
		want     string
	}{
		{
			name: "current OpenWrt wording", priority: 28,
			message: "odhcpd[81]: No default route present, setting ra_lifetime to 0!",
			want:    store.EventOpenWRTIPv6RANoDefaultRoute,
		},
		{
			name: "alternate OpenWrt wording", priority: 28,
			message: "odhcpd: No default route present, overriding ra_lifetime!",
			want:    store.EventOpenWRTIPv6RANoDefaultRoute,
		},
		{
			name: "same words at error priority remain raw", priority: 27,
			message: "odhcpd[81]: No default route present, setting ra_lifetime to 0!",
			want:    "openwrt.log",
		},
		{
			name: "other odhcpd warning remains raw", priority: 28,
			message: "odhcpd[81]: unable to send router advertisement",
			want:    "openwrt.log",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event, _ := logStoreEvent(deviceID, 101_000, "boot:81:0", observability.LogEntry{
				ID: 9, TimeMS: 100_000, Priority: tc.priority, Message: tc.message,
			}, correlator)
			if event.Event != tc.want {
				t.Fatalf("event=%q, want %q", event.Event, tc.want)
			}
			if tc.want == store.EventOpenWRTIPv6RANoDefaultRoute {
				detail := event.Detail.(map[string]any)
				if event.Severity != "warning" ||
					event.SourceID != store.EventOpenWRTIPv6RANoDefaultRouteSourceID ||
					detail["priority"] != uint32(28) ||
					detail["occurrences"] != 1 || detail["condition"] != "ipv6_ra_no_default_route" ||
					detail["message"] != tc.message {
					t.Fatalf("classified event lost source truth: %+v", event)
				}
			}
		})
	}
}

func TestLogIngestCoalescingAdvancesAcrossUint32Wrap(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "log wrap condition"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	device := &store.Device{MAC: "02:00:00:00:00:71", Host: "192.0.2.71", Name: "wrap"}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	epoch := observability.LogEpoch{
		BootID: "11111111-2222-4333-8444-555555555555", PID: 81,
	}
	message := "odhcpd[81]: No default route present, setting ra_lifetime to 0!"
	row := func(id uint32, at uint64) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: at, Priority: 28, Message: message}
	}
	ingestor := newLogIngestor(d.Store)
	initial := row(math.MaxUint32-1, 100_000)
	if err := ingestor.record(ctx, device.ID, time.UnixMilli(101_000), epoch,
		[]observability.LogEntry{initial}); err != nil {
		t.Fatal(err)
	}
	page := []observability.LogEntry{
		initial,
		row(math.MaxUint32, 101_000),
		row(0, 102_000),
		row(1, 103_000),
	}
	if err := ingestor.record(ctx, device.ID, time.UnixMilli(104_000), epoch, page); err != nil {
		t.Fatal(err)
	}
	if err := ingestor.record(ctx, device.ID, time.UnixMilli(105_000), epoch, page); err != nil {
		t.Fatal(err)
	}

	wrappedBoot := (observability.LogCursor{Epoch: epoch, Generation: 1}).SourceBoot()
	var count int64
	var lastID string
	if err := d.Store.SQL().QueryRowContext(ctx, `
SELECT json_extract(detail_json,'$.occurrences'), json_extract(detail_json,'$.last_source_id')
  FROM events WHERE event=? AND source_boot=?`,
		store.EventOpenWRTIPv6RANoDefaultRoute, wrappedBoot).Scan(&count, &lastID); err != nil {
		t.Fatal(err)
	}
	if count != 3 || lastID != "1" {
		t.Fatalf("wrapped condition occurrences=%d last_source_id=%q", count, lastID)
	}
	cursor, err := d.Store.LoadIngestCursor(ctx, device.ID, openWRTLogSource)
	if err != nil || cursor.BootID != wrappedBoot || cursor.Cursor != "1:103000" {
		t.Fatalf("wrapped cursor=%+v err=%v", cursor, err)
	}
}

func TestLogIngestRebasesAssociationCorrelationAfterClockOrProducerReset(t *testing.T) {
	ctx := context.Background()
	epoch := observability.LogEpoch{BootID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", PID: 9}
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	mac := "02:00:00:00:00:04"
	connect := observability.LogEntry{ID: 10, TimeMS: 200_000, Priority: 30,
		Message: "phy0-ap0: AP-STA-CONNECTED " + mac}
	if err := ingestor.record(ctx, 1, time.UnixMilli(201_000), epoch,
		[]observability.LogEntry{connect}); err != nil {
		t.Fatal(err)
	}
	disconnect := observability.LogEntry{ID: 11, TimeMS: 100_000, Priority: 30,
		Message: "phy0-ap0: AP-STA-DISCONNECTED " + mac}
	if err := ingestor.record(ctx, 1, time.UnixMilli(202_000), epoch,
		[]observability.LogEntry{disconnect}); err != nil {
		t.Fatal(err)
	}
	clockEvent := db.attempts[1][0]
	clockDetail := clockEvent.Detail.(map[string]any)
	if clockEvent.Event != "client.disconnect" || clockEvent.Action != "disconnect" ||
		clockDetail["producer_clock_regressed"] != true ||
		clockDetail["association_correlation_reset"] != true {
		t.Fatalf("backward-clock event=%+v", clockEvent)
	}

	restarted := observability.LogEntry{ID: 0, TimeMS: 50_000, Priority: 30,
		Message: "phy1-ap0: AP-STA-CONNECTED " + mac}
	newEpoch := observability.LogEpoch{BootID: epoch.BootID, PID: 10}
	if err := ingestor.record(ctx, 1, time.UnixMilli(203_000), newEpoch,
		[]observability.LogEntry{restarted}); err != nil {
		t.Fatal(err)
	}
	restartEvent := db.attempts[2][0]
	restartDetail := restartEvent.Detail.(map[string]any)
	if restartEvent.Event != "client.connect" || restartEvent.Action != "connect" ||
		restartDetail["producer_reset"] != true ||
		restartDetail["association_correlation_reset"] != true {
		t.Fatalf("producer-reset event=%+v", restartEvent)
	}
}

// A page whose router clock steps back between two rows: correlation starts
// over at the step, not before the page, so the departure after the step is
// recorded rather than discarded as older than the join before it, and the
// join, which nothing places in the span the page starts, stays out of it.
// This is a first read, which a step is looked for on too.
func TestLogIngestResetsCorrelationAtAClockStepInsideAPage(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", PID: 9}
	mac := "02:00:00:00:00:04"
	if err := ingestor.record(context.Background(), 1, time.UnixMilli(201_000), epoch, []observability.LogEntry{
		{ID: 1, TimeMS: 200_000, Priority: 30, Message: "phy0-ap0: AP-STA-CONNECTED " + mac},
		{ID: 2, TimeMS: 150_000, Priority: 30, Message: "phy0-ap0: AP-STA-DISCONNECTED " + mac},
	}); err != nil {
		t.Fatal(err)
	}
	page := db.pages[0]
	got := page.Associations
	if page.Coverage != store.CoverageRestart || len(got) != 2 ||
		got[0].Action != "connect" || !got[0].Uncovered ||
		got[1].Action != "disconnect" || got[1].AtMS != 150_000 || got[1].Uncovered {
		t.Fatalf("page coverage %d, associations %+v", page.Coverage, got)
	}
	if page.Events[1].Detail.(map[string]any)["producer_clock_regressed"] != true {
		t.Fatalf("the step is not marked on its row: %+v", page.Events[1])
	}
}

// After a ring gap, correlation starts over at the page's first row and again
// at every row where the router's clock steps back, so each departure after a
// step is recorded, rows before the last step stay out of the page's span, and
// the next page continues from the state after the last step.
func TestLogIngestResetsCorrelationAtEveryClockStepAfterAGap(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", PID: 9}
	mac := "02:00:00:00:00:04"
	line := func(id uint32, at uint64, action string) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: at, Priority: 30, Message: "phy0-ap0: AP-STA-" + action + " " + mac}
	}
	pages := [][]observability.LogEntry{
		{line(1, 100_000, "CONNECTED")},
		{line(5, 200_000, "CONNECTED"), line(6, 150_000, "DISCONNECTED")}, // after skipped IDs
		{line(7, 170_000, "CONNECTED")},
		{line(8, 400_000, "DISCONNECTED"), line(9, 300_000, "CONNECTED"), line(10, 250_000, "DISCONNECTED")},
	}
	for i, rows := range pages {
		if err := ingestor.record(context.Background(), 1, time.UnixMilli(int64(500_000+i*60_000)), epoch, rows); err != nil {
			t.Fatal(err)
		}
	}
	type want struct {
		action    string
		at        int64
		uncovered bool
	}
	for i, w := range [][]want{
		1: {{"connect", 200_000, true}, {"disconnect", 150_000, false}},
		2: {{"connect", 170_000, false}},
		3: {{"disconnect", 400_000, true}, {"connect", 300_000, true}, {"disconnect", 250_000, false}},
	} {
		if i == 0 {
			continue
		}
		got := db.pages[i].Associations
		if len(got) != len(w) {
			t.Fatalf("page %d: associations %+v, want %+v", i, got, w)
		}
		for j := range w {
			if got[j].Action != w[j].action || got[j].AtMS != w[j].at || got[j].Uncovered != w[j].uncovered {
				t.Fatalf("page %d: associations %+v, want %+v", i, got, w)
			}
		}
	}
	if db.pages[1].Coverage != store.CoverageRestart || db.pages[2].Coverage != store.CoverageExtend {
		t.Fatalf("coverage steps %d, %d", db.pages[1].Coverage, db.pages[2].Coverage)
	}
}

// Pages arrive one router at a time. The client leaves AP 1 at 110 s and is
// back at 150 s; AP 2, read after, logged its join at 112 s and departure at
// 148 s, older than AP 1's newest line. The correlator cannot redo AP 1's
// transitions, so AP 2's lines are kept as logged (Late), once each though
// hostapd wrote two of each, for a report to read in time order. A page
// whose only station line makes no transition still says its router is a
// Wi-Fi router.
func TestLogIngestKeepsAnotherRoutersOlderLinesAsLogged(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}}
	ingestor := newLogIngestor(db)
	mac := "02:00:00:00:00:07"
	line := func(id uint32, at uint64, iface, action string) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: at, Priority: 30, Message: iface + ": AP-STA-" + action + " " + mac}
	}
	ap1 := observability.LogEpoch{BootID: "11111111-2222-4333-8444-555555555555", PID: 9}
	ap2 := observability.LogEpoch{BootID: "66666666-7777-4888-8999-aaaaaaaaaaaa", PID: 9}
	for i, step := range []struct {
		device int64
		epoch  observability.LogEpoch
		rows   []observability.LogEntry
	}{
		{1, ap1, []observability.LogEntry{line(1, 100_000, "phy0-ap0", "CONNECTED")}},
		{1, ap1, []observability.LogEntry{line(2, 110_000, "phy0-ap0", "DISCONNECTED"), line(3, 150_000, "phy0-ap0", "CONNECTED")}},
		{2, ap2, []observability.LogEntry{line(1, 112_000, "phy1-ap0", "CONNECTED"), line(2, 112_001, "phy1-ap0", "CONNECTED"),
			line(3, 148_000, "phy1-ap0", "DISCONNECTED"), line(4, 148_001, "phy1-ap0", "DISCONNECTED")}},
		{2, ap2, []observability.LogEntry{line(5, 200_000, "phy1-ap0", "DISCONNECTED")}}, // not where the client is
	} {
		if err := ingestor.record(context.Background(), step.device, time.UnixMilli(int64(160_000+i*1_000)), step.epoch, step.rows); err != nil {
			t.Fatal(err)
		}
	}
	late := db.pages[2]
	if got := late.Associations; len(got) != 2 || !late.Wireless ||
		got[0].Action != "connect" || got[0].AtMS != 112_000 || !got[0].Late || got[0].DeviceID != 2 ||
		got[1].Action != "disconnect" || got[1].AtMS != 148_000 || !got[1].Late {
		t.Fatalf("AP 2's older lines %+v (wireless %v)", got, late.Wireless)
	}
	if quiet := db.pages[3]; len(quiet.Associations) != 0 || !quiet.Wireless {
		t.Fatalf("a set-aside station line: associations %+v, wireless %v", quiet.Associations, quiet.Wireless)
	}
}

func TestLogIngestRestoresLatestDurableAssociation(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}, seed: []store.AssociationEvent{{
		AtMS: 90_000, DeviceID: 11, ClientMAC: "02:00:00:00:00:09", Action: "connect", Iface: "phy0-ap0",
	}}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{
		BootID: "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff", PID: 10,
	}
	row := observability.LogEntry{ID: 1, TimeMS: 100_000, Priority: 30,
		Message: "phy1-ap0: AP-STA-CONNECTED 02:00:00:00:00:09"}
	if err := ingestor.record(context.Background(), 12, time.UnixMilli(101_000), epoch,
		[]observability.LogEntry{row}); err != nil {
		t.Fatal(err)
	}
	if got := db.attempts[0][0].Event; got != "client.roam" {
		t.Fatalf("event=%q, want restored roam", got)
	}
}

// A restart between the departure from one access point and the join on the
// next: the departure seeds the correlator, so the join five seconds later is
// still the roam, not a connect after five seconds away.
func TestLogIngestRestartBetweenDepartureAndArrivalKeepsTheRoam(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}, seed: []store.AssociationEvent{{
		AtMS: 100_000, DeviceID: 1, ClientMAC: "02:00:00:00:00:09", Action: "disconnect", Iface: "phy0-ap0",
	}}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff", PID: 10}
	join := observability.LogEntry{ID: 1, TimeMS: 105_000, Priority: 30,
		Message: "phy1-ap0: AP-STA-CONNECTED 02:00:00:00:00:09"}
	if err := ingestor.record(context.Background(), 2, time.UnixMilli(106_000), epoch,
		[]observability.LogEntry{join}); err != nil {
		t.Fatal(err)
	}
	if got := db.pages[0].Associations; len(got) != 1 || got[0].Action != "roam" || got[0].FromDeviceID != 1 {
		t.Fatalf("associations=%+v, want the roam from device 1", got)
	}
}

// The restart seed is replayed in stored order. A connected at 100 s, its
// inactivity departure at 300 s read first, then B's join at 200 s: the live
// correlator ended on B, and so does the rebuilt one, so B's departure and a
// join on C half a minute later are the roam from B.
func TestLogIngestRestartReplaysTheReconciledAttachment(t *testing.T) {
	mac := "02:00:00:00:00:09"
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}, seed: []store.AssociationEvent{
		{AtMS: 100_000, DeviceID: 1, ClientMAC: mac, Action: "connect", Iface: "phy0-ap0"},
		{AtMS: 300_000, DeviceID: 1, ClientMAC: mac, Action: "disconnect", Iface: "phy0-ap0"},
		{AtMS: 200_000, DeviceID: 2, ClientMAC: mac, Action: "roam", Iface: "phy1-ap0", FromDeviceID: 1},
	}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff", PID: 10}
	for _, page := range []struct {
		device int64
		row    observability.LogEntry
	}{
		{2, observability.LogEntry{ID: 1, TimeMS: 400_000, Priority: 30, Message: "phy1-ap0: AP-STA-DISCONNECTED " + mac}},
		{3, observability.LogEntry{ID: 1, TimeMS: 410_000, Priority: 30, Message: "phy2-ap0: AP-STA-CONNECTED " + mac}},
	} {
		if err := ingestor.record(context.Background(), page.device, time.UnixMilli(int64(page.row.TimeMS)+1_000), epoch,
			[]observability.LogEntry{page.row}); err != nil {
			t.Fatal(err)
		}
	}
	if got := db.pages[1].Associations; len(got) != 1 || got[0].Action != "roam" || got[0].FromDeviceID != 2 {
		t.Fatalf("associations=%+v, want the roam from device 2", got)
	}
}

// A restart after A's departure (300 s) was read but before B's earlier join
// (200 s, make before break) was: the replayed seed keeps the attachment's
// start, so the join is still the roam.
func TestLogIngestRestartBeforeAnOvertakenJoinKeepsTheRoam(t *testing.T) {
	mac := "02:00:00:00:00:09"
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}, seed: []store.AssociationEvent{
		{AtMS: 100_000, DeviceID: 1, ClientMAC: mac, Action: "connect", Iface: "phy0-ap0"},
		{AtMS: 300_000, DeviceID: 1, ClientMAC: mac, Action: "disconnect", Iface: "phy0-ap0"},
	}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{BootID: "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff", PID: 10}
	join := observability.LogEntry{ID: 1, TimeMS: 200_000, Priority: 30, Message: "phy1-ap0: AP-STA-CONNECTED " + mac}
	if err := ingestor.record(context.Background(), 2, time.UnixMilli(301_000), epoch,
		[]observability.LogEntry{join}); err != nil {
		t.Fatal(err)
	}
	if got := db.pages[0].Associations; len(got) != 1 || got[0].Action != "roam" || got[0].FromDeviceID != 1 {
		t.Fatalf("associations=%+v, want the roam from device 1", got)
	}
}

func TestLogIngestRestartIgnoresLateCrossDeviceRowsAtMillisecondPrecision(t *testing.T) {
	db := &fakeLogIngestStore{cursors: map[int64]store.IngestCursor{}, seed: []store.AssociationEvent{{
		AtMS: 110_500, DeviceID: 2, ClientMAC: "02:00:00:00:00:09", Action: "connect", Iface: "phy1-ap0",
	}}}
	ingestor := newLogIngestor(db)
	epoch := observability.LogEpoch{
		BootID: "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff", PID: 10,
	}
	late := observability.LogEntry{ID: 1, TimeMS: 110_400, Priority: 30,
		Message: "phy0-ap0: AP-STA-CONNECTED 02:00:00:00:00:09"}
	if err := ingestor.record(context.Background(), 1, time.UnixMilli(111_000), epoch,
		[]observability.LogEntry{late}); err != nil {
		t.Fatal(err)
	}
	if got := db.attempts[0][0]; got.Action != "" || got.Event != "openwrt.log" {
		t.Fatalf("late raw row remained authoritative: %+v", got)
	}
	next := observability.LogEntry{ID: 1, TimeMS: 110_600, Priority: 30,
		Message: "phy2-ap0: AP-STA-CONNECTED 02:00:00:00:00:09"}
	if err := ingestor.record(context.Background(), 3, time.UnixMilli(112_000), epoch,
		[]observability.LogEntry{next}); err != nil {
		t.Fatal(err)
	}
	got := db.attempts[1][0]
	if got.Event != "client.roam" || got.Detail.(map[string]any)["from_device_id"] != int64(2) {
		t.Fatalf("restart state was rewound: %+v", got)
	}
}

// The hardware capture in docs/evidence (one access point, three clients,
// logd's message shape) has twelve station lines; hostapd logs most changes
// twice, so the 30-day history keeps only the seven that change a client's
// state, each on its real interface, and amends the one reconnect whose
// second line carries auth_alg=ft.
func TestLogIngestKeepsOneAssociationRowPerChangeFromARealCapture(t *testing.T) {
	file, err := os.Open("../../docs/evidence/2026-08-17-pmf-wedge.log")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	correlator := observability.NewAssociationCorrelator()
	var lines, rows, amends int
	state := map[string]string{}
	scanner := bufio.NewScanner(file)
	for id := uint32(1); scanner.Scan(); id++ {
		stamp, rest, ok := strings.Cut(scanner.Text(), " daemon.")
		if !ok {
			continue
		}
		at, err := time.Parse("Mon Jan _2 15:04:05 2006", stamp)
		if err != nil {
			t.Fatalf("%q: %v", stamp, err)
		}
		_, message, _ := strings.Cut(rest, " ")
		row := observability.LogEntry{ID: id, TimeMS: uint64(at.UnixMilli()), Priority: 29, Message: message}
		event, association := logStoreEvent(1, at.UnixMilli(), "boot", row, correlator)
		if event.Category == "client" {
			lines++
		}
		if association == nil {
			continue
		}
		if association.AmendFast {
			if amends++; association.ClientMAC != "02:00:00:00:00:01" || state[association.ClientMAC] != "connect" {
				t.Fatalf("amend %+v after %q", association, state[association.ClientMAC])
			}
			continue
		}
		rows++
		if association.Iface != "phy0-ap0" || state[association.ClientMAC] == association.Action {
			t.Fatalf("row %d: %+v after %q", rows, association, state[association.ClientMAC])
		}
		state[association.ClientMAC] = association.Action
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if lines != 12 || rows != 7 || amends != 1 {
		t.Fatalf("station lines=%d association rows=%d amends=%d", lines, rows, amends)
	}
}

func TestLogIngestExplainsKeyFailuresACompletedFastRoamFollows(t *testing.T) {
	const failed = "hostapd: phy1-ap0: nl80211: kernel reports: key addition failed"
	const joined = "hostapd: phy1-ap0: AP-STA-CONNECTED 02:00:00:00:c0:01 auth_alg=ft"
	key := func(id uint32, at uint64) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: at, Priority: 27, Message: failed}
	}
	line := func(id uint32, at uint64, message string) observability.LogEntry {
		return observability.LogEntry{ID: id, TimeMS: at, Priority: 29, Message: message}
	}
	for _, tc := range []struct {
		name  string
		pages [][]observability.LogEntry
		// want is the severity of each key failure, in log order.
		want []string
	}{
		{"one failure, then the join", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 100_020, "hostapd: phy1-ap0: STA 02:00:00:00:c0:01 IEEE 802.11: associated (aid 1)"), line(3, 100_040, joined)},
		}, []string{"info"}},
		{"burst before one join", [][]observability.LogEntry{
			{key(1, 100_000), key(2, 100_010), line(3, 101_000, joined)},
		}, []string{"info", "info"}},
		{"join in the next read", [][]observability.LogEntry{
			{line(1, 90_000, "ordinary"), key(2, 100_000)}, {key(2, 100_000), line(3, 100_500, joined)},
		}, []string{"info"}},
		{"no join", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 101_000, "hostapd: phy1-ap0: STA 02:00:00:00:c0:01 IEEE 802.11: deauthenticated due to local deauth request")},
		}, []string{"error"}},
		{"join too late, with its own failure", [][]observability.LogEntry{
			{key(1, 100_000), key(2, 141_000), line(3, 141_010, joined)},
		}, []string{"error", "info"}},
		{"join by a full handshake", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 100_040, "hostapd: phy1-ap0: AP-STA-CONNECTED 02:00:00:00:c0:01 auth_alg=open")},
		}, []string{"error"}},
		{"join on another interface", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 100_040, "hostapd: phy0-ap0: AP-STA-CONNECTED 02:00:00:00:c0:01 auth_alg=ft")},
		}, []string{"info"}},
		{"join after the window", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 102_001, joined)},
		}, []string{"error"}},
		{"failure after the join", [][]observability.LogEntry{
			{line(1, 100_000, joined), key(2, 100_040)},
		}, []string{"error"}},
		// hostapd offers the key before the join and again after it. Only the
		// first refusal is expected; the second leaves the client without one.
		{"refused again after the join", [][]observability.LogEntry{
			{key(1, 100_000), line(2, 100_040, joined), key(3, 100_050)},
			{key(3, 100_050), line(4, 101_000, strings.Replace(joined, "c0:01", "c0:02", 1))},
		}, []string{"info", "error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d := openDaemon(t)
			adopted := int64(1)
			var ids []int64
			for _, mac := range []string{"02:00:00:00:00:01", "02:00:00:00:00:02"} {
				dev := &store.Device{MAC: mac, Host: "192.0.2." + mac[len(mac)-1:], Name: mac, Role: "ap", AdoptedAt: &adopted}
				if err := d.Store.UpsertDevice(ctx, dev); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, dev.ID)
			}
			ingestor := newLogIngestor(d.Store)
			epoch := observability.LogEpoch{BootID: "11111111-2222-4333-8444-555555555555", PID: 81}
			// A failure at another access point long before the join here is
			// not explained by it.
			if err := ingestor.record(ctx, ids[1], time.UnixMilli(100_000), epoch,
				[]observability.LogEntry{key(1, 60_000)}); err != nil {
				t.Fatal(err)
			}
			for _, page := range tc.pages {
				if err := ingestor.record(ctx, ids[0], time.UnixMilli(int64(page[len(page)-1].TimeMS)), epoch, page); err != nil {
					t.Fatal(err)
				}
			}
			events, err := d.Store.QueryEvents(ctx, "", "", 100)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for i := len(events) - 1; i >= 0; i-- {
				event := events[i]
				blob, _ := json.Marshal(event.Detail)
				var detail map[string]any
				if json.Unmarshal(blob, &detail) != nil || detail["message"] != failed {
					continue
				}
				if *event.DeviceID == ids[1] {
					if event.Severity != "error" {
						t.Errorf("the other access point's failure is %q", event.Severity)
					}
					continue
				}
				got = append(got, event.Severity)
				explained := detail["explanation"] != nil
				if explained != (event.Severity == "info") || detail["priority"] != float64(27) || event.InIface != "phy1-ap0" {
					t.Errorf("severity=%q iface=%q detail=%v", event.Severity, event.InIface, detail)
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("severities=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestLogIngestAbandonedFastRoams(t *testing.T) {
	const failed = "hostapd: phy0-ap0: nl80211: kernel reports: key addition failed"
	const noKey = "hostapd: FT: Unsupported KCK length 0"
	const joined = "hostapd: phy1-ap0: AP-STA-CONNECTED 02:00:00:00:c0:01 auth_alg=ft"
	const driver = "hostapd: nl80211: nl80211_recv_beacons->nl_recvmsgs failed: -5"
	attempt := []observability.LogEntry{{ID: 1, TimeMS: 100_000, Priority: 27, Message: failed}, {ID: 2, TimeMS: 100_040, Priority: 28, Message: noKey},
		{ID: 3, TimeMS: 100_045, Priority: 27, Message: driver}}
	// The same attempt after a fast join on its own interface: the refused key
	// is the one a joined client needed.
	afterJoin := append([]observability.LogEntry{{ID: 1, TimeMS: 99_990, Priority: 29,
		Message: "hostapd: phy0-ap0: AP-STA-CONNECTED 02:00:00:00:c0:02 auth_alg=ft"}}, attempt...)
	for i := range afterJoin {
		afterJoin[i].ID = uint32(i + 1)
	}
	join := func(at uint64, message string) []observability.LogEntry {
		return []observability.LogEntry{{ID: 1, TimeMS: at, Priority: 29, Message: message}}
	}
	for _, tc := range []struct {
		name      string
		attempt   []observability.LogEntry
		joinFirst bool
		join      []observability.LogEntry
		want      string
	}{
		{"attempt read first", attempt, false, join(100_050, joined), "info,info"},
		{"join read first", attempt, true, join(100_050, joined), "info,info"},
		{"join too late", attempt, false, join(103_000, joined), "error,warning"},
		{"join before", attempt, true, join(99_000, joined), "error,warning"},
		{"ordinary join", attempt, false, join(100_050, strings.Replace(joined, "=ft", "=open", 1)), "error,warning"},
		{"key refused after its own join", afterJoin, false, join(100_050, joined), "error,info"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, d, adopted := context.Background(), openDaemon(t), int64(1)
			var ids []int64
			for _, mac := range []string{"02:00:00:00:00:01", "02:00:00:00:00:02"} {
				dev := &store.Device{MAC: mac, Host: "192.0.2." + mac[len(mac)-1:], Name: mac, Role: "ap", AdoptedAt: &adopted}
				if err := d.Store.UpsertDevice(ctx, dev); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, dev.ID)
			}
			epoch := observability.LogEpoch{BootID: "11111111-2222-4333-8444-555555555555", PID: 81}
			steps := []struct {
				id   int64
				rows []observability.LogEntry
			}{{ids[0], tc.attempt}, {ids[1], tc.join}}
			if tc.joinFirst {
				steps[0], steps[1] = steps[1], steps[0]
			}
			for _, step := range steps {
				// A new ingestor each time: a controller restart between the
				// two reads must not matter.
				if err := newLogIngestor(d.Store).record(ctx, step.id, time.UnixMilli(110_000), epoch, step.rows); err != nil {
					t.Fatal(err)
				}
			}
			events, err := d.Store.QueryEvents(ctx, "", "", 100)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, event := range events {
				blob, _ := json.Marshal(event.Detail)
				var detail map[string]any
				_ = json.Unmarshal(blob, &detail)
				message, _ := detail["message"].(string)
				got[message] = event.Severity
				if message == failed && (detail["joined_device_id"] == float64(ids[1])) != (event.Severity == "info") {
					t.Errorf("detail=%v", detail)
				}
			}
			if got[driver] != "error" {
				t.Errorf("another hostapd error was stored as %q", got[driver])
			}
			if s := got[failed] + "," + got[noKey]; s != tc.want {
				t.Fatalf("severities=%s, want %s", s, tc.want)
			}
		})
	}
}

// What decides a line is what the routers logged, not the order their logs
// were read in, how long ago, or what the association history kept of it.
func TestLogIngestExplainsFastRoamLinesInAnyReadOrder(t *testing.T) {
	const failed = "hostapd: phy1-ap0: nl80211: kernel reports: key addition failed"
	const mac = "02:00:00:00:c0:01"
	key := func(at uint64) observability.LogEntry {
		return observability.LogEntry{TimeMS: at, Priority: 27, Message: failed}
	}
	// hostapd logs two lines for each join; only the second names the method.
	join := func(at uint64, iface, client, auth string) []observability.LogEntry {
		return []observability.LogEntry{
			{TimeMS: at - 5, Priority: 30, Message: "hostapd: " + iface + ": STA " + client + " IEEE 802.11: associated (aid 1)"},
			{TimeMS: at, Priority: 29, Message: "hostapd: " + iface + ": AP-STA-CONNECTED " + client + " auth_alg=" + auth},
		}
	}
	page := func(parts ...any) []observability.LogEntry {
		var out []observability.LogEntry
		for _, part := range parts {
			switch part := part.(type) {
			case observability.LogEntry:
				out = append(out, part)
			case []observability.LogEntry:
				out = append(out, part...)
			}
		}
		for i := range out {
			out[i].ID = uint32(i + 1)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		// logs is one page from each of two access points; readAt is when the
		// controller reads them.
		logs   [2][]observability.LogEntry
		readAt int64
		want   map[string]string
	}{
		{"refused after its own join, then a roam back", [2][]observability.LogEntry{
			page(join(101_000, "phy0-ap0", mac, "ft")),
			page(join(100_000, "phy1-ap0", mac, "ft"), key(100_020)),
		}, 110_000, map[string]string{"1/100020": "error"}},
		{"there and back between two reads", [2][]observability.LogEntry{
			page(join(90_000, "phy1-ap0", mac, "ft"), key(109_980), join(110_000, "phy1-ap0", mac, "ft")),
			page(key(99_980), join(100_000, "phy1-ap0", mac, "ft")),
		}, 120_000, map[string]string{"0/109980": "info", "1/99980": "info"}},
		{"an old backlog", [2][]observability.LogEntry{
			page(key(100_000), join(100_050, "phy1-ap0", mac, "ft")), page(),
		}, 100_000 + 5*60*60*1000, map[string]string{"0/100000": "info"}},
		{"a full-handshake join a later fast one amends", [2][]observability.LogEntry{
			page(key(50_000), join(50_040, "phy1-ap0", mac, "open"), key(100_000), join(100_050, "phy1-ap0", mac, "ft")), page(),
		}, 110_000, map[string]string{"0/50000": "error", "0/100000": "info"}},
		{"refused after a full handshake while another client roams", [2][]observability.LogEntry{
			page(join(100_000, "phy1-ap0", mac, "open"), key(100_100)),
			page(join(101_000, "phy1-ap0", "02:00:00:00:c0:02", "ft")),
		}, 110_000, map[string]string{"0/100100": "error"}},
	} {
		for _, order := range [][2]int{{0, 1}, {1, 0}} {
			t.Run(fmt.Sprintf("%s, access point %d first", tc.name, order[0]), func(t *testing.T) {
				ctx, d, adopted := context.Background(), openDaemon(t), int64(1)
				ids := map[int64]int{}
				var devices [2]int64
				for i := range devices {
					dev := &store.Device{MAC: fmt.Sprintf("02:00:00:00:00:%02x", i+1), Host: fmt.Sprintf("192.0.2.%d", i+1),
						Name: fmt.Sprintf("ap-%d", i), Role: "ap", AdoptedAt: &adopted}
					if err := d.Store.UpsertDevice(ctx, dev); err != nil {
						t.Fatal(err)
					}
					devices[i], ids[dev.ID] = dev.ID, i
				}
				ingestor := newLogIngestor(d.Store)
				epoch := observability.LogEpoch{BootID: "11111111-2222-4333-8444-555555555555", PID: 81}
				for _, i := range order {
					if len(tc.logs[i]) == 0 {
						continue
					}
					if err := ingestor.record(ctx, devices[i], time.UnixMilli(tc.readAt), epoch, tc.logs[i]); err != nil {
						t.Fatal(err)
					}
				}
				events, err := d.Store.QueryEvents(ctx, "", "", 100)
				if err != nil {
					t.Fatal(err)
				}
				got := map[string]string{}
				for _, event := range events {
					blob, _ := json.Marshal(event.Detail)
					var detail struct {
						Message string `json:"message"`
						At      int64  `json:"source_time_ms"`
					}
					if json.Unmarshal(blob, &detail) == nil && detail.Message == failed {
						got[fmt.Sprintf("%d/%d", ids[*event.DeviceID], detail.At)] = event.Severity
					}
				}
				if fmt.Sprint(got) != fmt.Sprint(tc.want) {
					t.Fatalf("severities=%v, want %v", got, tc.want)
				}
			})
		}
	}
}

// A router without a battery clock starts each boot at the same time, so a
// join after a reboot can carry a time just after a failure before it.
func TestLogIngestDoesNotExplainAFailureFromAnEarlierBoot(t *testing.T) {
	ctx, d, adopted := context.Background(), openDaemon(t), int64(1)
	dev := &store.Device{MAC: "02:00:00:00:00:01", Host: "192.0.2.1", Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	ingestor := newLogIngestor(d.Store)
	for i, step := range []struct {
		boot string
		line observability.LogEntry
	}{
		{"11111111-2222-4333-8444-555555555555", observability.LogEntry{ID: 1, TimeMS: 100_000, Priority: 27,
			Message: "hostapd: phy1-ap0: nl80211: kernel reports: key addition failed"}},
		{"66666666-7777-4888-9999-aaaaaaaaaaaa", observability.LogEntry{ID: 1, TimeMS: 100_900, Priority: 29,
			Message: "hostapd: phy1-ap0: AP-STA-CONNECTED 02:00:00:00:c0:01 auth_alg=ft"}},
	} {
		epoch := observability.LogEpoch{BootID: step.boot, PID: 81}
		if err := ingestor.record(ctx, dev.ID, time.UnixMilli(int64(200_000+i*7_200_000)), epoch, []observability.LogEntry{step.line}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := d.Store.QueryEvents(ctx, "", "error", 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("errors=%+v err=%v, want the failure from before the reboot kept", events, err)
	}
}
