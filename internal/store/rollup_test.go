package store

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// seedDevices creates the device rows the series table's foreign key requires.
// Production never hits this: the collector only polls devices it read out of
// the inventory, so every device_id it reports already exists.
func seedDevices(t *testing.T, db *DB, ids ...int64) {
	t.Helper()
	ctx := context.Background()
	for _, id := range ids {
		if _, err := db.sql.ExecContext(ctx,
			`INSERT INTO devices (id, mac, host, name) VALUES (?,?,?,?)`,
			id, fmt.Sprintf("aa:bb:cc:00:00:%02d", id), "192.0.2.1",
			fmt.Sprintf("dev%d", id)); err != nil {
			t.Fatalf("seed device %d: %v", id, err)
		}
	}
}

func rows(deviceID int64, kind, key string, base int64, vals ...[4]float64) []RollupRow {
	out := make([]RollupRow, 0, len(vals))
	for i, v := range vals {
		out = append(out, RollupRow{
			DeviceID: deviceID, Kind: kind, Key: key,
			TS:  base + int64(i)*300,
			Avg: v[0], Min: v[1], Max: v[2], Cnt: int(v[3]),
		})
	}
	return out
}

func TestWriteRollupsCreatesSeriesOnce(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)

	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute).Unix()
	in := rows(1, "iface_rx_bps", "eth0", base,
		[4]float64{100, 50, 150, 12},
		[4]float64{200, 100, 300, 12})
	if err := db.WriteRollups(ctx, in); err != nil {
		t.Fatalf("WriteRollups: %v", err)
	}
	// A second flush of the same series must reuse its row rather than fail on
	// the unique constraint or create a duplicate.
	if err := db.WriteRollups(ctx, rows(1, "iface_rx_bps", "eth0", base+600,
		[4]float64{300, 200, 400, 12})); err != nil {
		t.Fatalf("second WriteRollups: %v", err)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM series`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("series rows = %d, want 1", n)
	}

	got, err := db.QuerySeries(ctx, 1, "iface_rx_bps", "eth0",
		time.Unix(base, 0), time.Unix(base+3600, 0), false)
	if err != nil {
		t.Fatalf("QuerySeries: %v", err)
	}
	if len(got.Points) != 3 {
		t.Fatalf("got %d points, want 3", len(got.Points))
	}
	if got.Points[0].Avg != 100 || got.Points[2].Avg != 300 {
		t.Errorf("points out of order or wrong: %+v", got.Points)
	}
}

// Rollups name their series by number alone, and SQLite hands a freed number to
// the next series. Rows left under a number whose series is gone (a database
// from before device removal deleted its rollups in its own transaction, or a
// restored one, with the orphan sweep failed) are not the new series' history.
func TestWriteRollupsGivesANewSeriesNoStaleRowsUnderItsNumber(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Hour).Unix()
	if err := db.WriteRollups(ctx, rows(1, "load1", "", base, [4]float64{1, 1, 1, 1})); err != nil {
		t.Fatal(err)
	}
	var stale int64
	if err := db.SQL().QueryRowContext(ctx, `SELECT MAX(id) + 1 FROM series`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"rollup_5m", "rollup_1h"} {
		if _, err := db.SQL().ExecContext(ctx, `INSERT INTO `+table+` (series_id, ts, avg, min, max, cnt) VALUES (?, ?, 9, 9, 9, 9)`, stale, base); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.WriteRollups(ctx, rows(1, "mem_pct", "", base+300, [4]float64{40, 40, 40, 1})); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.SQL().QueryRowContext(ctx, `SELECT id FROM series WHERE device_id = 1 AND kind = 'mem_pct'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != stale {
		t.Fatalf("the new series got number %d, not the freed %d; the test shows nothing", id, stale)
	}
	for _, table := range []string{"rollup_5m", "rollup_1h"} {
		var n int
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE series_id = ? AND cnt = 9`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s: the new series kept %d stale rows", table, n)
		}
	}
}

func TestWriteRollupsSkipsOnlyRowsWhoseDeviceWasDeleted(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Truncate(5 * time.Minute).Unix()
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "ap_airtime_pct", Key: "phy0-ap0", TS: base, Avg: 80, Cnt: 5},
		{DeviceID: 2, Kind: "sys_load1", TS: base, Avg: 0.2, Cnt: 5},
	}); err != nil {
		t.Fatalf("a deleted device discarded the surviving device's window: %v", err)
	}
	var deleted, surviving, rollups int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM series WHERE device_id=1`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM series WHERE device_id=2`).Scan(&surviving); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rollup_5m`).Scan(&rollups); err != nil {
		t.Fatal(err)
	}
	if deleted != 0 || surviving != 1 || rollups != 1 {
		t.Fatalf("series after stale flush: deleted=%d surviving=%d rollups=%d; want 0,1,1",
			deleted, surviving, rollups)
	}
}

// The poll history starts at the first poll outcome window still stored: to
// the minute while its five-minute row is kept, then at the hour that held it
// (earlier, so its first windows count as unpolled, never as answered or
// unanswered). A row dropped with its deleted device never vouches for an
// earlier start, and removing the router polled first moves the start to the
// earliest window of one still adopted.
func TestPollHistoryStartFollowsTheStoredPollWindows(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2, 3)
	if _, ok, err := db.PollHistoryStart(ctx); err != nil || ok {
		t.Fatalf("history start before any row: ok=%v err=%v, want none", ok, err)
	}
	hour := time.Now().Truncate(time.Hour).Add(-20 * 24 * time.Hour).Unix()
	first := hour + 1500 // 25 minutes into the hour
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=3`); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "poll_answered", TS: first, Avg: 1, Min: 1, Max: 1, Cnt: 5},
		{DeviceID: 2, Kind: "poll_answered", TS: hour + 3600, Avg: 1, Min: 1, Max: 1, Cnt: 5},
		{DeviceID: 3, Kind: "poll_answered", TS: hour - 3600, Avg: 1, Min: 1, Max: 1, Cnt: 5},
		{DeviceID: 2, Kind: "sys_mem_pct", TS: hour - 7200, Avg: 40, Min: 40, Max: 40, Cnt: 5},
	}); err != nil {
		t.Fatal(err)
	}
	want := func(stage string, ts int64) {
		t.Helper()
		if got, ok, err := db.PollHistoryStart(ctx); err != nil || !ok || got != ts {
			t.Fatalf("%s: history start = %d (ok=%v, err=%v), want %d", stage, got, ok, err, ts)
		}
	}
	want("stored", first)
	if err := db.FoldHourly(ctx, time.Unix(hour+3*3600, 0)); err != nil {
		t.Fatal(err)
	}
	want("folded, five-minute rows kept", first)
	if _, err := db.Prune(ctx, time.Now(), DefaultRetention()); err != nil {
		t.Fatal(err)
	}
	want("five-minute rows pruned", hour)
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	want("first router removed", hour+3600)
}

// An interface known only from an hourly row (its five-minute rows pruned)
// belongs to a period only once that whole hour ends by the period's end: the
// row is stamped :00 but may hold nothing earlier than a reading at :50.
func TestSeriesKeysStoredBeforeNeedsTheWholeHourOfHourlyEvidence(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Now().Truncate(time.Hour).Add(-30 * 24 * time.Hour).Unix()
	if _, err := db.SQL().ExecContext(ctx, `INSERT INTO series (id, device_id, kind, key) VALUES (90, 1, 'iface_rx_bps', 'lan');
		INSERT INTO rollup_1h (series_id, ts, avg, min, max, cnt) VALUES (90, ?, 1, 1, 1, 1)`, hour); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		before int64
		want   int
	}{{hour + 1500, 0}, {hour + 3599, 0}, {hour + 3600, 1}} {
		keys, err := db.SeriesKeysStoredBefore(ctx, 1, "iface_rx_bps", c.before)
		if err != nil || len(keys) != c.want {
			t.Fatalf("keys before hour+%d = %v (err %v), want %d", c.before-hour, keys, err, c.want)
		}
	}
}

// A window is one window however many flushes wrote it: a restart inside it
// (4 answered polls, then 1 unanswered) leaves one window row holding the
// merged share, and the hour averages windows, so a router that answered
// nothing in its next, backed-off window is at 0.4, not weighted by polls.
// A caller cannot write a window row of its own, and folding a constant
// reading gives that reading back rather than a rounding error above it.
func TestWriteRollupsDerivesOneWindowRowPerWindow(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Now().Truncate(time.Hour).Add(-2 * time.Hour).Unix()
	for _, flush := range [][]RollupRow{
		{{DeviceID: 1, Kind: PollAnsweredKind, TS: hour, Avg: 1, Min: 1, Max: 1, Cnt: 4, PollFirst: 1, PollLast: 4},
			{DeviceID: 1, Kind: "sys_mem_pct", TS: hour, Avg: 0.1, Min: 0.1, Max: 0.1, Cnt: 1, PollFirst: 1, PollLast: 1},
			{DeviceID: 1, Kind: PollWindowAnsweredKind, TS: hour + 600, Avg: 0.1, Min: 0.1, Max: 0.1, Cnt: 9}},
		{{DeviceID: 1, Kind: PollAnsweredKind, TS: hour, Avg: 0, Min: 0, Max: 0, Cnt: 1, PollFirst: 5, PollLast: 5},
			{DeviceID: 1, Kind: "sys_mem_pct", TS: hour, Avg: 0.1, Min: 0.1, Max: 0.1, Cnt: 2, PollFirst: 2, PollLast: 3},
			{DeviceID: 1, Kind: PollAnsweredKind, TS: hour + 300, Avg: 0, Min: 0, Max: 0, Cnt: 1, PollFirst: 6, PollLast: 6}},
	} {
		if err := db.WriteRollups(ctx, flush); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.FoldHourly(ctx, time.Unix(hour+3600, 0)); err != nil {
		t.Fatal(err)
	}
	read := func(table, kind string, ts int64) (avg float64, cnt int) {
		t.Helper()
		err := db.SQL().QueryRowContext(ctx, `SELECT r.avg, r.cnt FROM `+table+` r
			JOIN series s ON s.id = r.series_id WHERE s.kind = ? AND r.ts = ?`, kind, ts).Scan(&avg, &cnt)
		if err != nil {
			t.Fatalf("%s %s at %d: %v", table, kind, ts, err)
		}
		return avg, cnt
	}
	if avg, cnt := read("rollup_5m", PollWindowAnsweredKind, hour); cnt != 1 || avg != 0.8 {
		t.Fatalf("restarted window = %v over %d, want 0.8 over 1", avg, cnt)
	}
	if avg, cnt := read("rollup_5m", PollWindowAnsweredKind, hour+300); cnt != 1 || avg != 0 {
		t.Fatalf("unanswered window = %v over %d, want 0 over 1", avg, cnt)
	}
	var supplied int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m r JOIN series s ON s.id = r.series_id
		WHERE s.kind = ? AND r.ts = ?`, PollWindowAnsweredKind, hour+600).Scan(&supplied); err != nil || supplied != 0 {
		t.Fatalf("caller's window row stored %d times (err %v), want ignored", supplied, err)
	}
	if avg, cnt := read("rollup_1h", PollWindowAnsweredKind, hour); cnt != 2 || avg != 0.4 {
		t.Fatalf("hourly windows = %v over %d, want 0.4 over 2", avg, cnt)
	}
	if avg, cnt := read("rollup_1h", PollAnsweredKind, hour); cnt != 6 || math.Abs(avg-4.0/6) > 1e-12 {
		t.Fatalf("hourly polls = %v over %d, want 4/6 over 6", avg, cnt)
	}
	if avg, cnt := read("rollup_5m", "sys_mem_pct", hour); cnt != 3 || avg != 0.1 {
		t.Fatalf("merged constant reading = %v over %d, want 0.1 over 3", avg, cnt)
	}
}

// A window written into the newest folded hour (a late flush, a restart's
// final flush) reaches that hour at once, in the same write, not at the
// next fold: the hour equal to the fold mark is refolded like any before it.
func TestWriteRollupsRefoldsTheNewestFoldedHour(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Now().Truncate(time.Hour).Add(-2 * time.Hour).Unix()
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: PollAnsweredKind, TS: hour, Avg: 1, Min: 1, Max: 1, Cnt: 5, PollFirst: 1, PollLast: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FoldHourly(ctx, time.Unix(hour+3600, 0)); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: PollAnsweredKind, TS: hour + 300, Avg: 0, Min: 0, Max: 0, Cnt: 2, PollFirst: 6, PollLast: 7},
	}); err != nil {
		t.Fatal(err)
	}
	var avg float64
	var cnt int
	if err := db.SQL().QueryRowContext(ctx, `SELECT r.avg, r.cnt FROM rollup_1h r JOIN series s ON s.id = r.series_id
		WHERE s.kind = ? AND r.ts = ?`, PollWindowAnsweredKind, hour).Scan(&avg, &cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 2 || avg != 0.5 {
		t.Fatalf("hourly windows after a late write = %v over %d, want 0.5 over 2", avg, cnt)
	}
}

func TestWriteRollupsStillReturnsUnrelatedDataErrors(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER reject_bad_series
		BEFORE INSERT ON series WHEN NEW.kind='bad'
		BEGIN SELECT RAISE(ABORT, 'synthetic series data failure'); END`); err != nil {
		t.Fatal(err)
	}
	err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: 300, Avg: 1, Cnt: 1},
		{DeviceID: 1, Kind: "bad", TS: 300, Avg: 1, Cnt: 1},
	})
	if err == nil || !strings.Contains(err.Error(), "synthetic series data failure") {
		t.Fatalf("unrelated series error was hidden: %v", err)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM series`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("failed rollup transaction left %d series rows, want 0", n)
	}
}

// A flush retried after a crash must not double-count a window.
func TestWriteRollupsIsIdempotent(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute).Unix()
	in := rows(1, "sys_load1", "", base, [4]float64{1, 1, 1, 5})

	for range 3 {
		if err := db.WriteRollups(ctx, in); err != nil {
			t.Fatalf("WriteRollups: %v", err)
		}
	}
	got, err := db.QuerySeries(ctx, 1, "sys_load1", "",
		time.Unix(base, 0), time.Unix(base+3600, 0), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 1 || got.Points[0].Cnt != 5 {
		t.Fatalf("replaying a flush changed the data: %+v", got.Points)
	}
}

// The hourly average must be weighted by sample count. A device polled at the
// focused rate for part of an hour contributes twelve times as many readings as
// one at baseline, and a mean of means would let the sparse window dominate.
func TestFoldHourlyWeightsByCount(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Date(2026, 8, 13, 5, 0, 0, 0, time.UTC)
	base := hour.Unix()

	in := []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: base, Avg: 1, Min: 0.5, Max: 2, Cnt: 60},
		{DeviceID: 1, Kind: "sys_load1", TS: base + 300, Avg: 10, Min: 9, Max: 11, Cnt: 5},
	}
	if err := db.WriteRollups(ctx, in); err != nil {
		t.Fatalf("WriteRollups: %v", err)
	}
	if err := db.FoldHourly(ctx, hour.Add(time.Hour)); err != nil {
		t.Fatalf("FoldHourly: %v", err)
	}

	var avg, mn, mx float64
	var cnt int
	err := db.SQL().QueryRowContext(ctx,
		`SELECT avg, min, max, cnt FROM rollup_1h WHERE ts=?`, base).Scan(&avg, &mn, &mx, &cnt)
	if err != nil {
		t.Fatalf("read hourly rollup: %v", err)
	}
	// (1*60 + 10*5) / 65 = 1.6923..., not the unweighted 5.5.
	want := (1.0*60 + 10.0*5) / 65
	if math.Abs(avg-want) > 1e-9 {
		t.Errorf("hourly avg = %v, want %v (weighted, not a mean of means)", avg, want)
	}
	if mn != 0.5 || mx != 11 || cnt != 65 {
		t.Errorf("got min=%v max=%v cnt=%d, want 0.5/11/65", mn, mx, cnt)
	}
}

// Folding must not consume the hour that is still accumulating.
func TestFoldHourlyLeavesTheCurrentHourAlone(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Date(2026, 8, 13, 5, 0, 0, 0, time.UTC)

	in := []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: hour.Add(-time.Hour).Unix(), Avg: 1, Cnt: 12},
		{DeviceID: 1, Kind: "sys_load1", TS: hour.Unix(), Avg: 2, Cnt: 12},
	}
	if err := db.WriteRollups(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := db.FoldHourly(ctx, hour.Add(30*time.Minute)); err != nil {
		t.Fatalf("FoldHourly: %v", err)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_1h`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("hourly rows = %d, want 1 (the in-progress hour must not fold)", n)
	}
}

// Folding runs every five minutes forever, so it must be idempotent and must
// not re-aggregate the whole retained history each time.
func TestFoldHourlyRepeats(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Date(2026, 8, 13, 5, 0, 0, 0, time.UTC)

	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: hour.Unix(), Avg: 3, Min: 3, Max: 3, Cnt: 12},
	}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := db.FoldHourly(ctx, hour.Add(time.Hour)); err != nil {
			t.Fatalf("FoldHourly: %v", err)
		}
	}
	var avg float64
	var cnt, n int
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rollup_1h`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("hourly rows = %d after three folds, want 1", n)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT avg, cnt FROM rollup_1h WHERE ts=?`, hour.Unix()).Scan(&avg, &cnt); err != nil {
		t.Fatal(err)
	}
	if avg != 3 || cnt != 12 {
		t.Errorf("re-folding changed the value: avg=%v cnt=%d", avg, cnt)
	}

	// A later hour still folds, so the watermark advances rather than sticking.
	next := hour.Add(time.Hour)
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: next.Unix(), Avg: 4, Min: 4, Max: 4, Cnt: 12},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FoldHourly(ctx, next.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rollup_1h`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("hourly rows = %d, want 2 — the fold watermark did not advance", n)
	}
}

func TestPruneEnforcesRetention(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)

	old5m := now.Add(-20 * 24 * time.Hour)
	new5m := now.Add(-1 * time.Hour)
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: old5m.Unix(), Avg: 1, Cnt: 1},
		{DeviceID: 1, Kind: "sys_load1", TS: new5m.Unix(), Avg: 2, Cnt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// Fold first, or pruning loses the old window outright instead of
	// downsampling it.
	if err := db.FoldHourly(ctx, now); err != nil {
		t.Fatal(err)
	}
	res, err := db.Prune(ctx, now, DefaultRetention())
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.FiveMinute != 1 {
		t.Errorf("pruned %d 5m rows, want 1", res.FiveMinute)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("5m rows left = %d, want 1", n)
	}
	// The pruned window survives at hourly resolution — downsampled, not lost.
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rollup_1h WHERE ts=?`,
		old5m.Truncate(time.Hour).Unix()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("the pruned 5-minute window was not preserved hourly")
	}
}

func TestPruneCapsEventsByRowCount(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	for i := range 25 {
		if err := db.LogEvent(ctx, Event{
			TS: int64(1000 + i), Category: "system", Severity: "info", Event: "test",
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := db.Prune(ctx, time.Now(), Retention{MaxEvents: 10})
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.Events != 15 {
		t.Errorf("pruned %d events, want 15", res.Events)
	}
	got, err := db.RecentEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 {
		t.Fatalf("events left = %d, want 10", len(got))
	}
	// The newest are kept, not the oldest.
	if got[0].TS != 1024 {
		t.Errorf("newest event ts = %d, want 1024", got[0].TS)
	}
}

func TestPruneEventsCommitsIndependentlyAndRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	for i := range 3 {
		if err := db.LogEvent(ctx, Event{TS: int64(100 + i), Category: "system",
			Severity: "info", Event: fmt.Sprintf("event-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER reject_event_prune
BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PruneEvents(ctx, time.Now(), Retention{MaxEvents: 1}); err == nil ||
		!strings.Contains(err.Error(), "store: prune events:") ||
		!strings.Contains(err.Error(), "blocked") {
		t.Fatalf("failed event prune err=%v", err)
	}
	var count int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("failed event prune left %d rows, want 3", count)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TRIGGER reject_event_prune`); err != nil {
		t.Fatal(err)
	}
	pruned, err := db.PruneEvents(ctx, time.Now(), Retention{MaxEvents: 1})
	if err != nil {
		t.Fatal(err)
	}
	if pruned != 2 {
		t.Fatalf("pruned=%d, want 2", pruned)
	}
}

func TestPruneKeepsOpenWRTLogWindowIndependentOfEventCap(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	now := time.Unix(2_000_000, 999_000_000).UTC()
	cutoffMS := now.Add(-24 * time.Hour).UnixMilli()
	cutoff := cutoffMS / 1000
	events := []Event{
		{TS: cutoff - 1, IngestedAt: cutoffMS - 1, Event: "log-too-old", Source: "openwrt-logd"},
		{TS: cutoff, IngestedAt: cutoffMS, Event: "log-at-cutoff", Source: "openwrt-logd"},
		// Router wall time is untrusted. Retention follows when the controller
		// ingested the row, so a future timestamp cannot make it immortal.
		{TS: now.Add(365 * 24 * time.Hour).Unix(), IngestedAt: cutoffMS - 1,
			Event: "future-router-clock-too-old", Source: "openwrt-logd"},
		{TS: now.Unix(), Event: "controller-capped"},
		{TS: cutoff - 10, Category: "audit", Event: "audit-kept"},
		{TS: now.Unix(), Event: "controller-kept"},
		{TS: now.Unix(), IngestedAt: now.UnixMilli(), Event: "log-recent", Source: "openwrt-logd"},
	}
	for _, event := range events {
		event.Severity = "info"
		if err := db.LogEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	r := DefaultRetention()
	if r.OpenWRTLogs != 24*time.Hour {
		t.Fatalf("default OpenWrt log retention=%s, want 24h", r.OpenWRTLogs)
	}
	if r.TopologyHistory != 31*24*time.Hour {
		t.Fatalf("default topology retention=%s, want 31d", r.TopologyHistory)
	}
	r.FiveMinute, r.Hourly, r.MaxEvents = 0, 0, 2
	res, err := db.Prune(ctx, now, r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Events != 3 {
		t.Fatalf("pruned %d events, want two expired logs and one capped controller event", res.Events)
	}
	got, err := db.RecentEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	kept := make(map[string]bool, len(got))
	for _, event := range got {
		kept[event.Event] = true
	}
	for _, name := range []string{"log-at-cutoff", "log-recent", "audit-kept", "controller-kept"} {
		if !kept[name] {
			t.Errorf("event %q was pruned", name)
		}
	}
	for _, name := range []string{"log-too-old", "future-router-clock-too-old", "controller-capped"} {
		if kept[name] {
			t.Errorf("event %q survived pruning", name)
		}
	}
}

func TestPruneBoundsClosedTopologyHistoryAndPreservesActiveEdges(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-31 * 24 * time.Hour).UnixMilli()
	closed := func(lastByte byte, end int64) model.TopologyEdge {
		return model.TopologyEdge{
			ChildNode:  fmt.Sprintf("mac:02:00:00:00:00:%02x", lastByte),
			ParentNode: "synthetic:internet", Medium: "uplink", Confidence: "measured",
			ValidFrom: end - 60_000, ValidTo: &end, LastSeen: end - 1,
			Evidence: []model.TopologyEvidence{}, Ambiguities: []string{},
		}
	}
	old := closed(1, cutoff-1)
	atCutoff := closed(2, cutoff)
	recent := closed(3, cutoff+1)
	active := closed(4, cutoff-1)
	active.ValidTo = nil
	active.LastSeen = now.UnixMilli()
	for _, edge := range []*model.TopologyEdge{&old, &atCutoff, &recent, &active} {
		if err := db.SaveTopologyEdge(ctx, edge); err != nil {
			t.Fatal(err)
		}
	}

	result, err := db.Prune(ctx, now, Retention{TopologyHistory: 31 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.Topology != 2 {
		t.Fatalf("pruned topology=%d, want 2", result.Topology)
	}
	var remaining, activeRemaining int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM topology_edges`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM topology_edges WHERE id=? AND valid_to IS NULL`, active.ID).
		Scan(&activeRemaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 || activeRemaining != 1 {
		t.Fatalf("remaining=%d active=%d", remaining, activeRemaining)
	}
}

func TestPruneBoundsFreshOpenWRTLogsWithoutEvictingControllerHistory(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	now := time.Now().UTC()
	device1, device2 := int64(1), int64(2)
	for i := 1; i <= 3; i++ {
		for _, deviceID := range []*int64{&device1, &device2} {
			if err := db.LogEvent(ctx, Event{
				TS: now.Unix(), IngestedAt: now.UnixMilli(), DeviceID: deviceID,
				Category: "system", Severity: "info", Source: "openwrt-logd",
				Event: fmt.Sprintf("router-%d-%d", *deviceID, i),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.LogEvent(ctx, Event{TS: now.Unix(), Category: "audit", Severity: "info",
		Event: "controller-kept"}); err != nil {
		t.Fatal(err)
	}
	r := Retention{OpenWRTLogs: 24 * time.Hour, MaxOpenWRTEventsPerDevice: 2,
		MaxOpenWRTEvents: 3, MaxEvents: 10}
	result, err := db.Prune(ctx, now, r)
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 3 {
		t.Fatalf("pruned=%d, want 3 capped router logs", result.Events)
	}
	events, err := db.RecentEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	logs, controller := 0, false
	for _, event := range events {
		if event.Source == "openwrt-logd" {
			logs++
		}
		controller = controller || event.Event == "controller-kept"
	}
	if logs != 3 || !controller {
		t.Fatalf("remaining logs=%d controller=%v events=%+v", logs, controller, events)
	}
}

func TestPrunePerDeviceOpenWRTCapKeepsRefreshedSummary(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	for _, deviceID := range []int64{1, 2} {
		if err := db.SaveIngestCursor(ctx, IngestCursor{DeviceID: deviceID,
			Source: "openwrt-logd", BootID: fmt.Sprintf("boot-%d", deviceID),
			Cursor: "3", UpdatedAt: 3_000}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(deviceID int64, event, sourceID string, ingestedAt int64) {
		t.Helper()
		if err := db.LogEvent(ctx, Event{TS: ingestedAt / 1000, DeviceID: &deviceID,
			Category: "system", Severity: "warning", Event: event,
			Source: "openwrt-logd", SourceBoot: fmt.Sprintf("boot-%d", deviceID),
			SourceID: sourceID, IngestedAt: ingestedAt}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, EventOpenWRTIPv6RANoDefaultRoute, EventOpenWRTIPv6RANoDefaultRouteSourceID, 1_000)
	add(1, "per-device-victim", "2", 2_000)
	add(1, "per-device-newest", "3", 3_000)
	add(2, "per-device-untouched", "1", 1_000)
	if _, err := db.SQL().ExecContext(ctx, `UPDATE events SET ts=4, ingested_at=4000 WHERE event=?`,
		EventOpenWRTIPv6RANoDefaultRoute); err != nil {
		t.Fatal(err)
	}

	now := time.UnixMilli(10_000)
	pruned, err := db.PruneEvents(ctx, now, Retention{MaxOpenWRTEventsPerDevice: 2})
	if err != nil || pruned != 1 {
		t.Fatalf("pruned=%d err=%v, want one stale device row", pruned, err)
	}
	events, err := db.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, event := range events {
		kept[event.Event] = true
	}
	if !kept[EventOpenWRTIPv6RANoDefaultRoute] || !kept["per-device-newest"] ||
		!kept["per-device-untouched"] || kept["per-device-victim"] {
		t.Fatalf("per-device cap kept=%v", kept)
	}
	for deviceID, wantGap := range map[int64]int64{1: now.UnixMilli(), 2: 0} {
		cursor, err := db.LoadIngestCursor(ctx, deviceID, "openwrt-logd")
		if err != nil || cursor.ContinuityGapAt != wantGap {
			t.Fatalf("device %d gap=%d err=%v, want %d", deviceID,
				cursor.ContinuityGapAt, err, wantGap)
		}
	}
}

func TestPruneGlobalOpenWRTCapMarksTheDeletedVictimDevice(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2, 3)
	for _, deviceID := range []int64{1, 2, 3} {
		if err := db.SaveIngestCursor(ctx, IngestCursor{DeviceID: deviceID,
			Source: "openwrt-logd", BootID: fmt.Sprintf("boot-%d", deviceID),
			Cursor: "1", UpdatedAt: 3_000}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(deviceID int64, event, sourceID string, ingestedAt int64) {
		t.Helper()
		if err := db.LogEvent(ctx, Event{TS: ingestedAt / 1000, DeviceID: &deviceID,
			Category: "system", Severity: "warning", Event: event,
			Source: "openwrt-logd", SourceBoot: fmt.Sprintf("boot-%d", deviceID),
			SourceID: sourceID, IngestedAt: ingestedAt}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, EventOpenWRTIPv6RANoDefaultRoute, EventOpenWRTIPv6RANoDefaultRouteSourceID, 1_000)
	add(2, "global-victim", "1", 2_000)
	add(3, "global-newest", "1", 3_000)
	if _, err := db.SQL().ExecContext(ctx, `UPDATE events SET ts=4, ingested_at=4000 WHERE event=?`,
		EventOpenWRTIPv6RANoDefaultRoute); err != nil {
		t.Fatal(err)
	}

	now := time.UnixMilli(10_000)
	pruned, err := db.PruneEvents(ctx, now, Retention{MaxOpenWRTEvents: 2})
	if err != nil || pruned != 1 {
		t.Fatalf("pruned=%d err=%v, want one global victim", pruned, err)
	}
	events, err := db.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, event := range events {
		kept[event.Event] = true
	}
	if !kept[EventOpenWRTIPv6RANoDefaultRoute] || !kept["global-newest"] ||
		kept["global-victim"] {
		t.Fatalf("global cap kept=%v", kept)
	}
	for deviceID, wantGap := range map[int64]int64{1: 0, 2: now.UnixMilli(), 3: 0} {
		cursor, err := db.LoadIngestCursor(ctx, deviceID, "openwrt-logd")
		if err != nil || cursor.ContinuityGapAt != wantGap {
			t.Fatalf("device %d gap=%d err=%v, want %d", deviceID,
				cursor.ContinuityGapAt, err, wantGap)
		}
	}
}

// A series whose every sample has been pruned is dead weight, and its key is a
// client MAC — the one identifier guaranteed to churn.
func TestPruneRemovesEmptySeries(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	old := now.Add(-500 * 24 * time.Hour)

	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sta_rssi", Key: "aa:bb", TS: old.Unix(), Avg: -50, Cnt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.FoldHourly(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM series`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("series rows = %d after everything was pruned, want 0", n)
	}
}

// A caller asking for 5-minute points across a year wants a year of data, not
// 105,000 points it will discard — and beyond 14 days the 5-minute table cannot
// answer completely anyway.
func TestQuerySeriesChoosesResolutionFromTheRange(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	now := time.Now()

	for _, tc := range []struct {
		name   string
		from   time.Time
		to     time.Time
		hourly bool
		want   string
	}{
		{"last hour", now.Add(-time.Hour), now, false, "5m"},
		{"last day", now.Add(-24 * time.Hour), now, false, "5m"},
		{"last week asked hourly", now.Add(-7 * 24 * time.Hour), now, true, "1h"},
		{"last month", now.Add(-30 * 24 * time.Hour), now, false, "1h"},
		{"a long window inside retention", now.Add(-10 * 24 * time.Hour), now, false, "1h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := db.QuerySeries(ctx, 1, "sys_load1", "", tc.from, tc.to, tc.hourly)
			if err != nil {
				t.Fatalf("QuerySeries: %v", err)
			}
			if got.Res != tc.want {
				t.Errorf("resolution = %q, want %q", got.Res, tc.want)
			}
			if got.Points == nil {
				t.Error("Points is nil; an empty series must marshal as [] not null")
			}
		})
	}
}

func TestSeriesKeys(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	base := time.Now().Unix()
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "iface_rx_bps", Key: "wan", TS: base, Cnt: 1},
		{DeviceID: 1, Kind: "iface_rx_bps", Key: "lan1", TS: base, Cnt: 1},
		{DeviceID: 1, Kind: "sys_load1", Key: "", TS: base, Cnt: 1},
		{DeviceID: 2, Kind: "iface_rx_bps", Key: "eth0", TS: base, Cnt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.SeriesKeys(ctx, 1, "iface_rx_bps")
	if err != nil {
		t.Fatalf("SeriesKeys: %v", err)
	}
	if len(got) != 2 || got[0] != "lan1" || got[1] != "wan" {
		t.Fatalf("got %v, want [lan1 wan] — this device's interfaces, sorted", got)
	}
}

// Un-adopting a device must not leave its telemetry behind. The device cascade
// removes the series; the rollup tables carry no foreign key of their own, so
// maintenance has to collect what is left.
func TestPruneCollectsRollupsOfDeletedDevices(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1, 2)
	base := time.Now().Truncate(time.Hour).Unix()

	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: 1, Kind: "sys_load1", TS: base, Avg: 1, Cnt: 1},
		{DeviceID: 2, Kind: "sys_load1", TS: base, Avg: 2, Cnt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM devices WHERE id=1`); err != nil {
		t.Fatalf("delete device: %v", err)
	}
	// The cascade took the series row with it...
	var n int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM series`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("series rows = %d after deleting one device, want 1", n)
	}
	// ...but the rollup row is orphaned until the sweep runs. The sweep is NOT
	// on the maintenance tick: it is a full scan of both rollup tables, and the
	// process has one database connection, so doing it every five minutes to
	// find nothing would stall every read and write for no benefit.
	if _, err := db.Prune(ctx, time.Now(), DefaultRetention()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	var still int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m`).Scan(&still); err != nil {
		t.Fatal(err)
	}
	if still != 2 {
		t.Fatalf("the maintenance tick swept orphans: %d rows left, want 2", still)
	}
	if err := db.SweepOrphans(ctx); err != nil {
		t.Fatalf("SweepOrphans: %v", err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rollup_5m rows = %d, want 1 — the deleted device's telemetry survived", n)
	}
	// The surviving device kept its data.
	got, err := db.QuerySeries(ctx, 2, "sys_load1", "",
		time.Unix(base-60, 0), time.Unix(base+3600, 0), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 1 {
		t.Errorf("the remaining device lost its telemetry: %+v", got.Points)
	}
}

// The fold's floor only advances when new 5-minute data arrives, so a
// fleet-wide gap pins it. Once retention starts eating that hour's 5-minute
// rows, an unguarded re-fold would overwrite the correct hourly aggregate with
// a partial one — and by then the hourly row is the only copy left.
func TestFoldHourlyNeverShrinksAnHour(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)

	hour := time.Date(2026, 8, 13, 3, 0, 0, 0, time.UTC)
	full := make([]RollupRow, 0, 12)
	for i := range 12 {
		full = append(full, RollupRow{
			DeviceID: 1, Kind: "sys_load1", TS: hour.Unix() + int64(i)*300,
			Avg: float64(i), Min: float64(i), Max: float64(i), Cnt: 1,
		})
	}
	if err := db.WriteRollups(ctx, full); err != nil {
		t.Fatal(err)
	}
	if err := db.FoldHourly(ctx, hour.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var avg float64
	var cnt int
	read := func() {
		t.Helper()
		if err := db.SQL().QueryRowContext(ctx,
			`SELECT avg, cnt FROM rollup_1h WHERE ts=?`, hour.Unix()).Scan(&avg, &cnt); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if cnt != 12 || avg != 5.5 {
		t.Fatalf("initial fold: avg=%v cnt=%d, want 5.5/12", avg, cnt)
	}

	// Simulate retention having eaten the first seven windows, then re-fold —
	// which is exactly what a pinned watermark does on every subsequent tick.
	if _, err := db.SQL().ExecContext(ctx,
		`DELETE FROM rollup_5m WHERE ts < ?`, hour.Unix()+7*300); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := db.FoldHourly(ctx, hour.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if cnt != 12 || avg != 5.5 {
		t.Fatalf("re-folding from a partial hour rewrote it: avg=%v cnt=%d, "+
			"want the original 5.5/12", avg, cnt)
	}
}

// A late row (a retried flush, a clock stepped back) lands after its hour was
// folded: the hour is folded again as it lands, with no fold to wait for. One
// that lands after its hour's 5-minute rows were pruned is dropped with the
// rest of that hour's rows: folding it alone would overwrite the hourly row,
// the hour's only copy, with a part of the hour.
func TestWriteRollupsFoldsALateRowsHourAndDropsAPrunedOnes(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)
	hour := time.Date(2026, 8, 13, 9, 0, 0, 0, time.UTC).Unix()
	hourly := func(ts int64) (avg float64, cnt int) {
		t.Helper()
		if err := db.SQL().QueryRowContext(ctx, `SELECT r.avg, r.cnt FROM rollup_1h r JOIN series s ON s.id = r.series_id
			WHERE s.kind = 'sys_load1' AND r.ts = ?`, ts).Scan(&avg, &cnt); err != nil {
			t.Fatal(err)
		}
		return avg, cnt
	}
	write := func(ts int64, v float64) {
		t.Helper()
		if err := db.WriteRollups(ctx, []RollupRow{
			{DeviceID: 1, Kind: "sys_load1", TS: ts, Avg: v, Min: v, Max: v, Cnt: 1},
			{DeviceID: 1, Kind: "sys_mem_pct", TS: ts, Avg: v, Min: v, Max: v, Cnt: 1},
		}); err != nil {
			t.Fatal(err)
		}
	}
	write(hour, 10)
	write(hour+3600, 20)
	if err := db.FoldHourly(ctx, time.Unix(hour+7200, 0)); err != nil {
		t.Fatal(err)
	}

	// Folded hour: the late row is in the hourly row straight away.
	write(hour+300, 70)
	if avg, cnt := hourly(hour); cnt != 2 || avg != 40 {
		t.Fatalf("late row in a folded hour: hourly avg=%v cnt=%d, want 40/2", avg, cnt)
	}

	// Pruned hour: the late rows are dropped, every series of the hour, and the
	// hourly row stays as folded.
	if _, err := db.SQL().ExecContext(ctx, `DELETE FROM rollup_5m WHERE ts < ?`, hour+3600); err != nil {
		t.Fatal(err)
	}
	write(hour+600, 100)
	var left int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m WHERE ts < ?`, hour+3600).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d late rows written into a pruned hour", left)
	}
	if err := db.FoldHourly(ctx, time.Unix(hour+7200, 0)); err != nil {
		t.Fatal(err)
	}
	if avg, cnt := hourly(hour); cnt != 2 || avg != 40 {
		t.Fatalf("pruned hour rewritten: hourly avg=%v cnt=%d, want 40/2", avg, cnt)
	}
	if _, cnt := hourly(hour + 3600); cnt != 1 {
		t.Fatalf("next hour's count %d, want 1", cnt)
	}
}

// An unaligned 5-minute cutoff cuts through an hour, leaving a tail that any
// later re-fold would mistake for the whole hour.
func TestPruneAlignsTheFiveMinuteCutoffToAnHour(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	seedDevices(t, db, 1)

	now := time.Date(2026, 8, 13, 12, 35, 0, 0, time.UTC)
	// Exactly on the retention edge: without alignment this hour would be cut
	// in half.
	edge := now.Add(-14 * 24 * time.Hour)
	hourStart := edge.Truncate(time.Hour)
	rows := []RollupRow{}
	for i := range 12 {
		rows = append(rows, RollupRow{
			DeviceID: 1, Kind: "sys_load1", TS: hourStart.Unix() + int64(i)*300, Avg: 1, Cnt: 1,
		})
	}
	if err := db.WriteRollups(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Prune(ctx, now, DefaultRetention()); err != nil {
		t.Fatalf("Prune: %v", err)
	}

	var kept, inHour int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM rollup_5m WHERE ts >= ? AND ts < ?`,
		hourStart.Unix(), hourStart.Add(time.Hour).Unix()).Scan(&inHour); err != nil {
		t.Fatal(err)
	}
	// The hour is either wholly present or wholly gone — never partial.
	if inHour != 0 && inHour != 12 {
		t.Fatalf("the boundary hour was cut in half: %d of 12 windows survive", inHour)
	}
	_ = kept
}
