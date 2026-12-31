package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Association history (schema 32): hostapd connect, disconnect and roam
// transitions kept for 30 days and at most 200,000 rows (owner decision D21),
// beside the spans of controller time in which each router's log was read
// without a break. The 24-hour router-log rows in events stay as they were;
// these rows are a compact copy of the transitions alone.

// The retained association history (owner decision D21). Rows go oldest
// first, by router log time, past either bound.
const (
	DefaultAssociationRetention = 30 * 24 * time.Hour
	DefaultMaxAssociationEvents = 200_000
)

// CoverageStep is what one router-log page proves about that router's log
// continuity.
type CoverageStep int

const (
	// CoverageNone extends nothing.
	CoverageNone CoverageStep = iota
	// CoverageExtend continues the device's newest span to the page's time,
	// or starts its first one: the page joined the last one without a gap.
	CoverageExtend
	// CoverageRestart starts a new span at the page's time: the ring lost
	// rows, the producer restarted, or its clock stepped back, so the time
	// since the last span is a gap.
	CoverageRestart
	// CoverageJoin is an empty ring. It proves no continuity, since rows may
	// have come and gone between two reads, but it proves the router's log is
	// read: from its first read the router is one whose silence a disconnect
	// needs (association_readers), with no span until a page proves one.
	CoverageJoin
)

// AssociationRecord is one connect, disconnect or roam transition, carried by
// the router-log event at index Event of its page. It is stored only when
// that event is: a replayed page adds nothing twice.
type AssociationRecord struct {
	Event          int
	AtMS           int64
	ClientMAC      string
	Action         string
	DeviceID       int64
	Iface          string
	FromDeviceID   int64
	FromIface      string
	FastTransition bool
	// AmendFast marks no new transition: hostapd said the client's current
	// attachment, the connect or roam at AtMS on this device, was a fast
	// transition (auth_alg=ft) only on a later line, so that row is updated.
	AmendFast bool
	// Uncovered keeps the row out of the page's coverage span: it was logged
	// before the router's clock stepped back within the page, so nothing
	// places it in the span the page starts.
	Uncovered bool
	// Late marks a connect or disconnect the correlator set aside as older
	// than the client's evidence from another access point. It is stored as
	// logged, for a report to read in time order.
	Late bool
}

// LogPage is one router-log page: its events, the association transitions
// among them, the cursor after it and what it proves about log continuity.
// Wireless says the page holds a hostapd station line, whether or not the
// correlator made a transition of it: from then on the router is one whose
// log a roam count needs. FastRoamFrom and FastRoamThrough, when set, are the
// event seconds of the first and last line on the page that completes a fast
// transition or that one may explain (explainFastRoamLines).
type LogPage struct {
	Events       []Event
	Associations []AssociationRecord
	Cursor       IngestCursor
	Coverage     CoverageStep
	Wireless     bool

	FastRoamFrom, FastRoamThrough int64
}

// Conditions, in the event detail, of the two lines hostapd logs for
// fast-transition attempts that may have done no harm.
const (
	// ConditionKeyAddFailed is a key the kernel refused: an error.
	ConditionKeyAddFailed = "wifi_key_add_failed"
	// ConditionFTKeyMissing is a fast transition hostapd refused for want of
	// the client's key: a warning.
	ConditionFTKeyMissing = "wifi_ft_key_missing"
	// ConditionFastRoamFollowed is either of those when a completed fast
	// transition followed at once: information.
	ConditionFastRoamFollowed = "wifi_fast_roam_followed"

	// DetailStationJoined and DetailFastJoin mark, in the event detail, a line
	// by which a client joined, and one that says it did so by a fast
	// transition (auth_alg=ft). The association history cannot answer that: it
	// keeps a join read out of order without the mark, and a repeat not at all.
	DetailStationJoined = "station_joined"
	DetailFastJoin      = "fast_join"

	// fastRoamWindowMS is how soon that fast transition must have followed.
	// The lines name no client, so the window is short.
	fastRoamWindowMS = 2_000

	fastRoamFollowedNote = "Probably harmless. hostapd logs this during 802.11r fast roaming when it offers a client's " +
		"key before the client has joined, which Linux refuses, or when a client tries several bands or access points and " +
		"keeps one. A client completed a fast roam on an adopted access point within two seconds after this line. The " +
		"line does not name its client, so that may have been another one. On Marvell mwlwifi radios with protected " +
		"management frames on, the same line has come shortly before the radio hung: look for driver timeouts after it."
)

// explainFastRoamLines turns the lines of fast-transition attempts into
// information when a fast transition completed right after them, on any
// adopted access point. It reads both sides from the stored log lines, since
// the join may be on the next page or in another access point's log, read
// earlier or later. from and through are the event seconds of the page's own
// such lines: only an attempt in that range, or within the window before it,
// can have gained an explanation. The router's own text and priority stay in
// the detail, and a line with no such join keeps its severity.
//
// A key refused just after a client joined on the same interface is not
// explained: hostapd sets the key again once the client has joined, and a
// refusal then is a real failure. Lines of one router are ordered by row, as
// the log was, so two in one millisecond are not confused, and compared only
// within one boot: a router without a battery clock starts each boot at the
// same time. Joins are client events; asking for the category first keeps a
// storm of refused keys from being compared with itself.
func explainFastRoamLines(ctx context.Context, tx *sql.Tx, source string, from, through int64) error {
	if _, err := tx.ExecContext(ctx, `
UPDATE events SET severity='info',
  detail_json=json_set(detail_json,'$.condition',?,'$.explanation',?,'$.joined_device_id',j.device_id,
    '$.joined_iface',j.in_iface,'$.joined_source_time_ms',j.at_ms)
 FROM (SELECT e.id AS event_id, a.device_id, a.in_iface, min(json_extract(a.detail_json,'$.source_time_ms')) AS at_ms
         FROM events e JOIN events a
           ON a.ts BETWEEN e.ts AND e.ts+?/1000
          AND json_extract(a.detail_json,'$.source_time_ms')
              BETWEEN json_extract(e.detail_json,'$.source_time_ms')
                  AND json_extract(e.detail_json,'$.source_time_ms')+?
        WHERE e.ts BETWEEN ?-?/1000 AND ? AND e.source=? AND e.severity IN ('error','warning')
          AND json_extract(e.detail_json,'$.condition') IN (?,?)
          AND a.source=e.source AND a.category='client' AND a.device_id IS NOT NULL
          AND json_extract(a.detail_json,'$.fast_join')
          AND (a.device_id!=e.device_id OR (a.id>e.id AND a.source_boot=e.source_boot))
          AND NOT EXISTS (SELECT 1 FROM events own
                WHERE own.ts BETWEEN e.ts-?/1000 AND e.ts AND own.source=e.source
                  AND own.device_id=e.device_id AND own.in_iface=e.in_iface AND own.id<e.id
                  AND own.category='client' AND own.source_boot=e.source_boot
                  AND json_extract(own.detail_json,'$.station_joined')
                  AND json_extract(own.detail_json,'$.source_time_ms')
                      BETWEEN json_extract(e.detail_json,'$.source_time_ms')-?
                          AND json_extract(e.detail_json,'$.source_time_ms'))
        GROUP BY e.id) AS j
 WHERE events.id=j.event_id`,
		ConditionFastRoamFollowed, fastRoamFollowedNote, fastRoamWindowMS, fastRoamWindowMS,
		from, fastRoamWindowMS, through, source, ConditionKeyAddFailed, ConditionFTKeyMissing,
		fastRoamWindowMS, fastRoamWindowMS); err != nil {
		return fmt.Errorf("store: explain fast-roam lines: %w", err)
	}
	return nil
}

// AppendLogPage persists a router-log page as AppendEventsAndCursor does, and
// in the same transaction its association transitions and the coverage span
// the page extends or starts, at Cursor.UpdatedAt on the controller's clock.
func (db *DB) AppendLogPage(ctx context.Context, page LogPage) (int, error) {
	for i, record := range page.Associations {
		if record.Event < 0 || record.Event >= len(page.Events) {
			return 0, fmt.Errorf("store: association %d names no event of its page", i)
		}
		if record.Action != "connect" && record.Action != "disconnect" && record.Action != "roam" {
			return 0, fmt.Errorf("store: association %d has action %q", i, record.Action)
		}
		if record.ClientMAC == "" || record.DeviceID != page.Cursor.DeviceID || record.AtMS <= 0 {
			return 0, fmt.Errorf("store: association %d needs a client, its page's device and a time", i)
		}
	}
	if page.Coverage != CoverageNone && page.Coverage != CoverageExtend && page.Coverage != CoverageRestart &&
		page.Coverage != CoverageJoin {
		return 0, errors.New("store: unknown coverage step")
	}
	return db.appendEventsAndCursor(ctx, page.Events, page.Cursor, func(ctx context.Context, tx *sql.Tx, cursor IngestCursor, added []bool) error {
		step := page.Coverage
		// A page delivered again (it leads to the cursor already committed)
		// belongs to the span its first delivery started; a second span would
		// split its rows'. Only the committed cursor says so: a page after a
		// real ring gap can add no new row too, when every row on it is a
		// warning merged into an existing one.
		if step == CoverageRestart {
			var boot, position string
			err := tx.QueryRowContext(ctx, `SELECT boot_id, cursor FROM ingest_cursors WHERE device_id=? AND source=?`,
				cursor.DeviceID, cursor.Source).Scan(&boot, &position)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("store: read committed log cursor: %w", err)
			}
			if err == nil && boot == cursor.BootID && position == cursor.Cursor {
				step = CoverageExtend
			}
		}
		coverageID, err := recordCoverageOn(ctx, tx, cursor.DeviceID, cursor.UpdatedAt, step)
		if err != nil {
			return err
		}
		for _, record := range page.Associations {
			if !added[record.Event] {
				continue
			}
			if record.AmendFast {
				if _, err := tx.ExecContext(ctx, `
UPDATE association_events SET fast_transition=1
WHERE client_mac=? AND device_id=? AND at_ms=? AND action IN ('connect','roam')`,
					strings.ToLower(record.ClientMAC), record.DeviceID, record.AtMS); err != nil {
					return fmt.Errorf("store: amend association: %w", err)
				}
				continue
			}
			var from any
			if record.FromDeviceID > 0 {
				from = record.FromDeviceID
			}
			var coverage any
			if coverageID > 0 && !record.Uncovered {
				coverage = coverageID
			}
			ft := 0
			if record.FastTransition {
				ft = 1
			}
			// A transition from a device removed meanwhile keeps its row with
			// no origin rather than failing the page. The origin's log is
			// its current reader: the correlator forgets every attachment
			// when a device is removed, so a roam never names an older one.
			if _, err := tx.ExecContext(ctx, `
INSERT INTO association_events
  (at_ms, ingested_at, client_mac, action, device_id, iface, from_device_id, from_iface, fast_transition, coverage_id,
   from_reader_id)
VALUES (?,?,?,?,?,?,(SELECT id FROM devices WHERE id=?),?,?,?,
  (SELECT id FROM association_readers WHERE device_id=? AND removed_ms IS NULL))`,
				record.AtMS, cursor.UpdatedAt, strings.ToLower(record.ClientMAC), record.Action,
				record.DeviceID, record.Iface, from, record.FromIface, ft, coverage, from); err != nil {
				return fmt.Errorf("store: record association: %w", err)
			}
		}
		if page.FastRoamFrom > 0 {
			if err := explainFastRoamLines(ctx, tx, cursor.Source, page.FastRoamFrom, page.FastRoamThrough); err != nil {
				return err
			}
		}
		// A router that has logged a Wi-Fi station line stays one a roam
		// count needs after retention removes the line.
		if page.Wireless {
			if _, err := tx.ExecContext(ctx, `UPDATE association_readers SET wireless=1
 WHERE device_id=? AND removed_ms IS NULL AND wireless=0`, cursor.DeviceID); err != nil {
				return fmt.Errorf("store: mark Wi-Fi router: %w", err)
			}
		}
		return nil
	})
}

// recordCoverageOn applies one page's coverage step: it makes the device's
// log a current reader from its first read, and returns the span the page
// belongs to, 0 for none.
func recordCoverageOn(ctx context.Context, tx *sql.Tx, deviceID, at int64, step CoverageStep) (int64, error) {
	if step == CoverageNone {
		return 0, nil
	}
	if at <= 0 {
		return 0, errors.New("store: coverage needs the page's time")
	}
	var reader int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM association_readers WHERE device_id=? AND removed_ms IS NULL`, deviceID).Scan(&reader)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx,
			`INSERT INTO association_readers (device_id, since_ms) VALUES (?,?) RETURNING id`, deviceID, at).Scan(&reader)
	}
	if err != nil {
		return 0, fmt.Errorf("store: read log reader: %w", err)
	}
	if step == CoverageJoin {
		return 0, nil
	}
	if step == CoverageExtend {
		var id int64
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM association_coverage WHERE reader_id=? ORDER BY id DESC LIMIT 1`, reader).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("store: read log coverage: %w", err)
		}
		if id > 0 {
			if _, err := tx.ExecContext(ctx,
				`UPDATE association_coverage SET end_ms=MAX(end_ms, ?) WHERE id=?`, at, id); err != nil {
				return 0, fmt.Errorf("store: extend log coverage: %w", err)
			}
			return id, nil
		}
	}
	var id int64
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO association_coverage (reader_id, start_ms, end_ms) VALUES (?,?,?) RETURNING id`,
		reader, at, at).Scan(&id); err != nil {
		return 0, fmt.Errorf("store: start log coverage: %w", err)
	}
	return id, nil
}

// RemoveAssociationReaderOn ends the current reader of a device being
// removed, in the removal's transaction: its log took part in the history up
// to then and no longer does, and a device that takes its ID later starts a
// new reader.
func RemoveAssociationReaderOn(ctx context.Context, tx *sql.Tx, deviceID, at int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE association_readers SET removed_ms=MAX(since_ms, ?)
 WHERE device_id=? AND removed_ms IS NULL`, at, deviceID); err != nil {
		return fmt.Errorf("store: end log reader: %w", err)
	}
	return nil
}

// pruneAssociationsOn enforces the association history's age and row bounds,
// oldest router time first, and records how far it deleted: the newest router
// time, so a report reaching back to it is told it is truncated, and the
// newest controller time a deleted row was read, so the roaming alert knows
// its count is incomplete. Coverage spans go once they end before the age
// cut, apart from each current reader's newest, which a later page may still
// extend; a removed router's reader goes once none of its spans is left.
func pruneAssociationsOn(ctx context.Context, tx *sql.Tx, now time.Time, r Retention) (int64, error) {
	var pruned int64
	var through, throughRead sql.NullInt64
	mark := func(at, read sql.NullInt64) {
		if at.Valid && (!through.Valid || at.Int64 > through.Int64) {
			through = at
		}
		if read.Valid && (!throughRead.Valid || read.Int64 > throughRead.Int64) {
			throughRead = read
		}
	}
	if r.AssociationEvents > 0 {
		cut := now.Add(-r.AssociationEvents).UnixMilli()
		var newest, newestRead sql.NullInt64
		if err := tx.QueryRowContext(ctx,
			`SELECT MAX(at_ms), MAX(ingested_at) FROM association_events WHERE at_ms < ?`, cut).Scan(&newest, &newestRead); err != nil {
			return 0, fmt.Errorf("store: read expired associations: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM association_events WHERE at_ms < ?`, cut)
		if err != nil {
			return 0, fmt.Errorf("store: prune expired associations: %w", err)
		}
		n, _ := res.RowsAffected()
		pruned += n
		mark(newest, newestRead)
		// Extending an older span instead of the newest would join two spans
		// across the gap between them.
		if _, err := tx.ExecContext(ctx, `DELETE FROM association_coverage WHERE end_ms < ?
   AND id NOT IN (SELECT MAX(c.id) FROM association_coverage c
                    JOIN association_readers r ON r.id = c.reader_id
                   WHERE r.removed_ms IS NULL GROUP BY c.reader_id)`, cut); err != nil {
			return 0, fmt.Errorf("store: prune expired log coverage: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM association_readers WHERE removed_ms < ?
   AND NOT EXISTS (SELECT 1 FROM association_coverage c WHERE c.reader_id = association_readers.id)`, cut); err != nil {
			return 0, fmt.Errorf("store: prune removed log readers: %w", err)
		}
	}
	if r.MaxAssociationEvents > 0 {
		var newest, newestRead sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT at_ms FROM association_events
 ORDER BY at_ms DESC, id DESC LIMIT 1 OFFSET ?`, r.MaxAssociationEvents).Scan(&newest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("store: read associations over the cap: %w", err)
		}
		if newest.Valid {
			const over = `SELECT id FROM association_events ORDER BY at_ms DESC, id DESC LIMIT -1 OFFSET ?`
			if err := tx.QueryRowContext(ctx, `SELECT MAX(ingested_at) FROM association_events WHERE id IN (`+over+`)`,
				r.MaxAssociationEvents).Scan(&newestRead); err != nil {
				return 0, fmt.Errorf("store: read associations over the cap: %w", err)
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM association_events WHERE id IN (`+over+`)`, r.MaxAssociationEvents)
			if err != nil {
				return 0, fmt.Errorf("store: prune associations over the cap: %w", err)
			}
			n, _ := res.RowsAffected()
			pruned += n
			mark(newest, newestRead)
		}
	}
	if through.Valid {
		if _, err := tx.ExecContext(ctx, `INSERT INTO association_retention (id, pruned_through_ms, pruned_ingested_through_ms)
VALUES (1, ?, ?)
ON CONFLICT(id) DO UPDATE SET pruned_through_ms=MAX(pruned_through_ms, excluded.pruned_through_ms),
  pruned_ingested_through_ms=MAX(pruned_ingested_through_ms, excluded.pruned_ingested_through_ms)`,
			through.Int64, throughRead.Int64); err != nil {
			return 0, fmt.Errorf("store: record association truncation: %w", err)
		}
	}
	return pruned, nil
}

// AssociationEvent is one stored transition. DeviceID and FromDeviceID are 0
// once their device is removed; CoverageID is 0 when the span is gone or the
// row was logged before a clock step on its page. FromReaderID is the log of
// the access point a roam left, which outlives that device; 0 for none.
type AssociationEvent struct {
	ID             int64
	AtMS           int64
	IngestedAt     int64
	ClientMAC      string
	Action         string
	DeviceID       int64
	Iface          string
	FromDeviceID   int64
	FromIface      string
	FastTransition bool
	CoverageID     int64
	FromReaderID   int64
}

// CoverageSpan is one stretch of controller time over which a router's log
// was read without a break, both ends inclusive, in Unix milliseconds.
type CoverageSpan struct {
	ID       int64
	ReaderID int64
	StartMS  int64
	EndMS    int64
}

// AssociationReader is one router log the controller has read, from its first
// read (SinceMS) until its device was removed (RemovedMS, 0 while it is not),
// both on the controller's clock. DeviceID is the device it belonged to,
// which a later device may have taken.
type AssociationReader struct {
	ID        int64
	DeviceID  int64
	SinceMS   int64
	RemovedMS int64
}

// AssociationPeriod is everything a presence report reads for one period, in
// one read transaction so retention cannot run between its parts: every
// transition in the period and each client's last few before it (Events,
// by router time then id); the coverage spans overlapping the period
// (Coverage) and those the events name (in Spans by ID with them); every
// router log read before the period ends, removed ones included (Readers);
// the earliest retained span start (0 for none); and the newest router time
// retention has deleted a transition from (0 for none).
type AssociationPeriod struct {
	Events          []AssociationEvent
	Coverage        []CoverageSpan
	Spans           map[int64]CoverageSpan
	Readers         []AssociationReader
	HistoryStartMS  int64
	PrunedThroughMS int64
}

const associationColumns = `id, at_ms, ingested_at, client_mac, action, COALESCE(device_id,0), iface,
 COALESCE(from_device_id,0), from_iface, fast_transition, COALESCE(coverage_id,0), COALESCE(from_reader_id,0)`

func scanAssociations(rows *sql.Rows) ([]AssociationEvent, error) {
	defer rows.Close()
	var out []AssociationEvent
	for rows.Next() {
		var e AssociationEvent
		var ft int
		if err := rows.Scan(&e.ID, &e.AtMS, &e.IngestedAt, &e.ClientMAC, &e.Action, &e.DeviceID, &e.Iface,
			&e.FromDeviceID, &e.FromIface, &ft, &e.CoverageID, &e.FromReaderID); err != nil {
			return nil, fmt.Errorf("store: read association: %w", err)
		}
		e.FastTransition = ft == 1
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read associations: %w", err)
	}
	return out, nil
}

// associationLookback is how many of a client's transitions before a period
// are read to know its state when the period starts: the newest one can be a
// late disconnect from an access point it had already left.
const associationLookback = 4

// AssociationsForPeriod reads the association history a report over
// [from, to) needs (AssociationPeriod).
func (db *DB) AssociationsForPeriod(ctx context.Context, from, to int64) (AssociationPeriod, error) {
	out := AssociationPeriod{Spans: map[int64]CoverageSpan{}}
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck
	var start, through sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT MIN(start_ms) FROM association_coverage),
 (SELECT pruned_through_ms FROM association_retention WHERE id=1)`).Scan(&start, &through); err != nil {
		return out, fmt.Errorf("store: read association history bounds: %w", err)
	}
	out.HistoryStartMS, out.PrunedThroughMS = start.Int64, through.Int64
	readers, err := tx.QueryContext(ctx, `SELECT id, device_id, since_ms, COALESCE(removed_ms,0)
  FROM association_readers WHERE since_ms < ? ORDER BY id`, to)
	if err != nil {
		return out, fmt.Errorf("store: read log readers: %w", err)
	}
	for readers.Next() {
		var reader AssociationReader
		if err := readers.Scan(&reader.ID, &reader.DeviceID, &reader.SinceMS, &reader.RemovedMS); err != nil {
			readers.Close()
			return out, fmt.Errorf("store: read log readers: %w", err)
		}
		out.Readers = append(out.Readers, reader)
	}
	if err := readers.Close(); err != nil {
		return out, fmt.Errorf("store: read log readers: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+associationColumns+` FROM (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY client_mac ORDER BY at_ms DESC, id DESC) AS n
    FROM association_events WHERE at_ms < ?
) WHERE n <= ?
UNION ALL
SELECT `+associationColumns+` FROM association_events WHERE at_ms >= ? AND at_ms < ?
ORDER BY 2, 1`, from, associationLookback, from, to)
	if err != nil {
		return out, fmt.Errorf("store: read associations: %w", err)
	}
	if out.Events, err = scanAssociations(rows); err != nil {
		return out, err
	}
	if out.Coverage, err = coverageSpansOn(ctx, tx, `SELECT id, reader_id, start_ms, end_ms FROM association_coverage
 WHERE end_ms >= ? AND start_ms < ? ORDER BY reader_id, start_ms, id`, from, to); err != nil {
		return out, err
	}
	for _, span := range out.Coverage {
		out.Spans[span.ID] = span
	}
	named, err := coverageSpansOn(ctx, tx, `SELECT DISTINCT c.id, c.reader_id, c.start_ms, c.end_ms
  FROM association_coverage c JOIN (
    SELECT coverage_id FROM (
      SELECT coverage_id, ROW_NUMBER() OVER (PARTITION BY client_mac ORDER BY at_ms DESC, id DESC) AS n
        FROM association_events WHERE at_ms < ?
    ) WHERE n <= ?
    UNION SELECT coverage_id FROM association_events WHERE at_ms >= ? AND at_ms < ?
  ) used ON used.coverage_id = c.id`, from, associationLookback, from, to)
	if err != nil {
		return out, err
	}
	for _, span := range named {
		out.Spans[span.ID] = span
	}
	return out, nil
}

func coverageSpansOn(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]CoverageSpan, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read log coverage: %w", err)
	}
	defer rows.Close()
	var out []CoverageSpan
	for rows.Next() {
		var span CoverageSpan
		if err := rows.Scan(&span.ID, &span.ReaderID, &span.StartMS, &span.EndMS); err != nil {
			return nil, fmt.Errorf("store: read log coverage: %w", err)
		}
		out = append(out, span)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read log coverage: %w", err)
	}
	return out, nil
}

// RoamFilter narrows a roam listing; zero fields do not filter. DeviceID
// matches the access point a client roamed from or to.
type RoamFilter struct {
	ClientMAC string
	DeviceID  int64
}

// RoamPair is the number of roams between two access points in a period.
// A device ID of 0 is a device since removed.
type RoamPair struct {
	FromDeviceID int64
	ToDeviceID   int64
	Roams        int
	Fast         int
}

// RoamListing is the newest roams of a period matching a filter, how many
// matched, every access-point pair among them, and the retention marks of
// AssociationPeriod, all read in one transaction.
type RoamListing struct {
	Roams           []AssociationEvent
	Total           int
	Pairs           []RoamPair
	HistoryStartMS  int64
	PrunedThroughMS int64
}

// RoamsBetween lists at most limit roams in [from, to) matching f, newest
// first.
func (db *DB) RoamsBetween(ctx context.Context, from, to int64, f RoamFilter, limit int) (RoamListing, error) {
	var out RoamListing
	if limit <= 0 {
		return out, errors.New("store: roam listing needs a positive limit")
	}
	where := `action='roam' AND at_ms >= ? AND at_ms < ?`
	args := []any{from, to}
	if f.ClientMAC != "" {
		where += ` AND client_mac=?`
		args = append(args, strings.ToLower(f.ClientMAC))
	}
	if f.DeviceID != 0 {
		where += ` AND (device_id=? OR from_device_id=?)`
		args = append(args, f.DeviceID, f.DeviceID)
	}
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck
	var start, through sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT
 (SELECT MIN(start_ms) FROM association_coverage),
 (SELECT pruned_through_ms FROM association_retention WHERE id=1)`).Scan(&start, &through); err != nil {
		return out, fmt.Errorf("store: read association history bounds: %w", err)
	}
	out.HistoryStartMS, out.PrunedThroughMS = start.Int64, through.Int64
	rows, err := tx.QueryContext(ctx, `SELECT `+associationColumns+` FROM association_events WHERE `+where+`
 ORDER BY at_ms DESC, id DESC LIMIT ?`, append(append([]any{}, args...), limit)...)
	if err != nil {
		return out, fmt.Errorf("store: read roams: %w", err)
	}
	if out.Roams, err = scanAssociations(rows); err != nil {
		return out, err
	}
	pairRows, err := tx.QueryContext(ctx, `SELECT COALESCE(from_device_id,0), COALESCE(device_id,0), COUNT(*), SUM(fast_transition)
  FROM association_events WHERE `+where+`
 GROUP BY 1, 2 ORDER BY 3 DESC, 1, 2`, args...)
	if err != nil {
		return out, fmt.Errorf("store: count roams: %w", err)
	}
	defer pairRows.Close()
	for pairRows.Next() {
		var pair RoamPair
		if err := pairRows.Scan(&pair.FromDeviceID, &pair.ToDeviceID, &pair.Roams, &pair.Fast); err != nil {
			return out, fmt.Errorf("store: count roams: %w", err)
		}
		out.Total += pair.Roams
		out.Pairs = append(out.Pairs, pair)
	}
	if err := pairRows.Err(); err != nil {
		return out, fmt.Errorf("store: count roams: %w", err)
	}
	return out, nil
}

// RoamEvidence is the roaming alert's evidence for a set of access points,
// read in one transaction. A roam is recorded on the page of the router the
// client roamed to, so a count for one access point needs every Wi-Fi
// router's log (a current reader that has ever logged an association, or an
// adopted router a retained roam came from), not only its own:
//
//   - EndMS is the earliest end of their newest coverage spans, the one
//     controller instant every one of them was read up to, and StartMS the
//     latest start of those spans: [EndMS-window, EndMS] was read without a
//     break by all of them only when StartMS <= EndMS-window.
//   - Unread is a Wi-Fi router whose log has no span, or whose last read did
//     not extend its newest span (an empty ring, an unreadable cursor), so
//     its log since is unproven; 0 for none.
//   - Roams counts the roams to or from each target whose page was read
//     (ingested_at, the controller's clock, like the spans) in
//     (EndMS-window, EndMS], so a router whose clock is off cannot move a
//     roam out of the window or into it.
//   - Read is whether each target's log is read; Wireless whether it is a
//     Wi-Fi router: a log that never names a transition (a wired router, or
//     hostapd not logging) proves no roam count, zero included.
//   - PrunedReadThroughMS is the newest controller time retention deleted a
//     row that was read at, on the clock Roams counts by.
//   - RemovedMS is the latest removal of a Wi-Fi router after EndMS-window,
//     0 for none: its log is no longer read, but a roam to or from it in its
//     last minutes may never have been read either.
type RoamEvidence struct {
	EndMS               int64
	StartMS             int64
	Unread              int64
	Roams               map[int64]int
	Read                map[int64]bool
	Wireless            map[int64]bool
	PrunedReadThroughMS int64
	RemovedMS           int64
}

// RoamRates reads the roam evidence for deviceIDs over a trailing window.
func (db *DB) RoamRates(ctx context.Context, deviceIDs []int64, window time.Duration) (RoamEvidence, error) {
	out := RoamEvidence{Roams: map[int64]int{}, Read: map[int64]bool{}, Wireless: map[int64]bool{}}
	if len(deviceIDs) == 0 {
		return out, nil
	}
	tx, err := db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback() //nolint:errcheck
	var through sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT pruned_ingested_through_ms FROM association_retention WHERE id=1`).Scan(&through); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("store: read association truncation: %w", err)
	}
	out.PrunedReadThroughMS = through.Int64
	// Every Wi-Fi router, with its newest span (NULLs for none) and its
	// cursor's last read. The participation is kept on the reader, so it
	// outlives the router's last retained association row. An adopted router
	// whose log has no current reader but that a retained roam came from is
	// Wi-Fi with an unread log; the scan for one runs only for adopted
	// devices without a reader, which are rare.
	rows, err := tx.QueryContext(ctx, `SELECT w.id, c.start_ms, c.end_ms, k.updated_at
  FROM (SELECT r.device_id AS id, r.id AS reader FROM association_readers r
         WHERE r.removed_ms IS NULL AND r.wireless = 1
        UNION ALL
        SELECT d.id, NULL FROM devices d
         WHERE NOT EXISTS (SELECT 1 FROM association_readers r WHERE r.device_id = d.id AND r.removed_ms IS NULL)
           AND EXISTS (SELECT 1 FROM association_events e WHERE e.from_device_id = d.id)) w
  LEFT JOIN association_coverage c ON c.id = (SELECT MAX(id) FROM association_coverage WHERE reader_id = w.reader)
  LEFT JOIN ingest_cursors k ON k.device_id = w.id AND k.source = 'openwrt-logd'
 ORDER BY w.id`)
	if err != nil {
		return out, fmt.Errorf("store: read Wi-Fi router coverage: %w", err)
	}
	defer rows.Close()
	first := true
	for rows.Next() {
		var id int64
		var start, end, read sql.NullInt64
		if err := rows.Scan(&id, &start, &end, &read); err != nil {
			return out, fmt.Errorf("store: read Wi-Fi router coverage: %w", err)
		}
		out.Wireless[id] = true
		if !end.Valid || (read.Valid && read.Int64 > end.Int64) {
			if out.Unread == 0 {
				out.Unread = id
			}
			continue
		}
		if first || end.Int64 < out.EndMS {
			out.EndMS = end.Int64
		}
		if first || start.Int64 > out.StartMS {
			out.StartMS = start.Int64
		}
		first = false
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("store: read Wi-Fi router coverage: %w", err)
	}
	rows.Close()
	if !first {
		var removed sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(removed_ms) FROM association_readers
 WHERE wireless = 1 AND removed_ms > ?`, out.EndMS-window.Milliseconds()).Scan(&removed); err != nil {
			return out, fmt.Errorf("store: read removed Wi-Fi routers: %w", err)
		}
		out.RemovedMS = removed.Int64
	}
	for _, id := range deviceIDs {
		var read bool
		if err := tx.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM association_readers WHERE device_id=? AND removed_ms IS NULL)`, id).Scan(&read); err != nil {
			return out, fmt.Errorf("store: read log readers: %w", err)
		}
		out.Read[id] = read
		if !out.Wireless[id] || first {
			continue
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM association_events
 WHERE action='roam' AND ingested_at > ? AND ingested_at <= ? AND (device_id=? OR from_device_id=?)`,
			out.EndMS-window.Milliseconds(), out.EndMS, id, id).Scan(&n); err != nil {
			return out, fmt.Errorf("store: count roams: %w", err)
		}
		out.Roams[id] = n
	}
	return out, nil
}

// associationSeedRows is how many of a client's newest transitions the
// correlator replays after a controller restart.
const associationSeedRows = 8

// AssociationSeed is what the correlator is rebuilt from after a controller
// restart: each client's newest transitions, in the order they were stored,
// which is the order the live correlator took them in. Replayed through the
// same rules, they end where it ended, a reconciled make-before-break roam
// included, and a disconnect's attachment keeps its start. Left out: rows
// read before a log break recorded since, rows whose router was removed, and
// rows with no span, which were logged before a clock step on their page
// (the live correlator started over at the step, so they hold no state).
func (db *DB) AssociationSeed(ctx context.Context) ([]AssociationEvent, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT `+associationColumns+` FROM (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY client_mac ORDER BY id DESC) AS n
    FROM association_events
) e WHERE n <= ? AND device_id IS NOT NULL AND coverage_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM ingest_cursors k
                   WHERE k.source = 'openwrt-logd' AND k.continuity_gap_at > e.ingested_at)
 ORDER BY client_mac, id`, associationSeedRows)
	if err != nil {
		return nil, fmt.Errorf("store: association seed: %w", err)
	}
	return scanAssociations(rows)
}
