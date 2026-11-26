package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Retention is how long each resolution is kept. Defaults are decision D4's:
// 5-minute rollups for 14 days, hourly for 13 months, controller/audit events
// capped by row count, OpenWrt logd events kept for 24 hours, closed topology
// intervals kept for the API's 31-day history window, and explicit RF scans
// capped per stable radio identity. Association transitions are decision
// D21's: 30 days and at most 200,000 rows, oldest first.
type Retention struct {
	FiveMinute      time.Duration
	Hourly          time.Duration
	OpenWRTLogs     time.Duration
	TopologyHistory time.Duration
	// MaxRadioScansPerRadio caps terminal rows only; active work is preserved.
	MaxRadioScansPerRadio     int
	MaxOpenWRTEvents          int
	MaxOpenWRTEventsPerDevice int
	MaxEvents                 int
	// MaxAPITokenRequestEvents caps the per-request records of changes made
	// with API tokens separately from MaxEvents, so request telemetry cannot
	// evict account, token or apply lifecycle records.
	MaxAPITokenRequestEvents int
	// MaxMCPCallEvents caps the records of assistant calls on /mcp the same
	// way and separately again, so a chatty assistant cannot evict the
	// records of changes made with API tokens either.
	MaxMCPCallEvents int
	// AssociationEvents and MaxAssociationEvents bound the association
	// history by router log time; zero leaves that bound off.
	AssociationEvents    time.Duration
	MaxAssociationEvents int
	// AdGuardHistory bounds the stored AdGuard Home hours by their start
	// time; zero leaves that bound off.
	AdGuardHistory time.Duration
}

// DefaultRetention returns the shipped policy.
func DefaultRetention() Retention {
	return Retention{
		FiveMinute:                14 * 24 * time.Hour,
		Hourly:                    396 * 24 * time.Hour, // 13 months
		OpenWRTLogs:               24 * time.Hour,
		TopologyHistory:           31 * 24 * time.Hour,
		MaxRadioScansPerRadio:     1,
		MaxOpenWRTEvents:          100_000,
		MaxOpenWRTEventsPerDevice: 50_000,
		MaxEvents:                 100_000,
		MaxAPITokenRequestEvents:  20_000,
		MaxMCPCallEvents:          20_000,
		AssociationEvents:         DefaultAssociationRetention,
		MaxAssociationEvents:      DefaultMaxAssociationEvents,
		AdGuardHistory:            DefaultAdGuardHistoryRetention,
	}
}

// RollupRow is one aggregated window on its way into the database.
type RollupRow struct {
	DeviceID int64
	Kind     string
	Key      string
	TS       int64
	Avg      float64
	Min      float64
	Max      float64
	Cnt      int
	// PollFirst and PollLast span the identities of the polls that wrote the
	// window (telemetry.Rollup); 0 is stored as NULL, no identity.
	PollFirst int64
	PollLast  int64
	// RunStart marks a poll_answered window the writing process began
	// polling in part-way through (telemetry.Rollup.RunStart). It is stored
	// only to merge into a previous run's row for the window; with none, the
	// polls before the process started are unknown (a crashed run never
	// stored them), and the window is left a gap rather than scored without
	// them.
	RunStart bool
}

// Inside the rollup upsert: laterPolls is true when the incoming row and the
// stored one both carry a well-formed poll span and every incoming poll came
// after every stored one, as a later flush's always do (identities only grow,
// and a flush drains every poll observed before it); replayedPolls is true
// when the incoming span lies within the stored one, as a flush already
// counted in the row does.
const (
	spannedPolls = `(poll_first IS NOT NULL AND poll_last IS NOT NULL AND poll_first > 0 AND poll_last >= poll_first AND
  excluded.poll_first IS NOT NULL AND excluded.poll_last IS NOT NULL AND excluded.poll_first > 0 AND excluded.poll_last >= excluded.poll_first)`
	laterPolls    = `(` + spannedPolls + ` AND excluded.poll_first > poll_last)`
	replayedPolls = `(` + spannedPolls + ` AND excluded.poll_first >= poll_first AND excluded.poll_last <= poll_last)`
)

// The kinds WriteRollups knows by name: poll_window_answered is derived from
// poll_answered (telemetry.KindPollAnswered, KindPollWindowAnswered).
const (
	PollAnsweredKind       = "poll_answered"
	PollWindowAnsweredKind = "poll_window_answered"
)

// hourlyMean folds 5-minute rows into an hour's count-weighted mean, held
// inside the hour's extremes so floating-point rounding cannot put a share
// of answered polls above 1 or a mean outside the readings it averages.
const hourlyMean = `MIN(MAX(SUM(avg * cnt) / SUM(cnt), MIN(min)), MAX(max))`

// hourlyUpsert ends every statement that folds 5-minute rows into hourly ones.
// The guard makes it monotonic: an hour can be completed or re-stated with at
// least as many samples, never quietly reduced (FoldHourly says why).
const hourlyUpsert = `
ON CONFLICT(series_id, ts) DO UPDATE SET
  avg=excluded.avg, min=excluded.min, max=excluded.max, cnt=excluded.cnt
  WHERE excluded.cnt >= rollup_1h.cnt`

// WriteRollups persists a flush in ONE transaction.
//
// One transaction per flush is decision D4's write shape and the reason this
// function takes a slice rather than a row. It survived the move from a router
// to a container because it is right regardless of the disk: it bounds SQLite's
// work per tick, keeps the WAL small, and makes the whole flush either land or
// not.
//
// Rows are upserted rather than inserted. A flush that is retried after a crash
// must not double-count a window, and the aggregate for a completed window is
// idempotent by construction — the same samples produce the same average.
// Callers must never pass an in-progress window.
//
// A window can still be written by more than one flush: a poll observed after
// its window was flushed, a clock stepped back, a restart inside a window.
// Each such flush's readings come from later polls, and the poll spans say so:
// identities only grow within a process, every process draws above the one
// before (NextPollGeneration), and a flush drains every poll observed before
// it. So a row whose span lies wholly after the stored one is merged into it
// (counts summed, averages weighted by count, extremes widened, spans joined),
// and the row is again the whole window, as read by every poll that read it.
// A row whose span lies within the stored one is a flush already counted
// there, replayed: the row is left as it is, so a replay can neither shrink a
// merged row nor take back a reading a later flush added. Anything else (no
// span or a malformed one on either side, or spans that overlap without one
// containing the other, which no flush produces) cannot be told apart from a
// replay: the incoming row replaces the stored one and the result carries no
// span, so nothing reads it as the work of known polls.
//
// A late row (a flush written again after failed writes, a clock stepped
// back) can land in an hour already folded or already pruned. One in an hour
// the hourly fold has passed is folded again here, in the same transaction,
// so the hourly row has it whatever happens to the process next. One in an
// hour whose 5-minute rows were pruned is dropped, with every other row of
// that hour in the batch: the hourly row is then the only copy of the hour,
// and folding the late rows alone would overwrite it with a part of the hour.
// A poll's rows share one window, so this drops whole polls, read as polls
// that never ran.
//
// poll_window_answered is derived here, never taken from the caller: after a
// poll_answered row lands, its window's row is set from the stored, merged
// poll_answered row (that window's answered share, count 1), so a window
// written by two flushes (a restart inside it) is still one window with one
// share, and the hourly fold counts and averages windows, not flushes.
func (db *DB) WriteRollups(ctx context.Context, rows []RollupRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin rollup write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after a successful commit

	findSeries, err := tx.PrepareContext(ctx,
		`SELECT id FROM series WHERE device_id=? AND kind=? AND key=?`)
	if err != nil {
		return err
	}
	defer findSeries.Close()
	addSeries, err := tx.PrepareContext(ctx,
		`INSERT INTO series (device_id, kind, key)
		 SELECT ?,?,? WHERE EXISTS (SELECT 1 FROM devices WHERE id=?)`)
	if err != nil {
		return err
	}
	defer addSeries.Close()
	insert, err := tx.PrepareContext(ctx,
		`INSERT INTO rollup_5m (series_id, ts, avg, min, max, cnt, poll_first, poll_last) VALUES (?,?,?,?,?,?,?,?)
		 ON CONFLICT(series_id, ts) DO UPDATE SET
		   avg = CASE WHEN `+laterPolls+` THEN MIN(MAX((avg*cnt + excluded.avg*excluded.cnt) / (cnt + excluded.cnt),
		       MIN(min, excluded.min)), MAX(max, excluded.max))
		     WHEN `+replayedPolls+` THEN avg ELSE excluded.avg END,
		   min = CASE WHEN `+laterPolls+` THEN MIN(min, excluded.min) WHEN `+replayedPolls+` THEN min ELSE excluded.min END,
		   max = CASE WHEN `+laterPolls+` THEN MAX(max, excluded.max) WHEN `+replayedPolls+` THEN max ELSE excluded.max END,
		   cnt = CASE WHEN `+laterPolls+` THEN cnt + excluded.cnt WHEN `+replayedPolls+` THEN cnt ELSE excluded.cnt END,
		   poll_first = CASE WHEN `+laterPolls+` OR `+replayedPolls+` THEN poll_first ELSE NULL END,
		   poll_last = CASE WHEN `+laterPolls+` THEN excluded.poll_last WHEN `+replayedPolls+` THEN poll_last ELSE NULL END`)
	if err != nil {
		return err
	}
	defer insert.Close()
	deriveWindow, err := tx.PrepareContext(ctx,
		`INSERT INTO rollup_5m (series_id, ts, avg, min, max, cnt, poll_first, poll_last)
		 SELECT ?, ts, avg, avg, avg, 1, NULL, NULL FROM rollup_5m WHERE series_id = ? AND ts = ?
		 ON CONFLICT(series_id, ts) DO UPDATE SET
		   avg = excluded.avg, min = excluded.min, max = excluded.max, cnt = 1, poll_first = NULL, poll_last = NULL`)
	if err != nil {
		return err
	}
	defer deriveWindow.Close()
	priorRun, err := tx.PrepareContext(ctx, `SELECT EXISTS (SELECT 1 FROM rollup_5m r JOIN series s ON s.id = r.series_id
		WHERE s.device_id = ? AND s.kind = '`+PollAnsweredKind+`' AND s.key = '' AND r.ts = ?)`)
	if err != nil {
		return err
	}
	defer priorRun.Close()

	// Series IDs are cached for the transaction. A focused poll of a busy AP
	// produces hundreds of rows across a handful of series, and looking each one
	// up per row is the difference between one query and hundreds.
	ids := map[RollupRow]int64{}
	deletedDevices := map[int64]bool{}
	// An hour holding hourly rows and no 5-minute row was pruned: Prune cuts on
	// an hour boundary, and every other path that deletes 5-minute rows (a
	// device's removal, a stale series) deletes its hourly rows with them.
	prunedHour, err := tx.PrepareContext(ctx, `SELECT EXISTS (SELECT 1 FROM rollup_1h WHERE ts = ?)
		AND NOT EXISTS (SELECT 1 FROM rollup_5m WHERE ts >= ? AND ts < ?)`)
	if err != nil {
		return err
	}
	defer prunedHour.Close()
	pruned := map[int64]bool{}
	for _, r := range rows {
		hour := r.TS - r.TS%3600
		if _, seen := pruned[hour]; seen {
			continue
		}
		var gone bool
		if err := prunedHour.QueryRowContext(ctx, hour, hour, hour+3600).Scan(&gone); err != nil {
			return fmt.Errorf("store: check pruned hour %d: %w", hour, err)
		}
		pruned[hour] = gone
	}
	// The fold has passed every hour up to and including the newest hourly
	// row, so a row landing in any of those hours is folded again here.
	var folded int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts), 0) FROM rollup_1h`).Scan(&folded); err != nil {
		return fmt.Errorf("store: read hourly fold mark: %w", err)
	}
	type seriesHour struct{ series, hour int64 }
	refold := map[seriesHour]bool{}
	// series finds or creates the series of a row, clearing rows left under a
	// reused series number; ok is false when the device is gone.
	series := func(deviceID int64, kind, key string) (int64, bool, error) {
		ck := RollupRow{DeviceID: deviceID, Kind: kind, Key: key}
		if id, ok := ids[ck]; ok {
			return id, true, nil
		}
		id, parentExists, created, err := seriesID(ctx, findSeries, addSeries, deviceID, kind, key)
		if err != nil || !parentExists {
			return 0, false, err
		}
		if created {
			// SQLite hands a freed series number to the next series, and
			// rollups name their series by number alone, with no foreign
			// key. Rows still filed under the number belong to a series
			// that is gone (a database from before device removal deleted
			// its rollups in the same transaction, or a restored one); the
			// new series must not read them as its own history.
			for _, table := range []string{"rollup_5m", "rollup_1h"} {
				if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE series_id=?`, id); err != nil {
					return 0, false, fmt.Errorf("store: clear stale %s of series %s/%s: %w", table, kind, key, err)
				}
			}
		}
		ids[ck] = id
		return id, true, nil
	}
	for _, r := range rows {
		hour := r.TS - r.TS%3600
		if deletedDevices[r.DeviceID] || pruned[hour] || r.Kind == PollWindowAnsweredKind {
			continue
		}
		if r.RunStart && r.Kind == PollAnsweredKind && r.Key == "" {
			var stored bool
			if err := priorRun.QueryRowContext(ctx, r.DeviceID, r.TS).Scan(&stored); err != nil {
				return fmt.Errorf("store: check previous run's poll window %d: %w", r.TS, err)
			}
			if !stored {
				continue // the polls before this run are unknown: a gap
			}
		}
		id, ok, err := series(r.DeviceID, r.Kind, r.Key)
		if err != nil {
			return err
		}
		if !ok {
			// A completed poll can already be in the in-memory flush when
			// un-adoption deletes its device. Drop only that deleted
			// parent's rows; all other rows in this window still land.
			deletedDevices[r.DeviceID] = true
			continue
		}
		// A malformed span (one end missing, reversed, not positive) is no span.
		var first, last any
		if r.PollFirst > 0 && r.PollLast >= r.PollFirst {
			first, last = r.PollFirst, r.PollLast
		}
		if _, err := insert.ExecContext(ctx, id, r.TS, r.Avg, r.Min, r.Max, r.Cnt, first, last); err != nil {
			return fmt.Errorf("store: write rollup %s/%s: %w", r.Kind, r.Key, err)
		}
		if hour <= folded {
			refold[seriesHour{id, hour}] = true
		}
		if r.Kind != PollAnsweredKind || r.Key != "" {
			continue
		}
		window, _, err := series(r.DeviceID, PollWindowAnsweredKind, "")
		if err != nil {
			return err
		}
		if _, err := deriveWindow.ExecContext(ctx, window, id, r.TS); err != nil {
			return fmt.Errorf("store: derive poll window of %d: %w", r.TS, err)
		}
		if hour <= folded {
			refold[seriesHour{window, hour}] = true
		}
	}
	for sh := range refold {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO rollup_1h (series_id, ts, avg, min, max, cnt)
SELECT series_id, ?, `+hourlyMean+`, MIN(min), MAX(max), SUM(cnt)
  FROM rollup_5m
 WHERE series_id = ? AND ts >= ? AND ts < ? AND cnt > 0
 GROUP BY series_id`+hourlyUpsert, sh.hour, sh.series, sh.hour, sh.hour+3600); err != nil {
			return fmt.Errorf("store: fold late rollups of hour %d: %w", sh.hour, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit rollups: %w", err)
	}
	return nil
}

// seriesID finds or creates the series; created reports a new one. A parent
// device that no longer exists yields parentExists false.
func seriesID(ctx context.Context, find, add *sql.Stmt, deviceID int64,
	kind, key string) (id int64, parentExists, created bool, err error) {
	err = find.QueryRowContext(ctx, deviceID, kind, key).Scan(&id)
	if err == nil {
		return id, true, false, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, false, fmt.Errorf("store: look up series %s/%s: %w", kind, key, err)
	}
	res, err := add.ExecContext(ctx, deviceID, kind, key, deviceID)
	if err != nil {
		return 0, false, false, fmt.Errorf("store: create series %s/%s: %w", kind, key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, false, false, fmt.Errorf("store: inspect created series %s/%s: %w", kind, key, err)
	}
	if n == 0 {
		return 0, false, false, nil
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, false, false, fmt.Errorf("store: identify created series %s/%s: %w", kind, key, err)
	}
	return id, true, true, nil
}

// FoldHourly aggregates completed 5-minute rollups into hourly ones.
//
// The averaging is weighted by sample count, not a mean of means. Windows do not
// all carry the same number of samples — a device polled at the focused rate for
// part of an hour contributes twelve times as many readings as one at baseline —
// and an unweighted average would let a sparse window pull the hour around.
//
// before must be an hour boundary at or below the current hour; anything later
// would fold an hour that is still accumulating. A late row in an hour before
// the newest one folded is folded by WriteRollups as it lands.
func (db *DB) FoldHourly(ctx context.Context, before time.Time) error {
	cutoff := before.Truncate(time.Hour).Unix()
	// Fold only from the last hour already folded. Without this floor every tick
	// re-aggregates the entire 14-day 5-minute table, which is millions of rows
	// to redo the same arithmetic.
	//
	// Re-folding the boundary hour is NOT unconditionally harmless, which an
	// earlier version of this comment claimed. The floor only advances when new
	// 5-minute data arrives, so a fleet-wide gap pins it — and once retention
	// pruning starts eating that hour's 5-minute rows, each tick re-folds it
	// from a shrinking suffix and overwrites the correct hourly aggregate with a
	// partial one. By then the hourly row is the only copy of that hour left.
	//
	// The hourlyUpsert guard makes the upsert monotonic: an hour can be
	// completed or re-stated with at least as many samples, never quietly
	// reduced. Prune aligning its own cutoff to an hour boundary is the other
	// half.
	_, err := db.sql.ExecContext(ctx, `
INSERT INTO rollup_1h (series_id, ts, avg, min, max, cnt)
SELECT series_id, ts - (ts % 3600) AS hour,
       `+hourlyMean+`, MIN(min), MAX(max), SUM(cnt)
  FROM rollup_5m
 WHERE ts >= (SELECT COALESCE(MAX(ts), 0) FROM rollup_1h)
   AND ts < ? AND cnt > 0
 GROUP BY series_id, hour`+hourlyUpsert, cutoff)
	if err != nil {
		return fmt.Errorf("store: fold hourly rollups: %w", err)
	}
	return nil
}

// PruneResult reports what maintenance removed, so the daemon can log something
// truthful rather than "maintenance ran".
type PruneResult struct {
	FiveMinute int64
	Hourly     int64
	Events     int64
	Topology   int64
	RadioScans int64
	// AdGuardHistory counts the AdGuard Home hours removed.
	AdGuardHistory int64
}

// PruneEvents enforces event retention in its own transaction. Daemon startup
// and periodic maintenance use it independently of rollup folding so a broken
// telemetry ladder cannot leave the event table growing without a bound.
func (db *DB) PruneEvents(ctx context.Context, now time.Time, r Retention) (int64, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin event prune: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	pruned, err := pruneEventsOn(ctx, tx, now, r)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit event prune: %w", err)
	}
	return pruned, nil
}

// Prune enforces retention. It runs after FoldHourly, never before: dropping a
// 5-minute row that has not been folded yet loses the data outright rather than
// downsampling it.
func (db *DB) Prune(ctx context.Context, now time.Time, r Retention) (PruneResult, error) {
	var out PruneResult
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("store: begin prune: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if r.FiveMinute > 0 {
		// Aligned DOWN to an hour boundary so an hour is always either wholly
		// present at 5-minute resolution or wholly gone. An unaligned cutoff
		// cuts through an hour, and anything that later re-folds that hour sees
		// only the surviving tail.
		cut := now.Add(-r.FiveMinute).Unix()
		cut -= ((cut % 3600) + 3600) % 3600
		res, err := tx.ExecContext(ctx, `DELETE FROM rollup_5m WHERE ts < ?`, cut)
		if err != nil {
			return out, fmt.Errorf("store: prune 5m rollups: %w", err)
		}
		out.FiveMinute, _ = res.RowsAffected()
	}
	if r.Hourly > 0 {
		res, err := tx.ExecContext(ctx, `DELETE FROM rollup_1h WHERE ts < ?`,
			now.Add(-r.Hourly).Unix())
		if err != nil {
			return out, fmt.Errorf("store: prune hourly rollups: %w", err)
		}
		out.Hourly, _ = res.RowsAffected()
	}
	var eventErr error
	out.Events, eventErr = pruneEventsOn(ctx, tx, now, r)
	if eventErr != nil {
		return out, eventErr
	}
	if r.TopologyHistory > 0 {
		// Active edges are the current graph and have no expiry. Only intervals
		// whose exclusive end is outside the retained replay window are removed.
		res, err := tx.ExecContext(ctx,
			`DELETE FROM topology_edges WHERE valid_to IS NOT NULL AND valid_to <= ?`,
			now.Add(-r.TopologyHistory).UnixMilli())
		if err != nil {
			return out, fmt.Errorf("store: prune topology history: %w", err)
		}
		out.Topology, _ = res.RowsAffected()
	}
	if r.MaxRadioScansPerRadio > 0 {
		// The Radios API serves only the newest explicit result for a stable
		// radio key. Bound terminal history to that contract while leaving
		// pending/running device work untouched. Child BSS rows cascade.
		res, err := tx.ExecContext(ctx, `
DELETE FROM radio_scans WHERE id IN (
  SELECT id FROM (
    SELECT id, ROW_NUMBER() OVER (
      PARTITION BY device_id, radio_key ORDER BY started_at DESC, id DESC
    ) AS n
      FROM radio_scans WHERE status IN ('completed','failed')
  ) WHERE n > ?
)`, r.MaxRadioScansPerRadio)
		if err != nil {
			return out, fmt.Errorf("store: prune RF scans: %w", err)
		}
		out.RadioScans, _ = res.RowsAffected()
	}
	if r.AdGuardHistory > 0 {
		res, err := tx.ExecContext(ctx, `DELETE FROM adguard_history WHERE hour < ?`,
			now.Add(-r.AdGuardHistory).Unix())
		if err != nil {
			return out, fmt.Errorf("store: prune AdGuard history: %w", err)
		}
		out.AdGuardHistory, _ = res.RowsAffected()
	}
	// Rollups whose series is gone, collected only when one actually can be.
	//
	// Deleting a device cascades to `series`, but the rollup tables carry no
	// foreign key of their own, so those rows would otherwise outlive the
	// device forever. The sweep that collects them is a full scan of the two
	// largest tables in the schema, and the process has exactly one database
	// connection (SetMaxOpenConns(1)) — so running it every five minutes when
	// nothing has been deleted blocks every API read and every poll write for
	// the length of two scans, forever, to find nothing.
	//
	// SweepOrphans is therefore called from the paths that remove a device.
	// (An earlier comment justified the missing foreign key by claiming an
	// index on series_id would cost a write per row; that was wrong — these are
	// WITHOUT ROWID tables whose primary key already leads with series_id.)

	// Series rows whose every sample has been pruned are dead weight, and their
	// keys are client MACs — the one identifier guaranteed to churn. This runs
	// after the orphan sweep above, not before, or it would delete the series
	// that sweep uses to decide what is an orphan.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM series WHERE id NOT IN (SELECT series_id FROM rollup_5m)
                     AND id NOT IN (SELECT series_id FROM rollup_1h)`); err != nil {
		return out, fmt.Errorf("store: prune empty series: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("store: commit prune: %w", err)
	}
	return out, nil
}

func pruneEventsOn(ctx context.Context, exec *sql.Tx, now time.Time, r Retention) (int64, error) {
	var pruned int64
	if r.OpenWRTLogs > 0 {
		res, err := exec.ExecContext(ctx,
			`DELETE FROM events WHERE source='openwrt-logd' AND COALESCE(ingested_at, ts * 1000) < ?`,
			now.Add(-r.OpenWRTLogs).UnixMilli())
		if err != nil {
			return 0, fmt.Errorf("store: prune OpenWrt logd events: %w", err)
		}
		n, _ := res.RowsAffected()
		pruned += n
	}
	if r.MaxOpenWRTEventsPerDevice > 0 {
		if _, err := exec.ExecContext(ctx, `
UPDATE ingest_cursors
   SET continuity_gap_at=MAX(continuity_gap_at, ?)
 WHERE source='openwrt-logd' AND device_id IN (
   SELECT device_id FROM (
     SELECT device_id,
            ROW_NUMBER() OVER (
              PARTITION BY device_id
              ORDER BY COALESCE(ingested_at, ts * 1000) DESC, id DESC
            ) AS n
       FROM events
      WHERE source='openwrt-logd' AND device_id IS NOT NULL
   ) WHERE n > ?
)`, now.UnixMilli(), r.MaxOpenWRTEventsPerDevice); err != nil {
			return 0, fmt.Errorf("store: mark per-device OpenWrt logd truncation: %w", err)
		}
		res, err := exec.ExecContext(ctx, `
DELETE FROM events WHERE id IN (
  SELECT id FROM (
    SELECT id, ROW_NUMBER() OVER (
      PARTITION BY device_id
      ORDER BY COALESCE(ingested_at, ts * 1000) DESC, id DESC
    ) AS n
      FROM events WHERE source='openwrt-logd'
  ) WHERE n > ?
)`, r.MaxOpenWRTEventsPerDevice)
		if err != nil {
			return 0, fmt.Errorf("store: prune per-device OpenWrt logd events: %w", err)
		}
		n, _ := res.RowsAffected()
		pruned += n
	}
	if r.MaxOpenWRTEvents > 0 {
		if _, err := exec.ExecContext(ctx, `
UPDATE ingest_cursors
   SET continuity_gap_at=MAX(continuity_gap_at, ?)
 WHERE source='openwrt-logd' AND device_id IN (
   SELECT DISTINCT device_id FROM events
    WHERE source='openwrt-logd' AND device_id IS NOT NULL AND id NOT IN (
      SELECT id FROM events WHERE source='openwrt-logd'
       ORDER BY COALESCE(ingested_at, ts * 1000) DESC, id DESC LIMIT ?
    )
)`, now.UnixMilli(), r.MaxOpenWRTEvents); err != nil {
			return 0, fmt.Errorf("store: mark global OpenWrt logd truncation: %w", err)
		}
		res, err := exec.ExecContext(ctx, `
DELETE FROM events WHERE source='openwrt-logd' AND id NOT IN (
  SELECT id FROM events WHERE source='openwrt-logd'
   ORDER BY COALESCE(ingested_at, ts * 1000) DESC, id DESC LIMIT ?
)`, r.MaxOpenWRTEvents)
		if err != nil {
			return 0, fmt.Errorf("store: prune global OpenWrt logd events: %w", err)
		}
		n, _ := res.RowsAffected()
		pruned += n
	}
	if r.MaxEvents > 0 {
		// Controller/audit history remains row-count based. OpenWrt logd rows use
		// their independent time window above, so a noisy router cannot evict
		// controller outcomes or lose recent logs to this cap. API-token request
		// and assistant call rows have their own caps below for the same reason.
		res, err := exec.ExecContext(ctx, `
DELETE FROM events WHERE source <> 'openwrt-logd' AND event NOT IN (?,?) AND id NOT IN (
  SELECT id FROM events WHERE source <> 'openwrt-logd' AND event NOT IN (?,?) ORDER BY id DESC LIMIT ?)`,
			APITokenRequestEvent, MCPCallEvent, APITokenRequestEvent, MCPCallEvent, r.MaxEvents)
		if err != nil {
			return 0, fmt.Errorf("store: prune events: %w", err)
		}
		n, _ := res.RowsAffected()
		pruned += n
	}
	for _, budget := range []struct {
		event string
		max   int
	}{{APITokenRequestEvent, r.MaxAPITokenRequestEvents}, {MCPCallEvent, r.MaxMCPCallEvents}} {
		if budget.max <= 0 {
			continue
		}
		res, err := exec.ExecContext(ctx, `
DELETE FROM events WHERE event = ? AND id NOT IN (
  SELECT id FROM events WHERE event = ? ORDER BY id DESC LIMIT ?)`,
			budget.event, budget.event, budget.max)
		if err != nil {
			return 0, fmt.Errorf("store: prune %s events: %w", budget.event, err)
		}
		n, _ := res.RowsAffected()
		pruned += n
	}
	associations, err := pruneAssociationsOn(ctx, exec, now, r)
	if err != nil {
		return 0, err
	}
	return pruned + associations, nil
}

// SweepOrphans deletes rollups whose series row is gone, and any series row
// left with no rollups at all.
//
// Called when a device is removed, not on the maintenance tick: it is a full
// scan of both rollup tables, and doing that every five minutes to find nothing
// stalls the single database connection for no benefit.
func (db *DB) SweepOrphans(ctx context.Context) error {
	for _, table := range []string{"rollup_5m", "rollup_1h"} {
		if _, err := db.sql.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE series_id NOT IN (SELECT id FROM series)`); err != nil {
			return fmt.Errorf("store: sweep orphaned %s rows: %w", table, err)
		}
	}
	if _, err := db.sql.ExecContext(ctx, `
DELETE FROM series WHERE id NOT IN (SELECT series_id FROM rollup_5m)
                     AND id NOT IN (SELECT series_id FROM rollup_1h)`); err != nil {
		return fmt.Errorf("store: sweep empty series: %w", err)
	}
	// Ownership claims whose device is gone. Un-adopt drops them itself now,
	// but this catches the rows left by every un-adopt before it did, and any
	// path that removes a device without going through it. Left alone they are
	// not merely stale: sqlite reuses a freed row id, so the next device adopted
	// would inherit them.
	// Rows keyed on a device_id that no longer exists. Both tables carry
	// ON DELETE CASCADE, so this is a backstop for rows written before the
	// constraint took effect — and for the window when the connection pragmas
	// were applied per-connection rather than in the DSN, which is exactly how
	// the lab database came to hold claims for devices 1 and 2.
	for _, table := range []string{"owned_sections", "foreign_ssid_notes"} {
		if _, err := db.sql.ExecContext(ctx,
			`DELETE FROM `+table+
				` WHERE device_id NOT IN (SELECT id FROM devices)`); err != nil {
			return fmt.Errorf("store: sweep orphaned %s: %w", table, err)
		}
	}
	return nil
}

// Point is one value in a queried series.
type Point struct {
	TS  int64   `json:"ts"`
	Avg float64 `json:"avg"`
	Min float64 `json:"min"`
	Max float64 `json:"max"`
	Cnt int     `json:"cnt"`
}

// Series is one queried series with its points.
type Series struct {
	DeviceID int64   `json:"device_id"`
	Kind     string  `json:"kind"`
	Key      string  `json:"key"`
	Res      string  `json:"resolution"` // "5m" or "1h"
	Points   []Point `json:"points"`
}

// QuerySeries reads one series over a time range.
//
// Resolution is chosen from the range rather than requested: a caller asking for
// 5-minute points over a year wants a year of data, not 105,000 points it will
// immediately throw away. The threshold is where 5-minute retention ends, so the
// answer is also the only one that can be complete. hourly asks for hourly
// points over a shorter range too (a chart too narrow for 2,016 points); it
// never asks for finer points than the range allows, and it returns only
// hours that end by to, as the chart draws only completed buckets: an hour
// past a historical cutoff would carry readings from after it.
func (db *DB) QuerySeries(ctx context.Context, deviceID int64, kind, key string,
	from, to time.Time, hourly bool) (*Series, error) {

	table, res := "rollup_5m", "5m"
	if hourly || time.Since(from) > 14*24*time.Hour || to.Sub(from) > 7*24*time.Hour {
		table, res = "rollup_1h", "1h"
	}
	end := to.Unix() // exclusive bound on r.ts
	if hourly {
		end = to.Unix() - 3600 + 1 // r.ts + 3600 <= to
	}
	out := &Series{DeviceID: deviceID, Kind: kind, Key: key, Res: res, Points: []Point{}}

	rows, err := db.sql.QueryContext(ctx, `
SELECT r.ts, r.avg, r.min, r.max, r.cnt
  FROM `+table+` r JOIN series s ON s.id = r.series_id
 WHERE s.device_id=? AND s.kind=? AND s.key=? AND r.ts >= ? AND r.ts < ?
 ORDER BY r.ts`, deviceID, kind, key, from.Unix(), end)
	if err != nil {
		return nil, fmt.Errorf("store: query series %s/%s: %w", kind, key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var p Point
		if err := rows.Scan(&p.TS, &p.Avg, &p.Min, &p.Max, &p.Cnt); err != nil {
			return nil, err
		}
		out.Points = append(out.Points, p)
	}
	return out, rows.Err()
}

// PollHistoryStart is the start, in Unix seconds, of the earliest poll
// outcome window still stored for any device; ok is false when there is
// none. No build before poll_answered shipped wrote it, so on a controller
// that has kept its routers this is the day recording began, and a report
// must count nothing before it, as a gap or as an outage. Read from the
// rows rather than kept apart, so it needs no table of its own: the
// five-minute window while that row is retained, then the hour that held
// it, which counts the earlier windows of that hour as unpolled, never as
// answered or unanswered. Removing every router polled on the first day
// moves it to the earliest window of a router still adopted.
func (db *DB) PollHistoryStart(ctx context.Context) (ts int64, ok bool, err error) {
	var window, hour sql.NullInt64
	// The first row of each poll series by its (series_id, ts) key, then the
	// least of those: one index probe per series, not a scan of every row.
	if err := db.sql.QueryRowContext(ctx, `SELECT
		(SELECT MIN((SELECT r.ts FROM rollup_5m r WHERE r.series_id = s.id ORDER BY r.ts LIMIT 1))
		   FROM series s WHERE s.kind = ? AND s.key = ''),
		(SELECT MIN((SELECT h.ts FROM rollup_1h h WHERE h.series_id = s.id ORDER BY h.ts LIMIT 1))
		   FROM series s WHERE s.kind IN (?, ?) AND s.key = '')`,
		PollAnsweredKind, PollAnsweredKind, PollWindowAnsweredKind).Scan(&window, &hour); err != nil {
		return 0, false, fmt.Errorf("store: poll history start: %w", err)
	}
	switch {
	case window.Valid && (!hour.Valid || hour.Int64 >= window.Int64-window.Int64%3600):
		return window.Int64, true, nil
	case hour.Valid:
		return hour.Int64, true, nil
	}
	return 0, false, nil
}

// SeriesKeys lists the keys present for a device and kind — the interfaces that
// have throughput, the stations that have RSSI. It is what lets a screen offer
// a series picker without the caller guessing what exists.
func (db *DB) SeriesKeys(ctx context.Context, deviceID int64, kind string) ([]string, error) {
	return db.seriesKeys(ctx, `SELECT key FROM series WHERE device_id=? AND kind=? ORDER BY key`, kind, deviceID, kind)
}

// SeriesKeysStoredBefore lists the keys of a device and kind with retained
// evidence from before before (Unix seconds): a five-minute row starting
// before it, or an hourly row whose whole hour ends by it (an hourly row
// stamped :00 may hold only a reading from :50). The series a report ending
// then could have known about; one first stored later is not part of it.
func (db *DB) SeriesKeysStoredBefore(ctx context.Context, deviceID int64, kind string, before int64) ([]string, error) {
	return db.seriesKeys(ctx, `SELECT s.key FROM series s WHERE s.device_id=? AND s.kind=?
		AND (EXISTS (SELECT 1 FROM rollup_5m r WHERE r.series_id = s.id AND r.ts < ?)
		  OR EXISTS (SELECT 1 FROM rollup_1h h WHERE h.series_id = s.id AND h.ts + 3600 <= ?))
		ORDER BY s.key`, kind, deviceID, kind, before, before)
}

func (db *DB) seriesKeys(ctx context.Context, query, kind string, args ...any) ([]string, error) {
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list series keys for %s: %w", kind, err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
