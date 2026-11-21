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
		base.Add(-5*time.Minute), base.Add(5*time.Minute))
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
		base.Add(-5*time.Minute), base.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 1 || got.Points[0].Avg != 10 {
		t.Fatalf("second shutdown changed persisted buckets: %+v", got.Points)
	}

	m.Now = func() time.Time { return base.Add(5 * time.Minute) }
	m.Tick(ctx)
	got, err = db.QuerySeries(ctx, deviceID, string(KindLoad1), "",
		base.Add(-5*time.Minute), base.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Points) != 2 || got.Points[0].Avg != 10 || got.Points[1].Avg != 30 {
		t.Fatalf("completed buckets=%+v, want process A then process B", got.Points)
	}
}

// splitRecordOf reads the device's stored poll record for the bucket starting
// at bucket (Unix seconds); the test fails when there is none.
func splitRecordOf(t *testing.T, db *store.DB, deviceID, bucket int64) store.ObservabilityRollup {
	t.Helper()
	rows, _, _, err := db.QueryObservabilityRollups(context.Background(), store.ObservabilityRollupQuery{
		DeviceIDs: []int64{deviceID}, Kinds: []string{string(KindPollRadioSplit)},
		From: bucket * 1000, To: (bucket + 300) * 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.TS == bucket*1000 {
			return row
		}
	}
	t.Fatalf("no poll record stored for bucket %d: %+v", bucket, rows)
	return store.ObservabilityRollup{}
}

// A poll whose rows never reached the database, by a failed write or by a
// full ring, may be the one whose split failed. A later flush whose polls all
// came after it must not then merge into the stored record as though no poll
// were missing between: the record is stored again without a span, which
// vouches for no poll (the Wi-Fi quality guard reads no record without one),
// and stays so through every later flush of the bucket.
func TestABucketThatLostAPollsRowsKeepsNoPollRecord(t *testing.T) {
	const bucket = int64(1_787_000_100) // a five-minute boundary
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	tick := func(t *testing.T, m *Maintainer, ctx context.Context, at int64) {
		t.Helper()
		m.Now = func() time.Time { return time.Unix(at, 0) }
		m.Tick(ctx)
	}
	setup := func(t *testing.T, capacity int) (*store.DB, int64, *Store, *Maintainer) {
		db, deviceID := openMaintainerDB(t)
		samples := New(Options{Window: 5 * time.Minute, Capacity: capacity, IdleWindows: 2})
		if err := samples.SetPollGeneration(1); err != nil {
			t.Fatal(err)
		}
		return db, deviceID, samples, NewMaintainer(db, samples, quiet)
	}
	ctx := context.Background()

	t.Run("a failed write", func(t *testing.T) {
		db, deviceID, samples, m := setup(t, 16)
		samples.Observe(ctx, snapshot(deviceID, bucket+10, 1_000))
		tick(t, m, ctx, bucket+310)
		if r := splitRecordOf(t, db, deviceID, bucket); r.PollFirst == 0 || r.Cnt != 1 {
			t.Fatalf("first flush stored %+v, want one poll with its span", r)
		}
		// The clock steps back into the bucket; the write of that poll fails.
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		failed, cancel := context.WithCancel(ctx)
		cancel()
		tick(t, m, failed, bucket+320)
		samples.Observe(ctx, snapshot(deviceID, bucket+30, 1_020))
		tick(t, m, ctx, bucket+330)
		if r := splitRecordOf(t, db, deviceID, bucket); r.PollFirst != 0 || r.PollLast != 0 {
			t.Fatalf("after a dropped poll and a later one: record %+v, want no span", r)
		}
		samples.Observe(ctx, snapshot(deviceID, bucket+40, 1_030))
		tick(t, m, ctx, bucket+340)
		if r := splitRecordOf(t, db, deviceID, bucket); r.PollFirst != 0 || r.PollLast != 0 {
			t.Fatalf("a later flush gave the record a span again: %+v", r)
		}
	})

	t.Run("a full ring", func(t *testing.T) {
		db, deviceID, samples, m := setup(t, 2)
		samples.Observe(ctx, snapshot(deviceID, bucket+10, 1_000))
		tick(t, m, ctx, bucket+310)
		// One poll stepped back into the bucket, then two in the next bucket
		// before any flush: every ring drops the stepped-back poll's reading,
		// so the flush has no row of the bucket at all.
		samples.Observe(ctx, snapshot(deviceID, bucket+20, 1_010))
		samples.Observe(ctx, snapshot(deviceID, bucket+310, 1_300))
		samples.Observe(ctx, snapshot(deviceID, bucket+320, 1_310))
		tick(t, m, ctx, bucket+330)
		if r := splitRecordOf(t, db, deviceID, bucket); r.PollFirst != 0 || r.PollLast != 0 {
			t.Fatalf("after a poll lost to a full ring: record %+v, want no span", r)
		}
		samples.Observe(ctx, snapshot(deviceID, bucket+30, 1_320))
		tick(t, m, ctx, bucket+340)
		if r := splitRecordOf(t, db, deviceID, bucket); r.PollFirst != 0 || r.PollLast != 0 {
			t.Fatalf("a later flush gave the record a span again: %+v", r)
		}
	})
}

func TestEventPruneRunsWhenHourlyFoldFails(t *testing.T) {
	ctx := context.Background()
	db, _ := openMaintainerDB(t)
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	if err := db.LogEvent(ctx, store.Event{TS: now.Add(-2 * time.Hour).Unix(),
		IngestedAt: now.Add(-2 * time.Hour).UnixMilli(), Category: "system",
		Severity: "warning", Event: "expired", Source: "openwrt-logd"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TABLE rollup_5m`); err != nil {
		t.Fatal(err)
	}
	m := NewMaintainer(db, New(Options{}), slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Retention = store.Retention{OpenWRTLogs: time.Hour}
	m.Now = func() time.Time { return now }
	m.Tick(ctx)
	var count int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("fold failure left %d expired events", count)
	}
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
