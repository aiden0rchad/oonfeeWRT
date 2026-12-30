package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func insertAssociation(t *testing.T, db *DB, atMS int64, mac string, deviceID int64) {
	t.Helper()
	if _, err := db.sql.Exec(`INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id)
VALUES (?,?,?,?,?)`, atMS, atMS, mac, "connect", deviceID); err != nil {
		t.Fatal(err)
	}
}

func associationTimes(t *testing.T, db *DB) []int64 {
	t.Helper()
	rows, err := db.sql.Query(`SELECT at_ms FROM association_events ORDER BY at_ms, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			t.Fatal(err)
		}
		out = append(out, at)
	}
	return out
}

// prunedThrough returns the retention marks: the newest router time and the
// newest controller read time of a deleted row.
func prunedThrough(t *testing.T, db *DB) (int64, int64) {
	t.Helper()
	var through, read int64
	if err := db.sql.QueryRow(`SELECT COALESCE(MAX(pruned_through_ms),0), COALESCE(MAX(pruned_ingested_through_ms),0)
  FROM association_retention WHERE id=1`).Scan(&through, &read); err != nil {
		t.Fatal(err)
	}
	return through, read
}

// D21: association history is kept for 30 days. A row older than the cut
// goes, a row at it stays, and the report learns where the deletion reached
// on both clocks: a row a router with a slow clock stamped before the cut
// goes by its router time, but it was read recently, which the roaming
// alert's mark says.
func TestAssociationRetentionCutsAtThirtyDays(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cut := now.Add(-30 * 24 * time.Hour).UnixMilli()
	insertAssociation(t, db, cut-60_000, "aa:00:00:00:00:01", 1)
	insertAssociation(t, db, cut-1, "aa:00:00:00:00:02", 1)
	insertAssociation(t, db, cut, "aa:00:00:00:00:03", 1)
	insertAssociation(t, db, now.UnixMilli()-1_000, "aa:00:00:00:00:04", 1)
	readLately := now.UnixMilli() - 600_000
	if _, err := db.sql.Exec(`INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id)
VALUES (?,?,?,?,?)`, cut-30_000, readLately, "aa:00:00:00:00:05", "connect", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO association_readers (id, device_id, since_ms) VALUES (1, 1, ?)`, cut-120_000); err != nil {
		t.Fatal(err)
	}
	for _, span := range [][2]int64{{cut - 120_000, cut - 1}, {cut - 1_000, cut + 1_000}} {
		if _, err := db.sql.Exec(`INSERT INTO association_coverage (reader_id, start_ms, end_ms) VALUES (1,?,?)`, span[0], span[1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	got := associationTimes(t, db)
	if len(got) != 2 || got[0] != cut || got[1] != now.UnixMilli()-1_000 {
		t.Fatalf("kept %v, want the row at the cut and the recent one", got)
	}
	if through, read := prunedThrough(t, db); through != cut-1 || read != readLately {
		t.Fatalf("pruned through %d read %d, want %d read %d", through, read, cut-1, readLately)
	}
	// A span that ended before the cut proves nothing about retained rows and
	// goes; one that runs across the cut still bounds the rows in it. The
	// reader keeps the router's first read.
	rows, err := db.sql.Query(`SELECT start_ms, end_ms FROM association_coverage ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var spans [][2]int64
	for rows.Next() {
		var span [2]int64
		if err := rows.Scan(&span[0], &span[1]); err != nil {
			t.Fatal(err)
		}
		spans = append(spans, span)
	}
	if len(spans) != 1 || spans[0] != [2]int64{cut - 1_000, cut + 1_000} {
		t.Fatalf("coverage spans left: %v", spans)
	}
}

// Each current reader's newest span survives the age cut however old, since
// the next page extends it; a removed router's reader goes with its last
// span, and one removed inside the window stays.
func TestAssociationRetentionKeepsNewestSpanAndDropsRemovedReaders(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2, 3)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cut := now.Add(-30 * 24 * time.Hour).UnixMilli()
	if _, err := db.sql.Exec(`INSERT INTO association_readers (id, device_id, since_ms, removed_ms) VALUES
 (1, 1, ?, NULL), (2, 2, ?, ?), (3, 3, ?, ?)`, cut-200_000, cut-200_000, cut-100_000, cut-200_000, cut+100_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO association_coverage (reader_id, start_ms, end_ms) VALUES
 (1, ?, ?), (2, ?, ?), (3, ?, ?)`, cut-200_000, cut-150_000, cut-200_000, cut-100_000, cut-200_000, cut-150_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	var readers, spans string
	if err := db.sql.QueryRow(`SELECT
 (SELECT group_concat(id) FROM (SELECT id FROM association_readers ORDER BY id)),
 (SELECT group_concat(reader_id) FROM (SELECT reader_id FROM association_coverage ORDER BY id))`).Scan(&readers, &spans); err != nil {
		t.Fatal(err)
	}
	if readers != "1,3" || spans != "1" {
		t.Fatalf("readers %q spans %q, want readers 1,3 and reader 1's span", readers, spans)
	}
}

// D21: at most 200,000 rows, oldest router time first. The cap applies even
// inside the 30 days, and its deletion is recorded like the age cut's.
func TestAssociationRetentionCapsAtTwoHundredThousandRowsOldestFirst(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	base := now.Add(-24 * time.Hour).UnixMilli()
	// 200,002 rows a millisecond apart, all inside the age window, inserted
	// newest first so insertion order cannot stand in for router time.
	if _, err := db.sql.Exec(`WITH RECURSIVE n(i) AS (SELECT 200001 UNION ALL SELECT i-1 FROM n WHERE i > 0)
INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id)
SELECT ?+i, ?+i, printf('aa:00:00:%02x:%02x:%02x', (i>>16)&255, (i>>8)&255, i&255), 'connect', 1 FROM n`, base, base); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	var n int
	var oldest int64
	if err := db.sql.QueryRow(`SELECT COUNT(*), MIN(at_ms) FROM association_events`).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != 200_000 || oldest != base+2 {
		t.Fatalf("kept %d rows from %d, want 200000 from %d", n, oldest, base+2)
	}
	if through, read := prunedThrough(t, db); through != base+1 || read != base+1 {
		t.Fatalf("pruned through %d read %d, want %d", through, read, base+1)
	}
	// Under the cap nothing more goes, and the mark never moves back.
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	if through, read := prunedThrough(t, db); through != base+1 || read != base+1 {
		t.Fatalf("second prune moved the marks to %d, %d", through, read)
	}
}

// Rows tied on router time are cut by id, so the newest insert of a tie
// survives and the count is exact.
func TestAssociationCapBreaksTiesByInsertOrder(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour).UnixMilli()
	for i := range 3 {
		insertAssociation(t, db, at, fmt.Sprintf("aa:00:00:00:00:%02d", i), 1)
	}
	if _, err := db.Prune(ctx, now, Retention{MaxAssociationEvents: 2}); err != nil {
		t.Fatal(err)
	}
	var macs []string
	rows, err := db.sql.Query(`SELECT client_mac FROM association_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var mac string
		if err := rows.Scan(&mac); err != nil {
			t.Fatal(err)
		}
		macs = append(macs, mac)
	}
	if len(macs) != 2 || macs[0] != "aa:00:00:00:00:01" || macs[1] != "aa:00:00:00:00:02" {
		t.Fatalf("kept %v", macs)
	}
}

func associationPage(deviceID int64, boot string, at int64, coverage CoverageStep, ids ...uint64) LogPage {
	page := LogPage{Coverage: coverage, Cursor: IngestCursor{DeviceID: deviceID, Source: "openwrt-logd",
		BootID: boot, Cursor: fmt.Sprintf("pos-%d", at), UpdatedAt: at}}
	for i, id := range ids {
		page.Events = append(page.Events, Event{TS: at / 1000, DeviceID: &deviceID, Category: "client",
			Severity: "info", Event: "client.connect", Source: "openwrt-logd", SourceID: fmt.Sprint(id),
			SourceBoot: boot, IngestedAt: at, ClientMAC: "aa:bb:cc:00:00:01", Action: "connect"})
		page.Associations = append(page.Associations, AssociationRecord{Event: i, AtMS: at - 500,
			ClientMAC: "AA:BB:CC:00:00:01", Action: "connect", DeviceID: deviceID, Iface: "phy0-ap0"})
	}
	return page
}

// A page whose only hostapd line made no transition still marks its router as
// one a roam count needs, and a roam keeps the log of the access point it left
// after that device is removed, where its device ID is gone.
func TestAppendLogPageKeepsWiFiRoutersAndTheRoamsOrigin(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	quiet := associationPage(2, "b:2:0", 10_000, CoverageExtend)
	quiet.Wireless = true
	roam := associationPage(1, "b:1:0", 20_000, CoverageExtend, 1)
	roam.Associations[0].Action, roam.Associations[0].FromDeviceID = "roam", 2
	for i, page := range []LogPage{quiet, roam} {
		if _, err := db.AppendLogPage(ctx, page); err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
	}
	var reader2 int64
	var wireless1, wireless2 int
	if err := db.sql.QueryRow(`SELECT (SELECT id FROM association_readers WHERE device_id=2),
 (SELECT wireless FROM association_readers WHERE device_id=1), (SELECT wireless FROM association_readers WHERE device_id=2)`).
		Scan(&reader2, &wireless1, &wireless2); err != nil {
		t.Fatal(err)
	}
	if wireless1 != 0 || wireless2 != 1 {
		t.Fatalf("wireless flags: device 1 %d (no station line on its page), device 2 %d", wireless1, wireless2)
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveAssociationReaderOn(ctx, tx, 2, 30_000); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM devices WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	period, err := db.AssociationsForPeriod(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(period.Events) != 1 || period.Events[0].FromDeviceID != 0 || period.Events[0].FromReaderID != reader2 || reader2 == 0 {
		t.Fatalf("roam after its origin was removed %+v, want origin log %d", period.Events, reader2)
	}
}

// A page extends its router's newest coverage span, a page after a break
// starts a new one, an empty ring extends nothing, a replayed page adds no
// transition twice and a replayed restart no second span, and a router first
// read empty becomes a reader with no span.
func TestAppendLogPageCoverageAndReplay(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	steps := []LogPage{
		associationPage(1, "b:1:0", 10_000, CoverageExtend, 1),
		associationPage(1, "b:1:0", 70_000, CoverageExtend, 2),
		associationPage(1, "b:1:0", 70_000, CoverageExtend, 2), // replay
		associationPage(1, "b:1:0", 130_000, CoverageNone),
		associationPage(1, "b:1:1", 190_000, CoverageRestart, 3),
		associationPage(1, "b:1:1", 190_000, CoverageRestart, 3), // replayed restart
		associationPage(1, "b:1:1", 250_000, CoverageExtend, 4),
		associationPage(1, "b:1:1", 260_000, CoverageJoin), // empty ring on a read router
		associationPage(2, "b:2:0", 300_000, CoverageJoin), // first read, empty
		associationPage(2, "b:2:0", 360_000, CoverageJoin),
	}
	for i, page := range steps {
		if _, err := db.AppendLogPage(ctx, page); err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
	}
	period, err := db.AssociationsForPeriod(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	want := [][3]int64{{1, 10_000, 70_000}, {1, 190_000, 250_000}}
	if len(period.Coverage) != len(want) {
		t.Fatalf("coverage %+v", period.Coverage)
	}
	for i, span := range period.Coverage {
		if span.ReaderID != want[i][0] || span.StartMS != want[i][1] || span.EndMS != want[i][2] {
			t.Fatalf("coverage %+v, want %v", period.Coverage, want)
		}
	}
	if len(period.Events) != 4 || period.Events[2].CoverageID != period.Coverage[1].ID ||
		period.Events[3].CoverageID != period.Coverage[1].ID ||
		period.Events[0].ClientMAC != "aa:bb:cc:00:00:01" || period.HistoryStartMS != 10_000 {
		t.Fatalf("period %+v", period)
	}
	wantReaders := []AssociationReader{{ID: 1, DeviceID: 1, SinceMS: 10_000}, {ID: 2, DeviceID: 2, SinceMS: 300_000}}
	if len(period.Readers) != 2 || period.Readers[0] != wantReaders[0] || period.Readers[1] != wantReaders[1] {
		t.Fatalf("readers %+v, want %+v", period.Readers, wantReaders)
	}
	// Removing a device ends its reader; a device later given the same ID is
	// a new reader, so the old one's history never speaks for it.
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveAssociationReaderOn(ctx, tx, 2, 400_000); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AppendLogPage(ctx, associationPage(2, "b:2:9", 500_000, CoverageExtend, 9)); err != nil {
		t.Fatal(err)
	}
	period, err = db.AssociationsForPeriod(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(period.Readers) != 3 || period.Readers[1].RemovedMS != 400_000 ||
		period.Readers[2].DeviceID != 2 || period.Readers[2].SinceMS != 500_000 || period.Readers[2].RemovedMS != 0 {
		t.Fatalf("readers after removal %+v", period.Readers)
	}
}

// The restart seed is each client's newest transitions in stored order (not
// router time: the live correlator took them in that order), disconnects
// included; a removed router's row is no seed, nothing read before a log
// break recorded since is one, and neither is a row logged before a clock
// step on its page (no span): the live correlator started over at the step.
func TestAssociationSeed(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2, 3)
	if _, err := db.sql.Exec(`INSERT INTO association_readers (id, device_id, since_ms) VALUES (1, 1, 1);
INSERT INTO association_coverage (id, reader_id, start_ms, end_ms) VALUES (1, 1, 1, 100000)`); err != nil {
		t.Fatal(err)
	}
	insertSpan := func(at, ingested int64, mac, action string, device, span any) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO association_events (at_ms, ingested_at, client_mac, action, device_id, coverage_id)
VALUES (?,?,?,?,?,?)`, at, ingested, mac, action, device, span); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(at, ingested int64, mac, action string, device any) {
		t.Helper()
		insertSpan(at, ingested, mac, action, device, 1)
	}
	insert(10_900, 20_000, "aa:00:00:00:00:01", "connect", 2) // stored first, newer in router time
	insert(10_100, 20_000, "aa:00:00:00:00:01", "disconnect", 1)
	insert(30_000, 40_000, "aa:00:00:00:00:02", "disconnect", 1)
	insert(31_000, 40_000, "aa:00:00:00:00:03", "connect", nil)
	for i := range associationSeedRows + 2 {
		insert(50_000+int64(i), 50_000, "aa:00:00:00:00:04", "connect", 1+int64(i%2))
	}
	// One page: a join at 200 s, then the clock steps back to a departure
	// at 150 s. Replaying the join would make the departure look older.
	insertSpan(200_000, 60_000, "aa:00:00:00:00:05", "connect", 1, nil)
	insert(150_000, 60_000, "aa:00:00:00:00:05", "disconnect", 1)
	got, err := db.AssociationSeed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4+associationSeedRows || got[0].AtMS != 10_900 || got[1].AtMS != 10_100 ||
		got[2].ClientMAC != "aa:00:00:00:00:02" || got[3].AtMS != 50_002 || got[len(got)-2].AtMS != 50_009 ||
		got[len(got)-1].AtMS != 150_000 || got[len(got)-1].Action != "disconnect" {
		t.Fatalf("seed %+v", got)
	}
	if err := db.SaveIngestCursor(ctx, IngestCursor{DeviceID: 3, Source: "openwrt-logd", BootID: "b",
		Cursor: "9", UpdatedAt: 35_000, ContinuityGapAt: 30_000}); err != nil {
		t.Fatal(err)
	}
	got, err = db.AssociationSeed(ctx)
	if err != nil || len(got) != 2+associationSeedRows || got[0].ClientMAC != "aa:00:00:00:00:02" {
		t.Fatalf("seed after a break at 30 s: %+v %v", got, err)
	}
}

// hostapd marks a fast transition only on AP-STA-CONNECTED, after the
// "associated" line that recorded the attachment, sometimes a page later: the
// amend sets that row's flag and adds no row; a replayed amend changes nothing.
func TestAppendLogPageAmendsTheFastTransitionFlag(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	amend := func(deviceID int64, at int64, id uint64) LogPage {
		page := associationPage(deviceID, "b:1:0", at, CoverageExtend, id)
		page.Associations[0] = AssociationRecord{AtMS: 9_500, ClientMAC: "aa:bb:cc:00:00:01", Action: "connect",
			DeviceID: deviceID, Iface: "phy0-ap0", AmendFast: true}
		return page
	}
	for i, page := range []LogPage{
		associationPage(1, "b:1:0", 10_000, CoverageExtend, 1),
		amend(2, 20_000, 1), // another access point's amend touches nothing here
		amend(1, 20_000, 2),
		amend(1, 20_000, 2),
	} {
		if _, err := db.AppendLogPage(ctx, page); err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
		if i == 1 {
			period, err := db.AssociationsForPeriod(ctx, 0, 1_000_000)
			if err != nil || period.Events[0].FastTransition {
				t.Fatalf("other device amended: %+v %v", period.Events, err)
			}
		}
	}
	period, err := db.AssociationsForPeriod(ctx, 0, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(period.Events) != 1 || !period.Events[0].FastTransition || period.Events[0].AtMS != 9_500 {
		t.Fatalf("events %+v", period.Events)
	}
}
