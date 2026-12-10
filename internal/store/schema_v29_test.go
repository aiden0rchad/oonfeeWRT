package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A v28 database keeps every five-minute rollup, with no poll span (nobody
// recorded which polls wrote it), and gains a poll generation that grows by
// one per start. From then on a row carries the span of the flushes that
// wrote it: a flush of later polls is merged into it, a flush already in it
// (replayed, even after later ones were merged) leaves it as it is, and a row
// whose polls are unknown or malformed on either side, or that overlaps the
// stored span without lying inside it, replaces it and keeps no span.
func TestSchema29GivesRollupsTheirPollSpan(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v28.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:29:01", Host: "192.0.2.29", Name: "hall", Role: "ap"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	const bucket = int64(1_787_000_100)
	if err := db.WriteRollups(ctx, []RollupRow{
		{DeviceID: dev.ID, Kind: "poll_radio_split", TS: bucket, Avg: 1, Min: 1, Max: 1, Cnt: 3},
	}); err != nil {
		t.Fatal(err)
	}
	// Back to the v28 tables.
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
ALTER TABLE rollup_5m DROP COLUMN poll_first;
ALTER TABLE rollup_5m DROP COLUMN poll_last;
DROP TABLE poll_generation;
UPDATE schema_version SET version=28 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v28: %v", err)
	}
	defer db.Close()
	if err := verifySchemaV29(ctx, db.SQL()); err != nil {
		t.Fatal(err)
	}
	for want := int64(1); want <= 2; want++ {
		if got, err := db.NextPollGeneration(ctx); err != nil || got != want {
			t.Fatalf("poll generation %d, %v; want %d", got, err, want)
		}
	}
	read := func(kind string, ts int64) ObservabilityRollup {
		t.Helper()
		rows, _, _, err := db.QueryObservabilityRollups(ctx, ObservabilityRollupQuery{
			DeviceIDs: []int64{dev.ID}, Kinds: []string{kind}, From: ts * 1000, To: (ts + 300) * 1000})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s rows %+v, %v", kind, rows, err)
		}
		return rows[0]
	}
	write := func(rows ...RollupRow) {
		t.Helper()
		if err := db.WriteRollups(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	if old := read("poll_radio_split", bucket); old.Cnt != 3 || old.PollFirst != 0 || old.PollLast != 0 {
		t.Fatalf("migrated row = %+v, want its count and no poll span", old)
	}
	// The migrated row's polls are unknown: a new flush replaces it, and the
	// result cannot claim to be the work of the new flush's polls alone.
	write(RollupRow{DeviceID: dev.ID, Kind: "poll_radio_split", TS: bucket, Avg: 1, Min: 1, Max: 1, Cnt: 1, PollFirst: 41, PollLast: 41})
	if replaced := read("poll_radio_split", bucket); replaced.Cnt != 1 || replaced.PollFirst != 0 || replaced.PollLast != 0 {
		t.Fatalf("row over a migrated one = %+v, want the new count and no span", replaced)
	}

	next := bucket + 300
	first := RollupRow{DeviceID: dev.ID, Kind: "radio_clients", Key: "radio0", TS: next, Avg: 1, Min: 1, Max: 1, Cnt: 2, PollFirst: 41, PollLast: 42}
	write(first)
	write(first) // a retried flush
	if got := read("radio_clients", next); got.Cnt != 2 || got.PollFirst != 41 || got.PollLast != 42 {
		t.Fatalf("replayed flush = %+v, want it once", got)
	}
	write(RollupRow{DeviceID: dev.ID, Kind: "radio_clients", Key: "radio0", TS: next, Avg: 4, Min: 4, Max: 4, Cnt: 1, PollFirst: 50, PollLast: 50})
	if got := read("radio_clients", next); got.Cnt != 3 || got.Avg != 2 || got.Min != 1 || got.Max != 4 ||
		got.PollFirst != 41 || got.PollLast != 50 {
		t.Fatalf("later flush of other polls = %+v, want both merged: cnt 3, avg 2, 1..4, polls 41..50", got)
	}
	// A replay of the first flush, after the second was merged, leaves the
	// merged row whole: it neither shrinks the count nor drops the 4.
	write(first)
	if got := read("radio_clients", next); got.Cnt != 3 || got.Avg != 2 || got.Max != 4 || got.PollFirst != 41 || got.PollLast != 50 {
		t.Fatalf("replay of an earlier flush after a merge = %+v, want the merged row unchanged", got)
	}
	// Each case below in a bucket of its own, starting from a row with a span.
	bucketOf := next
	split := func(min float64, cnt int, first, last int64) RollupRow {
		return RollupRow{DeviceID: dev.ID, Kind: "poll_radio_split", TS: bucketOf, Avg: min, Min: min, Max: min, Cnt: cnt, PollFirst: first, PollLast: last}
	}
	spanOf := func() (int, int64, int64) {
		got := read("poll_radio_split", bucketOf)
		return got.Cnt, got.PollFirst, got.PollLast
	}
	// A failed split merged after two good ones stays recorded through a
	// replay of the good ones: the record keeps its 0.
	write(split(1, 2, 41, 42))
	write(split(0, 1, 50, 50))
	write(split(1, 2, 41, 42))
	if got := read("poll_radio_split", bucketOf); got.Cnt != 3 || got.Min != 0 || got.PollFirst != 41 || got.PollLast != 50 {
		t.Fatalf("record after good, failed, good again = %+v, want cnt 3, min 0, polls 41..50", got)
	}
	// Spans that overlap without one inside the other, or that come before
	// the stored one, are no flush's; nor is a malformed span. The incoming
	// row replaces the stored one and claims no polls.
	for _, c := range []struct {
		name        string
		first, last int64
	}{
		{"overlapping", 45, 60}, {"earlier", 30, 40}, {"reversed", 62, 61}, {"negative", -5, 3},
		{"no last", 61, 0}, {"no first", 0, 61},
	} {
		bucketOf += 300
		write(split(1, 2, 41, 50))
		write(split(1, 1, c.first, c.last))
		if cnt, first, last := spanOf(); cnt != 1 || first != 0 || last != 0 {
			t.Fatalf("%s incoming span: cnt %d, polls %d..%d; want the new count and no span", c.name, cnt, first, last)
		}
	}
	bucketOf += 300
	write(split(1, 2, 41, 50))
	if _, err := db.SQL().ExecContext(ctx, `UPDATE rollup_5m SET poll_last = NULL WHERE ts = ?`, bucketOf); err != nil {
		t.Fatal(err)
	}
	write(split(1, 1, 91, 92))
	if cnt, first, last := spanOf(); cnt != 1 || first != 0 || last != 0 {
		t.Fatalf("over a stored half span: cnt %d, polls %d..%d; want a replacement with no span", cnt, first, last)
	}
	write(RollupRow{DeviceID: dev.ID, Kind: "radio_clients", Key: "radio0", TS: next, Avg: 7, Min: 7, Max: 7, Cnt: 1})
	if got := read("radio_clients", next); got.Cnt != 1 || got.Avg != 7 || got.PollFirst != 0 || got.PollLast != 0 {
		t.Fatalf("row from unknown polls = %+v, want it to replace the row with no span", got)
	}
	// No span is stored as two NULLs, never as zeros or half a pair.
	var odd int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM rollup_5m
		WHERE poll_first = 0 OR poll_last = 0 OR (poll_first IS NULL) != (poll_last IS NULL)`).Scan(&odd); err != nil || odd != 0 {
		t.Fatalf("rows stored with a zero or half span: %d, %v", odd, err)
	}
}

// A database marked v29 whose rollup table is a rowid copy with the same
// columns (named like the real one or not), whose time index is gone
// (retention and the hourly fold would scan the whole table), or whose
// generation table admits a second row or a zero, is refused.
func TestSchema29AttestationRejectsLookalikeTables(t *testing.T) {
	for name, statements := range map[string][]string{
		"rowid rollups": {
			`ALTER TABLE rollup_5m RENAME TO rollup_5m_old`,
			`DROP INDEX rollup_5m_ts`,
			`CREATE TABLE rollup_5m (series_id INTEGER NOT NULL, ts INTEGER NOT NULL,
			   avg REAL, min REAL, max REAL, cnt INTEGER NOT NULL, poll_first INTEGER, poll_last INTEGER,
			   PRIMARY KEY (series_id, ts))`,
			`INSERT INTO rollup_5m SELECT * FROM rollup_5m_old`,
			`DROP TABLE rollup_5m_old`,
			`CREATE INDEX rollup_5m_ts ON rollup_5m(ts)`,
		},
		// A rowid table whose definition only names a constraint "without rowid".
		"rowid rollups named like the real thing": {
			`ALTER TABLE rollup_5m RENAME TO rollup_5m_old`,
			`DROP INDEX rollup_5m_ts`,
			`CREATE TABLE rollup_5m (series_id INTEGER NOT NULL, ts INTEGER NOT NULL,
			   avg REAL, min REAL, max REAL, cnt INTEGER NOT NULL, poll_first INTEGER, poll_last INTEGER,
			   CONSTRAINT "without rowid" PRIMARY KEY (series_id, ts))`,
			`INSERT INTO rollup_5m SELECT * FROM rollup_5m_old`,
			`DROP TABLE rollup_5m_old`,
			`CREATE INDEX rollup_5m_ts ON rollup_5m(ts)`,
		},
		"generation allowed to be zero": {
			`DROP TABLE poll_generation`,
			`CREATE TABLE poll_generation (id INTEGER PRIMARY KEY CHECK (id = 1), generation INTEGER NOT NULL)`,
		},
		"no time index": {`DROP INDEX rollup_5m_ts`},
		"unchecked generation": {
			`DROP TABLE poll_generation`,
			`CREATE TABLE poll_generation (id INTEGER PRIMARY KEY, generation INTEGER NOT NULL)`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "malformed-v29.db")
			keeper := testProtector(t, path)
			db, err := Open(ctx, driver, path, keeper)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range statements {
				if _, err := db.SQL().ExecContext(ctx, statement); err != nil {
					t.Fatalf("mutate schema (%s): %v", statement, err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := Open(ctx, driver, path, keeper); err == nil {
				reopened.Close()
				t.Fatal("a malformed v29 database opened")
			} else if !strings.Contains(err.Error(), "schema v29 attestation") {
				t.Fatalf("attestation error = %v", err)
			}
		})
	}
}
