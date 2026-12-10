package integrations

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Outcomes of one AdGuard Home history poll (Phase 21, D32).
const (
	// HistoryOK: the completed hours of the per-hour series were read.
	HistoryOK = "ok"
	// HistoryUnreachable: the statistics request failed, was refused or was
	// not answered with 200.
	HistoryUnreachable = "unreachable"
	// HistoryInvalid: the answer was not the documented shape.
	HistoryInvalid = "invalid"
	// HistoryStatisticsOff: AdGuard Home reports its statistics disabled.
	HistoryStatisticsOff = "statistics_off"
	// HistoryDailyOnly: AdGuard Home answered with a per-day series, which it
	// does only when its window is over seven days and it ignored the
	// `recent` parameter (versions before v0.107.72). Days are not stored.
	HistoryDailyOnly = "daily_only"
	// HistoryNoServerTime: the answer carried no usable Date header, so the
	// hours could not be placed in time.
	HistoryNoServerTime = "no_server_time"
	// HistoryDeferred: AdGuard Home answered in the first minute of an hour,
	// when its series may still end at the previous hour. Nothing is stored;
	// the poller tries again two minutes later.
	HistoryDeferred = "deferred"
	// HistoryClockSkew: AdGuard Home's clock and the controller's differ by
	// more than HistoryMaxClockSkew, so its hours cannot be trusted to be
	// completed or placed. Nothing is stored.
	HistoryClockSkew = "clock_skew"
	// HistoryWindowTooShort: AdGuard Home's statistics window holds only the
	// hour in progress, so there is no completed hour to store.
	HistoryWindowTooShort = "window_too_short"
)

// HistoryMaxClockSkew is how far AdGuard Home's clock may be from the
// controller's before its hours are refused. The store refuses any hour that
// would not have been completed by the controller's clock plus this much.
const HistoryMaxClockSkew = 5 * time.Minute

// AdGuardHour is one completed hour of AdGuard Home's per-hour counts. Hour
// is the hour's start in unix seconds on AdGuard Home's clock.
type AdGuardHour struct {
	Hour    int64 `json:"hour"`
	Queries int64 `json:"queries"`
	Blocked int64 `json:"blocked"`
}

// AdGuardHistoryRead is one poll's result. Hours is empty unless Outcome is
// HistoryOK.
type AdGuardHistoryRead struct {
	Outcome string
	Hours   []AdGuardHour
}

// historyLookback is how far back a poll asks AdGuard Home to look. Every
// allowed poll interval is at most six hours, so each completed hour is read
// at least four times before it leaves this window.
const historyLookback = 24 * time.Hour

// historyBoundaryGuard: AdGuard Home starts a new hour's unit when its
// one-second flush loop sees the hour change (internal/stats/stats.go, flush
// and periodicFlush), and the series it answers with is anchored to that unit
// (loadUnits, curID = curr.id), not to the clock. Its HTTP Date header is
// written after the series was built. An answer dated this close after the
// hour may therefore still end at the previous hour. The loop gives no hard
// deadline: if the rollover is held up longer than this (the flush waits on
// the statistics locks and a bbolt write), the hours of that one poll are
// placed one hour late, and as first readings they stay so.
const historyBoundaryGuard = time.Minute

// HistoryDeferRetry is how soon the poller tries again after a deferred poll,
// rather than a whole interval later, so a punctual schedule cannot keep
// landing inside the guard.
const HistoryDeferRetry = 2 * time.Minute

// ReadHistory reads the completed hours of AdGuard Home's per-hour series of
// DNS queries and queries blocked by filtering rules. It reads GET
// /control/stats/config for the statistics window, then GET /control/stats
// with `recent` set to the smaller of that window and 24 hours. Only
// time_units, dns_queries and blocked_filtering are decoded: the top lists,
// which name clients and domains, are never read into memory beyond the
// bounded response body. No request starts once ctx is cancelled.
//
// The series carries no timestamps. AdGuard Home's units are whole hours
// since the Unix epoch on its own clock, oldest first, and the last is the
// hour in progress (internal/stats/unit.go, newUnitID and loadUnits). The
// answer's Date header places that last unit; the hour in progress is
// dropped, as its count is not final.
func (c *AdGuardChecker) ReadHistory(ctx context.Context, config AdGuardConfig) AdGuardHistoryRead {
	if err := config.Normalize(); err != nil {
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return AdGuardHistoryRead{Outcome: HistoryUnreachable}
	}
	if ctx.Err() != nil {
		return AdGuardHistoryRead{Outcome: HistoryUnreachable}
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	client := c.clientFactory(config)
	defer client.CloseIdleConnections()

	path := "/control/stats"
	// want is the series length AdGuard Home answers with: exactly the hours
	// asked for in `recent` (internal/stats/stats.go, loadUnits fills absent
	// hours). A server from v0.107.27 to before v0.107.72 has the config but
	// ignores `recent` and answers for its whole window, windowHours long; only
	// the last want of those are kept. A server without /control/stats/config
	// (want stays 0) answers for its whole window, which per hour is one of its
	// presets, one day or seven.
	want, windowHours := 0, 0
	var statsConfig struct {
		Enabled  *bool    `json:"enabled"`
		Interval *float64 `json:"interval"`
	}
	// Servers before v0.107.27 have no /control/stats/config and answer it
	// with 404; for them the statistics request goes without `recent` and
	// answers for the whole window, which is per hour up to seven days. Any
	// other failure is not taken as an old server.
	_, err := readAdGuardJSON(ctx, client, config, "/control/stats/config", &statsConfig)
	switch {
	case errors.Is(err, errAdGuardNotFound):
	case errors.Is(err, errAdGuardJSON):
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	case err != nil:
		return AdGuardHistoryRead{Outcome: HistoryUnreachable}
	default:
		// Both are required in GetStatsConfigResponse.
		if statsConfig.Enabled == nil || statsConfig.Interval == nil {
			return AdGuardHistoryRead{Outcome: HistoryInvalid}
		}
		if !*statsConfig.Enabled {
			return AdGuardHistoryRead{Outcome: HistoryStatisticsOff}
		}
		window := time.Duration(*statsConfig.Interval) * time.Millisecond
		if *statsConfig.Interval < 0 || *statsConfig.Interval > float64(10*366*24*time.Hour/time.Millisecond) {
			return AdGuardHistoryRead{Outcome: HistoryInvalid}
		}
		if window < time.Hour {
			return AdGuardHistoryRead{Outcome: HistoryStatisticsOff}
		}
		recent := min(window.Truncate(time.Hour), historyLookback)
		path += "?recent=" + strconv.FormatInt(recent.Milliseconds(), 10)
		want = int(recent / time.Hour)
		windowHours = int(window.Truncate(time.Hour) / time.Hour)
	}
	if ctx.Err() != nil {
		return AdGuardHistoryRead{Outcome: HistoryUnreachable}
	}
	// Elements are pointers so a JSON null, which would decode as zero, is
	// refused rather than stored as a quiet hour.
	var stats struct {
		TimeUnits        string    `json:"time_units"`
		DNSQueries       *[]*int64 `json:"dns_queries"`
		BlockedFiltering *[]*int64 `json:"blocked_filtering"`
	}
	date, err := readAdGuardJSON(ctx, client, config, path, &stats)
	if err != nil {
		if errors.Is(err, errAdGuardJSON) {
			return AdGuardHistoryRead{Outcome: HistoryInvalid}
		}
		return AdGuardHistoryRead{Outcome: HistoryUnreachable}
	}
	switch stats.TimeUnits {
	case "hours":
	case "days":
		return AdGuardHistoryRead{Outcome: HistoryDailyOnly}
	default:
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	}
	if stats.DNSQueries == nil || stats.BlockedFiltering == nil {
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	}
	queries, blocked := *stats.DNSQueries, *stats.BlockedFiltering
	// Any other length is not the series that was asked for: its hours could
	// not be placed. An empty series is never one of them.
	if len(blocked) != len(queries) {
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	}
	switch {
	case want > 0 && len(queries) == want:
	case want > 0 && windowHours > want && windowHours <= 7*24 && len(queries) == windowHours:
		// Asked for the last want hours, answered for the whole window: keep
		// the last want, the hour in progress last as always.
		queries, blocked = queries[len(queries)-want:], blocked[len(blocked)-want:]
	case want == 0 && (len(queries) == 24 || len(queries) == 7*24):
	default:
		return AdGuardHistoryRead{Outcome: HistoryInvalid}
	}
	for i := range queries {
		if queries[i] == nil || blocked[i] == nil {
			return AdGuardHistoryRead{Outcome: HistoryInvalid}
		}
		q, b := *queries[i], *blocked[i]
		if q < 0 || q > 1<<53-1 || b < 0 || b > q {
			return AdGuardHistoryRead{Outcome: HistoryInvalid}
		}
	}
	served, err := http.ParseTime(date)
	if err != nil || served.Unix() < 3600*int64(len(queries)) {
		return AdGuardHistoryRead{Outcome: HistoryNoServerTime}
	}
	if skew := served.Sub(c.clock()); skew > HistoryMaxClockSkew || skew < -HistoryMaxClockSkew {
		return AdGuardHistoryRead{Outcome: HistoryClockSkew}
	}
	at := served.Unix()
	if time.Duration(at%3600)*time.Second < historyBoundaryGuard {
		return AdGuardHistoryRead{Outcome: HistoryDeferred}
	}
	last := len(queries) - 1
	if last < 1 {
		return AdGuardHistoryRead{Outcome: HistoryWindowTooShort}
	}
	current := at - at%3600
	hours := make([]AdGuardHour, 0, last)
	for i := 0; i < last; i++ {
		hours = append(hours, AdGuardHour{Hour: current - int64(last-i)*3600, Queries: *queries[i], Blocked: *blocked[i]})
	}
	return AdGuardHistoryRead{Outcome: HistoryOK, Hours: hours}
}

// AdGuardHistorySchedule is what the poller needs to know before a poll.
type AdGuardHistorySchedule struct {
	Enabled         bool
	IntervalSeconds int64
	// Revision is handed back with the result so a poll that started under
	// a schedule or connection changed since stores nothing.
	Revision      int64
	LastAttemptAt *int64
	LastOutcome   string
	// Config is the saved connection, nil when none is saved.
	Config *AdGuardConfig
}

// AdGuardHistoryPoller polls AdGuard Home's statistics on the owner's
// schedule. It has no Fleet reference, so it cannot make a router call; it
// does nothing while the schedule is off or no connection is saved.
type AdGuardHistoryPoller struct {
	Load   func(context.Context) (AdGuardHistorySchedule, error)
	Read   func(context.Context, AdGuardConfig) AdGuardHistoryRead
	Record func(ctx context.Context, revision, attemptedAt int64, read AdGuardHistoryRead) error
	Now    func() time.Time
	Log    *slog.Logger
	// Idle is how long the poller waits before looking at the schedule again
	// while it is off or failed to load. Interrupt cuts the wait short.
	Idle time.Duration

	once sync.Once
	wake chan struct{}
	mu   sync.Mutex
	// active is the poll in progress, from before its schedule is loaded
	// until it is recorded; nil between polls.
	active *activePoll
}

// activePoll is what Interrupt needs to stop a poll and wait for it.
type activePoll struct {
	cancel context.CancelFunc
	gate   *requestGate
	done   chan struct{}
}

func (p *AdGuardHistoryPoller) wakeChan() chan struct{} {
	p.once.Do(func() { p.wake = make(chan struct{}, 1) })
	return p.wake
}

// Interrupt stops the poll in progress, if any, waits until it has stopped,
// and makes the poller look at the schedule again. The API calls it after
// the schedule or the connection changed and before it answers. When it
// returns, the poll's connections write nothing more (its gate is closed,
// after any write in progress finished; a connection still being dialled is
// closed unused), no further request of it starts, and it records nothing.
// A poll registers itself before it loads the schedule, so a poll that
// starts later loads the change.
func (p *AdGuardHistoryPoller) Interrupt() {
	p.mu.Lock()
	active := p.active
	p.mu.Unlock()
	if active != nil {
		active.cancel()
		active.gate.close()
		<-active.done
	}
	select {
	case p.wakeChan() <- struct{}{}:
	default:
	}
}

func (p *AdGuardHistoryPoller) begin(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	active := &activePoll{cancel: cancel, gate: &requestGate{}, done: make(chan struct{})}
	p.mu.Lock()
	p.active = active
	p.mu.Unlock()
	return withRequestGate(ctx, active.gate), func() {
		// The gate closes before the poll is unregistered: an Interrupt that
		// finds no poll finds one whose connections write nothing more.
		cancel()
		active.gate.close()
		p.mu.Lock()
		p.active = nil
		p.mu.Unlock()
		close(active.done)
	}
}

// requestGate is one poll's barrier on the network. Every connection the
// poll dials passes it; once closed, no connection of the poll writes
// another byte, and close waits for a write in progress to finish.
type requestGate struct {
	mu     sync.Mutex // guards closed and conns
	closed atomic.Bool
	conns  []net.Conn
	// writing is held for the length of each write, so close can wait for
	// one in progress after it has closed the sockets under it.
	writing sync.Mutex
}

var errRequestGateClosed = errors.New("the history poll was stopped")

type requestGateKey struct{}

func withRequestGate(ctx context.Context, gate *requestGate) context.Context {
	return context.WithValue(ctx, requestGateKey{}, gate)
}

// gateConn passes a dialled connection through the request's gate, if it has
// one. The transport dials with a context that keeps the request's values
// but not its cancellation, so a dial can finish after the poll was stopped:
// the gate closes such a connection before anything is written on it.
func gateConn(ctx context.Context, conn net.Conn) (net.Conn, error) {
	gate, _ := ctx.Value(requestGateKey{}).(*requestGate)
	if gate == nil {
		return conn, nil
	}
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.closed.Load() {
		conn.Close()
		return nil, errRequestGateClosed
	}
	gate.conns = append(gate.conns, conn)
	return &gatedConn{Conn: conn, gate: gate}, nil
}

// close shuts the gate: no write starts after it, the poll's sockets are
// closed (which ends a write blocked on a full send buffer), and it returns
// once a write in progress has returned.
func (g *requestGate) close() {
	g.mu.Lock()
	conns := g.conns
	g.conns = nil
	g.closed.Store(true)
	g.mu.Unlock()
	for _, conn := range conns {
		conn.Close()
	}
	// Every caller waits, not only the first: a second close must not return
	// while the first is still waiting on a write.
	g.writing.Lock()
	defer g.writing.Unlock()
}

// gatedConn writes only while its gate is open.
type gatedConn struct {
	net.Conn
	gate *requestGate
}

func (c *gatedConn) Write(b []byte) (int, error) {
	c.gate.writing.Lock()
	defer c.gate.writing.Unlock()
	if c.gate.closed.Load() {
		return 0, errRequestGateClosed
	}
	return c.Conn.Write(b)
}

func (p *AdGuardHistoryPoller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Run polls until ctx is cancelled.
func (p *AdGuardHistoryPoller) Run(ctx context.Context) {
	wake := p.wakeChan()
	idle := p.Idle
	if idle <= 0 {
		idle = time.Minute
	}
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	for {
		wait := p.step(ctx, log, idle)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// step polls when a poll is due and returns how long to wait before the next
// look at the schedule.
func (p *AdGuardHistoryPoller) step(parent context.Context, log *slog.Logger, idle time.Duration) time.Duration {
	ctx, done := p.begin(parent)
	defer done()
	schedule, err := p.Load(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("could not read the AdGuard Home history schedule", "err", err)
		}
		return idle
	}
	if !schedule.Enabled || schedule.Config == nil || schedule.IntervalSeconds <= 0 {
		return idle
	}
	full := time.Duration(schedule.IntervalSeconds) * time.Second
	interval := full
	if schedule.LastOutcome == HistoryDeferred {
		interval = min(full, HistoryDeferRetry)
	}
	now := p.now()
	if schedule.LastAttemptAt != nil {
		due := time.Unix(*schedule.LastAttemptAt, 0).Add(interval)
		// A due time more than one interval ahead means the clock moved
		// back since the last attempt; poll rather than wait it out.
		if now.Before(due) && due.Sub(now) <= interval {
			return min(due.Sub(now), idle)
		}
	}
	if ctx.Err() != nil {
		return idle
	}
	read := p.Read(ctx, *schedule.Config)
	if ctx.Err() != nil {
		return idle
	}
	next := full
	if read.Outcome == HistoryDeferred {
		next = min(full, HistoryDeferRetry)
	}
	if err := p.Record(ctx, schedule.Revision, now.Unix(), read); err != nil {
		// The attempt time was not stored, so the schedule would read as due
		// at once: wait the interval here instead of polling again each idle
		// look. A changed schedule interrupts the wait.
		log.Info("AdGuard Home history poll not recorded", "err", err)
		return next
	}
	if read.Outcome != HistoryOK {
		log.Info("AdGuard Home history poll stored nothing", "outcome", read.Outcome)
	}
	return min(next, idle)
}
