package telemetry

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	_ "modernc.org/sqlite"
)

func openMaintainerDB(t *testing.T) (*store.DB, int64) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "oonfee.db")
	keyring := path + ".keyring"
	keeper, err := secrets.Create(keyring, []byte("maintainer test passphrase"),
		secrets.Params{Time: 1, MemoryKiB: 64, Threads: 1})
	if errors.Is(err, os.ErrExist) {
		t.Fatal("unexpected existing test keyring")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { keeper.Close() })
	db, err := store.Open(ctx, "sqlite", path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	device := &store.Device{MAC: "02:00:00:00:00:01", Host: "192.0.2.1", Name: "test"}
	if err := db.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	return db, device.ID
}

func TestFinalFlushPersistsCompletedBucketsWithoutWritingCurrentPartial(t *testing.T) {
	ctx := context.Background()
	db, deviceID := openMaintainerDB(t)
	base := time.Now().UTC().Truncate(5 * time.Minute)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Process A has one completed bucket and one sample in the current bucket.
	first := New(Options{Window: 5 * time.Minute})
	key := SeriesKey{DeviceID: deviceID, Kind: KindLoad1}
	first.Gauge(key, base.Add(-2*time.Minute).Unix(), 10)
	first.Gauge(key, base.Add(2*time.Minute).Unix(), 20)
	m := NewMaintainer(db, first, quiet)
	m.Now = func() time.Time { return base.Add(150 * time.Second) }
	m.tick(ctx, true)

	got, err := db.QuerySeries(ctx, deviceID, string(KindLoad1), "",
		base.Add(-5*time.Minute), base.Add(5*time.Minute), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 1 || got.Points[0].TS != base.Add(-5*time.Minute).Unix() ||
		got.Points[0].Avg != 10 {
		t.Fatalf("shutdown rows=%+v, want only the completed bucket", got.Points)
	}

	// Process B starts in the same in-progress bucket. Its shutdown must not
	// replace a partial row from A: no process writes that canonical row until
	// the bucket is complete. The unavoidable tradeoff is at most the current
	// process's one incomplete window, never a persisted bucket's integrity.
	second := New(Options{Window: 5 * time.Minute})
	second.Gauge(key, base.Add(3*time.Minute).Unix(), 30)
	m = NewMaintainer(db, second, quiet)
	m.Now = func() time.Time { return base.Add(4 * time.Minute) }
	m.tick(ctx, true)
	got, err = db.QuerySeries(ctx, deviceID, string(KindLoad1), "",
		base.Add(-5*time.Minute), base.Add(5*time.Minute), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 1 || got.Points[0].Avg != 10 {
		t.Fatalf("second shutdown changed persisted buckets: %+v", got.Points)
	}

	m.Now = func() time.Time { return base.Add(5 * time.Minute) }
	m.Tick(ctx)
	got, err = db.QuerySeries(ctx, deviceID, string(KindLoad1), "",
		base.Add(-5*time.Minute), base.Add(10*time.Minute), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 2 || got.Points[0].Avg != 10 || got.Points[1].Avg != 30 {
		t.Fatalf("completed buckets=%+v, want process A then process B", got.Points)
	}
}

// A restart inside a window. Graceful: four answered polls, the restart, then
// one unanswered poll in the same window is 4 of 5 answered, not 0 of 1, and
// the window, written by two flushes, is still one window with one share, so
// the hourly fold neither counts it twice nor weights it by flushes; the rest
// of the open window is still not written early. Abrupt (the process killed
// before its final flush): the four answers are lost, and the window is a
// gap, never 0 of 1 scored on the poll after the restart alone.
func TestARestartInsideAWindowKeepsThePollOutcomesBeforeIt(t *testing.T) {
	const bucket = int64(1_787_000_100) // a five-minute boundary
	for name, graceful := range map[string]bool{"graceful": true, "abrupt": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, deviceID := openMaintainerDB(t)
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

			before := New(Options{Window: 5 * time.Minute})
			if err := before.SetPollGeneration(1); err != nil {
				t.Fatal(err)
			}
			// Running since the window before, so this window is not its first.
			before.Observe(ctx, snapshot(deviceID, bucket-200, 900))
			for i := int64(0); i < 4; i++ {
				before.Observe(ctx, snapshot(deviceID, bucket+10+30*i, 1_000+30*i))
			}
			if graceful {
				m := NewMaintainer(db, before, quiet)
				m.Now = func() time.Time { return time.Unix(bucket+130, 0) }
				m.tick(ctx, true)
			}

			after := New(Options{Window: 5 * time.Minute})
			if err := after.SetPollGeneration(2); err != nil {
				t.Fatal(err)
			}
			unanswered := snapshot(deviceID, bucket+200, 0)
			unanswered.Err = errors.New("dial tcp: connection refused")
			after.Observe(ctx, unanswered)
			after.Observe(ctx, snapshot(deviceID, bucket+320, 0))
			m := NewMaintainer(db, after, quiet)
			m.Now = func() time.Time { return time.Unix(bucket+610, 0) }
			m.Tick(ctx)

			window := func(start int64) map[Kind]store.ObservabilityRollup {
				rows, _, _, err := db.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
					DeviceIDs: []int64{deviceID},
					Kinds:     []string{string(KindPollAnswered), string(KindPollWindowAnswered), string(KindMemPct)},
					From:      start * 1000, To: (start + 300) * 1000,
				})
				if err != nil {
					t.Fatal(err)
				}
				got := map[Kind]store.ObservabilityRollup{}
				for _, row := range rows {
					got[Kind(row.Kind)] = row
				}
				return got
			}
			got := window(bucket)
			if !graceful {
				if r, ok := got[KindPollAnswered]; ok {
					t.Fatalf("window cut by a crash was scored: %+v, want a gap", r)
				}
				if r, ok := got[KindPollWindowAnswered]; ok {
					t.Fatalf("window cut by a crash was counted: %+v, want a gap", r)
				}
				if r := window(bucket + 300)[KindPollAnswered]; r.Cnt != 1 || r.Avg != 1 {
					t.Fatalf("the window after the restart = %+v, want its one answered poll", r)
				}
				return
			}
			if r := got[KindPollAnswered]; r.Cnt != 5 || r.Avg != 0.8 || r.Min != 0 || r.Max != 1 {
				t.Fatalf("poll outcomes across the restart = %+v, want 4 of 5 answered", r)
			}
			if r := got[KindPollWindowAnswered]; r.Cnt != 1 || r.Avg != 0.8 || r.Min != 0.8 || r.Max != 0.8 {
				t.Fatalf("window row across the restart = %+v, want one window, 4 of 5 answered", r)
			}
			if r, ok := got[KindMemPct]; ok {
				t.Fatalf("memory of the open window was written at exit: %+v", r)
			}
		})
	}
}

// bucketRecords reads the device's stored poll record and memory row for the
// bucket starting at bucket (Unix seconds), by kind.
func bucketRecords(t *testing.T, db *store.DB, deviceID, bucket int64) map[Kind]store.ObservabilityRollup {
	t.Helper()
	rows, _, _, err := db.QueryObservabilityRollups(context.Background(), store.ObservabilityRollupQuery{
		DeviceIDs: []int64{deviceID}, Kinds: []string{string(KindPollRadioSplit), string(KindMemPct)},
		From: bucket * 1000, To: (bucket + 300) * 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[Kind]store.ObservabilityRollup{}
	for _, row := range rows {
		out[Kind(row.Kind)] = row
	}
	return out
}

// failRollupWrites makes every rollup write that reaches a poll record abort,
// so the rows written before it in the same transaction (the memory row sorts
// ahead of the record) are rolled back with it, until the returned function
// is called. Rows of other series alone still write.
func failRollupWrites(t *testing.T, db *store.DB) (stop func()) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS test_fail (armed INTEGER NOT NULL)`,
		`DELETE FROM test_fail`,
		`INSERT INTO test_fail VALUES (1)`,
		`CREATE TRIGGER IF NOT EXISTS test_fail_rollups BEFORE INSERT ON rollup_5m
		 WHEN (SELECT armed FROM test_fail) = 1
		  AND NEW.series_id IN (SELECT id FROM series WHERE kind = '` + string(KindPollRadioSplit) + `')
		 BEGIN SELECT RAISE(ABORT, 'injected rollup write failure'); END`,
	} {
		if _, err := db.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	return func() {
		if _, err := db.SQL().ExecContext(ctx, `UPDATE test_fail SET armed = 0`); err != nil {
			t.Fatal(err)
		}
	}
}

// A flush whose write failed is written again, ahead of anything newer, so a
// stepped-back poll whose split failed still lands in its bucket's record
// (min 0: no score) instead of being skipped by the poll after it. One that
// fails every attempt is dropped whole, and only it: the record and the
// inputs then both count the polls that did land, as if the dropped one never
// ran. A removed device's waiting rows are dropped with it. The hourly fold
// goes on meanwhile, and folds a retried row's hour again once it lands.
func TestAFailedFlushIsWrittenAgainInOrder(t *testing.T) {
	const bucket = int64(1_787_000_100) // a five-minute boundary
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	tick := func(m *Maintainer, at int64) {
		m.Now = func() time.Time { return time.Unix(at, 0) }
		m.Tick(ctx)
	}
	// A poll whose per-radio split is complete (no BSS, read fresh), and one
	// whose split failed.
	healthy := func(deviceID, ts, uptime int64) collector.Snapshot {
		snap := snapshot(deviceID, ts, uptime)
		snap.APsFresh = true
		return snap
	}
	setup := func(t *testing.T) (*store.DB, int64, *Store, *Maintainer) {
		db, deviceID := openMaintainerDB(t)
		samples := New(Options{Window: 5 * time.Minute, IdleWindows: 2})
		if err := samples.SetPollGeneration(1); err != nil {
			t.Fatal(err)
		}
		m := NewMaintainer(db, samples, quiet)
		samples.Observe(ctx, healthy(deviceID, bucket+10, 1_000))
		tick(m, bucket+310)
		if r := bucketRecords(t, db, deviceID, bucket)[KindPollRadioSplit]; r.Cnt != 1 || r.Min != 1 || r.PollFirst == 0 {
			t.Fatalf("first flush stored %+v, want one complete poll with its span", r)
		}
		return db, deviceID, samples, m
	}
	// The record and the memory row count the same polls, inside its span.
	agree := func(t *testing.T, got map[Kind]store.ObservabilityRollup, cnt int, min float64) {
		t.Helper()
		split, mem := got[KindPollRadioSplit], got[KindMemPct]
		if split.Cnt != cnt || split.Min != min || split.PollFirst == 0 || split.PollLast < split.PollFirst {
			t.Fatalf("record %+v, want %d polls with min %v and a span", split, cnt, min)
		}
		if mem.Cnt != cnt || mem.PollFirst < split.PollFirst || mem.PollLast > split.PollLast {
			t.Fatalf("memory row %+v does not count the record's polls %+v", mem, split)
		}
	}

	t.Run("written again first", func(t *testing.T) {
		db, deviceID, samples, m := setup(t)
		// The clock steps back into the bucket; the write of that poll (its
		// split failed) is rolled back.
		stop := failRollupWrites(t, db)
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		tick(m, bucket+320)
		agree(t, bucketRecords(t, db, deviceID, bucket), 1, 1)
		stop()
		samples.Observe(ctx, healthy(deviceID, bucket+30, 1_020))
		tick(m, bucket+330)
		agree(t, bucketRecords(t, db, deviceID, bucket), 3, 0)
	})

	t.Run("dropped whole after every attempt failed", func(t *testing.T) {
		db, deviceID, samples, m := setup(t)
		stop := failRollupWrites(t, db)
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		// One tick per window. Halfway, a younger poll is queued behind the
		// failing one; it has failed only six times when the oldest is dropped.
		younger := bucket + 1800
		for i := range int64(MaxWriteAttempts) {
			if i == 5 {
				samples.Observe(ctx, healthy(deviceID, younger+15, 2_000))
			}
			tick(m, bucket+320+300*i)
		}
		stop()
		samples.Observe(ctx, healthy(deviceID, bucket+30, 1_020))
		tick(m, bucket+320+300*MaxWriteAttempts)
		agree(t, bucketRecords(t, db, deviceID, bucket), 2, 1)
		agree(t, bucketRecords(t, db, deviceID, younger), 1, 1)
	})

	// While a flush waits, another series moves the hourly fold past its hour;
	// once it lands, that hour is folded again with it.
	t.Run("its hour folded again when it lands", func(t *testing.T) {
		db, deviceID, samples, m := setup(t)
		hour := bucket - bucket%3600
		hourly := func(kind Kind, ts int64) int {
			t.Helper()
			var cnt int
			err := db.SQL().QueryRowContext(ctx, `SELECT r.cnt FROM rollup_1h r JOIN series s ON s.id = r.series_id
				WHERE s.device_id = ? AND s.kind = ? AND r.ts = ?`, deviceID, string(kind), ts).Scan(&cnt)
			if err != nil {
				t.Fatalf("hourly %s at %d: %v", kind, ts, err)
			}
			return cnt
		}
		stop := failRollupWrites(t, db)
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		if err := db.WriteRollups(ctx, []store.RollupRow{{DeviceID: deviceID, Kind: string(KindLoad1),
			TS: hour + 3600, Avg: 1, Min: 1, Max: 1, Cnt: 1}}); err != nil {
			t.Fatal(err)
		}
		tick(m, hour+7200+10)
		if got := hourly(KindLoad1, hour+3600); got != 1 {
			t.Fatalf("the fold waited for the failed flush: next hour's count %d", got)
		}
		stop()
		samples.Observe(ctx, healthy(deviceID, bucket+30, 1_020))
		tick(m, hour+7200+20)
		agree(t, bucketRecords(t, db, deviceID, bucket), 3, 0)
		if got := hourly(KindMemPct, hour); got != 3 {
			t.Fatalf("hour of the retried flush folded with %d polls, want 3", got)
		}
	})

	// The process stops with the flush still unwritten (the final flush fails
	// too). The next process's poll merges into the stored record, which then
	// counts the polls that landed and nothing else, as its inputs do.
	t.Run("lost with the process", func(t *testing.T) {
		db, deviceID, samples, m := setup(t)
		stop := failRollupWrites(t, db)
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		tick(m, bucket+320)
		m.Now = func() time.Time { return time.Unix(bucket+325, 0) }
		m.tick(ctx, true)
		stop()
		next := New(Options{Window: 5 * time.Minute, IdleWindows: 2})
		if err := next.SetPollGeneration(2); err != nil {
			t.Fatal(err)
		}
		restarted := NewMaintainer(db, next, quiet)
		next.Observe(ctx, healthy(deviceID, bucket+30, 1_020))
		tick(restarted, bucket+330)
		agree(t, bucketRecords(t, db, deviceID, bucket), 2, 1)
	})

	t.Run("a removed device's rows are dropped", func(t *testing.T) {
		db, deviceID, samples, m := setup(t)
		stop := failRollupWrites(t, db)
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		tick(m, bucket+320)
		stop()
		m.ForgetDevice(deviceID)
		tick(m, bucket+330)
		agree(t, bucketRecords(t, db, deviceID, bucket), 1, 1)
	})
}

// A failed hourly fold holds back only the 5-minute pruning that must follow
// it: event, hourly and other retention, the client sweep and AfterTick run.
// A failed prune holds back nothing after it either.
func TestRetentionRunsWhenHourlyFoldOrPruneFails(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	count := func(db *store.DB, table string) int {
		t.Helper()
		var n int
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	run := func(t *testing.T, breakIt string) (*store.DB, bool) {
		t.Helper()
		db, _ := openMaintainerDB(t)
		if err := db.LogEvent(ctx, store.Event{TS: now.Add(-2 * time.Hour).Unix(),
			IngestedAt: now.Add(-2 * time.Hour).UnixMilli(), Category: "system",
			Severity: "warning", Event: "expired", Source: "openwrt-logd"}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SQL().ExecContext(ctx, `INSERT INTO rollup_1h (series_id, ts, avg, min, max, cnt) VALUES (1, ?, 1, 1, 1, 1)`,
			now.Add(-48*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		// A 5-minute row past its retention, not folded yet.
		if _, err := db.SQL().ExecContext(ctx, `INSERT INTO rollup_5m (series_id, ts, avg, min, max, cnt) VALUES (2, ?, 1, 1, 1, 1)`,
			now.Add(-3*time.Hour).Unix()); err != nil {
			t.Fatal(err)
		}
		if _, err := db.SQL().ExecContext(ctx, breakIt); err != nil {
			t.Fatal(err)
		}
		m := NewMaintainer(db, New(Options{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
		m.Retention = store.Retention{OpenWRTLogs: time.Hour, FiveMinute: time.Hour, Hourly: 24 * time.Hour}
		m.Now = func() time.Time { return now }
		after := false
		m.AfterTick = func() { after = true }
		m.Tick(ctx)
		return db, after
	}
	t.Run("fold fails", func(t *testing.T) {
		db, after := run(t, `CREATE TRIGGER reject_fold BEFORE INSERT ON rollup_1h BEGIN SELECT RAISE(ABORT,'blocked'); END`)
		if n := count(db, "events"); n != 0 {
			t.Errorf("fold failure left %d expired events", n)
		}
		if n := count(db, "rollup_1h"); n != 0 {
			t.Errorf("fold failure left %d expired hourly rows", n)
		}
		if n := count(db, "rollup_5m"); n != 1 {
			t.Errorf("fold failure pruned the unfolded 5-minute row (%d left)", n)
		}
		if !after {
			t.Error("fold failure stopped AfterTick")
		}
	})
	t.Run("prune fails", func(t *testing.T) {
		_, after := run(t, `CREATE TRIGGER reject_hourly_prune BEFORE DELETE ON rollup_1h BEGIN SELECT RAISE(ABORT,'blocked'); END`)
		if !after {
			t.Error("prune failure stopped AfterTick")
		}
	})
}

func TestEventPruneFailureDoesNotBlockOtherMaintenance(t *testing.T) {
	ctx := context.Background()
	db, _ := openMaintainerDB(t)
	for range 2 {
		if err := db.LogEvent(ctx, store.Event{Category: "system", Severity: "info",
			Event: "bounded"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER reject_event_prune
BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT,'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	m := NewMaintainer(db, New(Options{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Retention = store.Retention{MaxEvents: 1}
	runAfterTick := false
	m.AfterTick = func() { runAfterTick = true }
	m.Tick(ctx)
	if !runAfterTick {
		t.Fatal("event prune failure stopped independent maintenance")
	}
	var count int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("failed event prune changed rows=%d, want 2", count)
	}
}
