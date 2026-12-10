package telemetry

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// Maintainer runs the five-minute tick: drain the ring, fold, prune.
//
// One goroutine, one transaction per tick. The ordering inside a tick is not
// arbitrary — flush before fold so the newest window can be folded, fold before
// prune so nothing is deleted at 5-minute resolution before it exists at hourly.
type Maintainer struct {
	Store     *store.DB
	Samples   *Store
	Retention store.Retention
	Interval  time.Duration
	Log       *slog.Logger

	// ClientTTL is how long a client is remembered after it was last seen.
	// Zero uses DefaultClientTTL.
	ClientTTL time.Duration

	// AfterTick runs at the end of every cycle. The daemon uses it to expire
	// idle API sessions and lapsed login lockouts — housekeeping that wants the
	// same cadence and does not deserve a timer of its own.
	AfterTick func()

	// Now is injectable so tests do not have to wait five minutes.
	Now func() time.Time

	// Lifecycle serialises the sample-drain/database-write pair with inventory
	// deletion and its in-memory purge. Without one lock around both halves, a
	// drained row can cross an un-adoption boundary and meet a reused device ID.
	Lifecycle sync.Locker

	// pending holds, oldest first, the flushes whose write failed. Each later
	// flush writes them again ahead of its own rows, in the same transaction,
	// so rows reach the database in the order they were drained: a retried
	// poll can never arrive after a later one for its window (which
	// store.WriteRollups would take for a replay of a flush it has counted).
	// Guarded by Lifecycle, like the drain.
	pending []unwrittenFlush
}

// unwrittenFlush is one drained flush still waiting for a successful write.
type unwrittenFlush struct {
	rows     []store.RollupRow
	failures int
}

// MaxWriteAttempts is how many failed writes a drained flush outlives before
// it is dropped: an hour of five-minute ticks. A database that refuses writes
// for longer loses its oldest readings rather than holding them without
// bound, and a flush that can never be written (one bad row) holds the newer
// ones back for at most that long. A dropped flush loses whole polls, every
// row of each (a flush drains a poll whole), which reads as polls that never
// ran: no stored record is left vouching for a poll whose rows are missing.
const MaxWriteAttempts = 12

// NewMaintainer wires one up with the shipped retention policy.
func NewMaintainer(db *store.DB, samples *Store, log *slog.Logger) *Maintainer {
	if log == nil {
		log = slog.Default()
	}
	return &Maintainer{
		Store: db, Samples: samples,
		Retention: store.DefaultRetention(),
		Interval:  DefaultWindow,
		Log:       log,
		Now:       time.Now,
	}
}

// Run ticks until the context is cancelled, then performs one final flush of
// every completed window, plus the poll outcomes of the window in progress
// (Store.FlushAtExit). The rest of that window stays in memory and is
// discarded with the process: persisting it under the canonical bucket key
// would let the next process overwrite it with a different partial aggregate.
func (m *Maintainer) Run(ctx context.Context) {
	t := time.NewTicker(m.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// A cancelled context cannot be used to write, so the final flush
			// gets its own bounded one.
			fctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			m.tick(fctx, true)
			cancel()
			return
		case <-t.C:
			m.tick(ctx, false)
		}
	}
}

// Tick runs one maintenance cycle. Exported for the daemon's shutdown path and
// for tests.
func (m *Maintainer) Tick(ctx context.Context) { m.tick(ctx, false) }

func (m *Maintainer) tick(ctx context.Context, final bool) {
	now := m.now()
	rows := m.flush(ctx, now, final)
	if final {
		if lost := m.pendingRows(); lost > 0 {
			m.Log.Error("telemetry rollups that could not be written are lost with the process", "rows", lost)
		}
		m.Log.Info("final completed telemetry flush", "rows", len(rows))
		return
	}

	eventRows, err := m.Store.PruneEvents(ctx, now, m.Retention)
	if err != nil {
		m.Log.Error("could not prune events", "err", err)
	}
	// Rows still waiting to be written do not hold the fold or pruning back:
	// WriteRollups folds a late row's hour again as it lands, and drops one
	// whose hour was pruned meanwhile.
	retention := m.Retention
	retention.OpenWRTLogs = 0
	retention.MaxOpenWRTEvents = 0
	retention.MaxOpenWRTEventsPerDevice = 0
	retention.MaxEvents = 0
	retention.MaxAPITokenRequestEvents = 0
	retention.MaxMCPCallEvents = 0
	// PruneEvents above already applied the association bounds.
	retention.AssociationEvents = 0
	retention.MaxAssociationEvents = 0
	if err := m.Store.FoldHourly(ctx, now); err != nil {
		m.Log.Error("could not fold hourly rollups", "err", err)
		// Pruning 5-minute rows now would delete ones that never got folded;
		// the rest of retention does not depend on the fold.
		retention.FiveMinute = 0
	}
	res, err := m.Store.Prune(ctx, now, retention)
	if err != nil {
		m.Log.Error("could not prune telemetry", "err", err)
	}
	res.Events = eventRows
	// Clients age out on their own schedule. Randomised MACs mean one phone can
	// produce a new "client" per SSID per reconnect, so the table grows without
	// this even on a small network.
	if n, err := m.Store.PruneClients(ctx, now.Add(-m.ClientRetention())); err != nil {
		m.Log.Error("could not prune clients", "err", err)
	} else if n > 0 {
		m.Log.Debug("forgot inactive clients", "count", n)
	}
	if res.FiveMinute+res.Hourly+res.Events+res.Topology+res.RadioScans+res.AdGuardHistory > 0 {
		m.Log.Debug("pruned telemetry", "rollup_5m", res.FiveMinute,
			"rollup_1h", res.Hourly, "events", res.Events,
			"topology_intervals", res.Topology, "radio_scans", res.RadioScans,
			"adguard_history_hours", res.AdGuardHistory)
	}
	if m.AfterTick != nil {
		m.AfterTick()
	}
}

func (m *Maintainer) flush(ctx context.Context, at time.Time, final bool) []Rollup {
	if m.Lifecycle != nil {
		m.Lifecycle.Lock()
		defer m.Lifecycle.Unlock()
	}
	var rows []Rollup
	if final {
		rows = m.Samples.FlushAtExit(at)
	} else {
		rows = m.Samples.Flush(at)
	}
	if len(rows) > 0 {
		m.pending = append(m.pending, unwrittenFlush{rows: toStoreRows(rows)})
	}
	if len(m.pending) == 0 {
		return rows
	}
	batch := m.pending[0].rows
	if len(m.pending) > 1 {
		batch = make([]store.RollupRow, 0, m.pendingRowsLocked())
		for _, f := range m.pending {
			batch = append(batch, f.rows...)
		}
	}
	err := m.Store.WriteRollups(ctx, batch)
	if err == nil {
		m.pending = nil
		return rows
	}
	dropped, lost := 0, 0
	for i := range m.pending {
		m.pending[i].failures++
		if m.pending[i].failures >= MaxWriteAttempts && i == dropped {
			dropped++
			lost += len(m.pending[i].rows)
		}
	}
	m.pending = slices.Delete(m.pending, 0, dropped)
	m.Log.Error("could not write telemetry rollups; they are kept and written again first at the next tick",
		"rows", len(batch)-lost, "flushes", len(m.pending), "err", err)
	if lost > 0 {
		m.Log.Error("telemetry rollups that failed every write attempt are dropped",
			"rows", lost, "attempts", MaxWriteAttempts)
	}
	return rows
}

// ForgetDevice drops a removed device's rows from the flushes waiting to be
// written. Device IDs are reusable: a retry after the ID went to another
// router would give it the removed one's history. The caller holds
// Lifecycle across the inventory deletion, as the drain does.
func (m *Maintainer) ForgetDevice(deviceID int64) {
	for i := range m.pending {
		m.pending[i].rows = slices.DeleteFunc(m.pending[i].rows,
			func(r store.RollupRow) bool { return r.DeviceID == deviceID })
	}
	m.pending = slices.DeleteFunc(m.pending, func(f unwrittenFlush) bool { return len(f.rows) == 0 })
}

// pendingRows counts the rows still waiting to be written.
func (m *Maintainer) pendingRows() int {
	if m.Lifecycle != nil {
		m.Lifecycle.Lock()
		defer m.Lifecycle.Unlock()
	}
	return m.pendingRowsLocked()
}

func (m *Maintainer) pendingRowsLocked() int {
	n := 0
	for _, f := range m.pending {
		n += len(f.rows)
	}
	return n
}

// DefaultClientTTL keeps a client for 30 days after it was last seen, which is
// long enough to recognise a laptop returning from a holiday and short enough
// that randomised MACs do not accumulate forever.
const DefaultClientTTL = store.DefaultClientTTL

// ClientRetention is how long an unseen client is kept.
func (m *Maintainer) ClientRetention() time.Duration {
	if m.ClientTTL > 0 {
		return m.ClientTTL
	}
	return DefaultClientTTL
}

func (m *Maintainer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func toStoreRows(rows []Rollup) []store.RollupRow {
	out := make([]store.RollupRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, store.RollupRow{
			DeviceID: r.DeviceID, Kind: string(r.Kind), Key: r.Key,
			TS: r.TS, Avg: r.Avg, Min: r.Min, Max: r.Max, Cnt: r.Cnt,
			PollFirst: r.PollFirst, PollLast: r.PollLast, RunStart: r.RunStart,
		})
	}
	return out
}
