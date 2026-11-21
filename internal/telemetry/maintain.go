package telemetry

import (
	"context"
	"log/slog"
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

	// unwritten holds, per device, the windows of split records a failed
	// write dropped. The next write first stores each of them again without a
	// span (flush), so a later flush whose polls come after the dropped ones
	// cannot merge into the stored record as if no poll were missing between.
	unwritten map[lossyWindow]bool
}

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
// every completed window. The window still in progress stays in memory and is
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
	rows := m.flush(ctx, now)
	if final {
		m.Log.Info("final completed telemetry flush", "rows", len(rows))
		return
	}

	eventRows, err := m.Store.PruneEvents(ctx, now, m.Retention)
	if err != nil {
		m.Log.Error("could not prune events", "err", err)
	}
	if err := m.Store.FoldHourly(ctx, now); err != nil {
		m.Log.Error("could not fold hourly rollups", "err", err)
		return // pruning now would delete 5-minute rows that never got folded
	}
	retention := m.Retention
	retention.OpenWRTLogs = 0
	retention.MaxOpenWRTEvents = 0
	retention.MaxOpenWRTEventsPerDevice = 0
	retention.MaxEvents = 0
	retention.MaxAPITokenRequestEvents = 0
	res, err := m.Store.Prune(ctx, now, retention)
	if err != nil {
		m.Log.Error("could not prune telemetry", "err", err)
		return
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
	if res.FiveMinute+res.Hourly+res.Events+res.Topology+res.RadioScans > 0 {
		m.Log.Debug("pruned telemetry", "rollup_5m", res.FiveMinute,
			"rollup_1h", res.Hourly, "events", res.Events,
			"topology_intervals", res.Topology, "radio_scans", res.RadioScans)
	}
	if m.AfterTick != nil {
		m.AfterTick()
	}
}

func (m *Maintainer) flush(ctx context.Context, at time.Time) []Rollup {
	if m.Lifecycle != nil {
		m.Lifecycle.Lock()
		defer m.Lifecycle.Unlock()
	}
	rows := m.Samples.Flush(at)
	// A write that fails drops its rows: they are already drained from the
	// ring, and retrying them after a newer flush landed would read as a
	// replay of it. The windows whose split record it dropped are written
	// again first, with no span and no reading: a record without a span vouches
	// for no poll (store.WriteRollups never gives one back), so no Wi-Fi
	// quality is read from a window that lost a poll's failed split.
	batch := make([]store.RollupRow, 0, len(m.unwritten)+len(rows))
	for w := range m.unwritten {
		batch = append(batch, store.RollupRow{DeviceID: w.deviceID, Kind: string(KindPollRadioSplit), TS: w.start})
	}
	batch = append(batch, toStoreRows(rows)...)
	if len(batch) == 0 {
		return rows
	}
	if err := m.Store.WriteRollups(ctx, batch); err != nil {
		m.Log.Error("could not write telemetry rollups; this window is lost",
			"rows", len(rows), "err", err)
		if m.unwritten == nil {
			m.unwritten = map[lossyWindow]bool{}
		}
		for _, r := range rows {
			if r.Kind == KindPollRadioSplit && r.Key == "" {
				m.unwritten[lossyWindow{r.DeviceID, r.TS}] = true
			}
		}
		return rows
	}
	m.unwritten = nil
	return rows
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
			PollFirst: r.PollFirst, PollLast: r.PollLast,
		})
	}
	return out
}
