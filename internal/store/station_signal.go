package store

import (
	"context"
	"errors"
	"fmt"
)

// StationSignal is the newest stored five-minute reading of one client by one
// access point: what iwinfo's assoclist on that AP reported, on the focused
// poll tier, while the client was associated to it.
type StationSignal struct {
	DeviceID int64
	MAC      string // the series key: lower-case MAC, as the poll writes it
	TS       int64  // bucket start of the newest reading, Unix milliseconds
	AvgDBm   float64
	// Buckets is how many five-minute buckets in the window hold a reading.
	Buckets int
}

// LatestStationSignals returns, for every (access point, client) series of
// kind in [from, to) (Unix ms), its newest five-minute bucket and how many
// buckets it has, computed in SQLite so a fleet's day of readings is never
// loaded to answer "who heard whom, last". A pair with no row was not
// reported by that AP in the window, which is unknown, not weak.
func (db *DB) LatestStationSignals(ctx context.Context, kind string, from, to int64) ([]StationSignal, error) {
	if from <= 0 || to <= from {
		return nil, errors.New("store: station signal range requires 0 < from < to")
	}
	// SQLite returns the bare columns of the row that holds MAX(ts) for each
	// group, so avg is the newest bucket's (documented SQLite behaviour for a
	// single min() or max() aggregate).
	rows, err := db.sql.QueryContext(ctx, `SELECT s.device_id, s.key, MAX(r.ts), r.avg, COUNT(*)
 FROM rollup_5m r JOIN series s ON s.id=r.series_id
 WHERE s.kind=? AND r.ts >= ? AND r.ts < ?
 GROUP BY r.series_id
 ORDER BY s.key, s.device_id`, kind, from/1000, to/1000)
	if err != nil {
		return nil, fmt.Errorf("store: query station signals: %w", err)
	}
	defer rows.Close()
	out := []StationSignal{}
	for rows.Next() {
		var s StationSignal
		var tsSeconds int64
		if err := rows.Scan(&s.DeviceID, &s.MAC, &tsSeconds, &s.AvgDBm, &s.Buckets); err != nil {
			return nil, err
		}
		s.TS = tsSeconds * 1000
		out = append(out, s)
	}
	return out, rows.Err()
}
