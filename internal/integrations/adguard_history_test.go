package integrations

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAdGuardHistory answers /control/stats/config and /control/stats with
// the documented shapes (openapi/openapi.yaml: GetStatsConfigResponse, Stats)
// and records the paths requested and the statistics request's `recent`.
type fakeAdGuardHistory struct {
	config       string // "" answers 404, as servers before v0.107.27 do
	configStatus int    // non-zero answers /control/stats/config with this status instead
	stats        string
	date         string
	// now is the controller's clock; zero means the same instant as date.
	now time.Time
	// pause, when set, holds the /control/stats/config answer until it is
	// closed, after signalling arrived.
	pause, arrived chan struct{}

	mu     sync.Mutex
	paths  []string
	recent []string
}

func (f *fakeAdGuardHistory) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func (f *fakeAdGuardHistory) checker(t *testing.T) *AdGuardChecker {
	t.Helper()
	c := NewAdGuardChecker()
	c.now = func() time.Time {
		if !f.now.IsZero() {
			return f.now
		}
		if served, err := http.ParseTime(f.date); err == nil {
			return served
		}
		return historyDate
	}
	c.clientFactory = func(AdGuardConfig) *http.Client {
		return &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.Host != "dns.example.test" {
				t.Errorf("unsafe request: %s %s", r.Method, r.URL)
			}
			if user, password, ok := r.BasicAuth(); !ok || user != "reader" || password != "PASSWORD-SENTINEL" {
				t.Error("wrong authentication")
			}
			f.mu.Lock()
			f.paths = append(f.paths, r.URL.Path)
			if r.URL.Path == "/control/stats" {
				f.recent = append(f.recent, r.URL.Query().Get("recent"))
			}
			f.mu.Unlock()
			header := http.Header{}
			if f.date != "" {
				header.Set("Date", f.date)
			}
			reply := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
			}
			switch r.URL.Path {
			case "/control/stats/config":
				if f.pause != nil {
					close(f.arrived)
					select {
					case <-f.pause:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				if f.configStatus != 0 {
					return reply(f.configStatus, "refused")
				}
				if f.config == "" {
					return reply(http.StatusNotFound, "404 page not found")
				}
				return reply(http.StatusOK, f.config)
			case "/control/stats":
				return reply(http.StatusOK, f.stats)
			}
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			return reply(http.StatusNotFound, "")
		})}
	}
	return c
}

// 2026-11-24 14:20:00 UTC, so the hour in progress starts at 14:00.
var historyDate = time.Date(2026, 11, 24, 14, 20, 0, 0, time.UTC)

// series is a JSON array of n counts: zeros, then tail.
func series(n int, tail ...string) string {
	s := make([]string, n)
	for i := range s {
		s[i] = "0"
	}
	copy(s[n-len(tail):], tail)
	return "[" + strings.Join(s, ",") + "]"
}

func hourly(queries, blocked string) string {
	return `{"time_units":"hours","dns_queries":` + queries + `,"blocked_filtering":` + blocked + `}`
}

func TestAdGuardHistoryPlacesCompletedHoursByServerDate(t *testing.T) {
	f := &fakeAdGuardHistory{
		config: `{"enabled":true,"interval":604800000,"ignored":[],"ignored_enabled":false}`,
		stats: `{"time_units":"hours","num_dns_queries":66,"num_blocked_filtering":6,
"dns_queries":` + series(24, "10", "20", "36") + `,"blocked_filtering":` + series(24, "1", "2", "3") + `,
"top_queried_domains":[{"PRIVATE-DOMAIN.example":5}],"top_blocked_domains":[{"BLOCKED-DOMAIN.example":3}],
"top_clients":[{"192.168.1.23":9}]}`,
		date: historyDate.Format(http.TimeFormat),
	}
	read := f.checker(t).ReadHistory(context.Background(), aghConfig)
	if read.Outcome != HistoryOK || len(read.Hours) != 23 {
		t.Fatalf("read=%+v", read)
	}
	// The last unit is the hour in progress (14:00) and is dropped; the 23
	// before it end at 12:00 and 13:00.
	want := []AdGuardHour{
		{Hour: historyDate.Truncate(time.Hour).Add(-23 * time.Hour).Unix(), Queries: 0, Blocked: 0},
		{Hour: historyDate.Truncate(time.Hour).Add(-2 * time.Hour).Unix(), Queries: 10, Blocked: 1},
		{Hour: historyDate.Truncate(time.Hour).Add(-time.Hour).Unix(), Queries: 20, Blocked: 2},
	}
	for i, got := range []AdGuardHour{read.Hours[0], read.Hours[21], read.Hours[22]} {
		if got != want[i] {
			t.Fatalf("hour %d = %+v, want %+v", i, got, want[i])
		}
	}
	// The window is seven days, so the lookback asked for is 24 hours.
	if len(f.recent) != 1 || f.recent[0] != "86400000" {
		t.Fatalf("recent=%q, want 86400000", f.recent)
	}
}

func TestAdGuardHistoryAsksForNoMoreThanTheConfiguredWindow(t *testing.T) {
	date := historyDate.Format(http.TimeFormat)
	// A six-hour window: `recent` must not exceed statistics.interval.
	short := &fakeAdGuardHistory{config: `{"enabled":true,"interval":21600000,"ignored":[]}`,
		stats: hourly(series(6, "1", "2"), series(6)), date: date}
	if read := short.checker(t).ReadHistory(context.Background(), aghConfig); read.Outcome != HistoryOK || len(read.Hours) != 5 || short.recent[0] != "21600000" {
		t.Fatalf("six-hour window: read=%+v recent=%q", read, short.recent)
	}
	// No /control/stats/config (404, before v0.107.27): no `recent` at all,
	// and the series is the whole window, here the seven-day preset.
	old := &fakeAdGuardHistory{stats: hourly(series(168, "1", "2"), series(168)), date: date}
	if read := old.checker(t).ReadHistory(context.Background(), aghConfig); read.Outcome != HistoryOK || len(read.Hours) != 167 || old.recent[0] != "" {
		t.Fatalf("old server: read=%+v recent=%q", read, old.recent)
	}
	// A server from v0.107.27 to before v0.107.72 has the config but ignores
	// `recent`: asked for 24 hours of a seven-day window, it answers for all
	// 168. Only the last 24 are kept, the hour in progress dropped as always.
	ignoring := &fakeAdGuardHistory{config: `{"enabled":true,"interval":604800000,"ignored":[]}`,
		stats: hourly(series(168, "7", "1", "2"), series(168)), date: date}
	read := ignoring.checker(t).ReadHistory(context.Background(), aghConfig)
	if read.Outcome != HistoryOK || len(read.Hours) != 23 || read.Hours[22].Queries != 1 || read.Hours[21].Queries != 7 ||
		read.Hours[22].Hour != historyDate.Truncate(time.Hour).Add(-time.Hour).Unix() {
		t.Fatalf("server ignoring recent: read=%+v", read)
	}
}

func TestAdGuardHistoryStoresNothingItCannotPlaceOrTrust(t *testing.T) {
	enabled := `{"enabled":true,"interval":86400000,"ignored":[]}`
	hours := hourly(series(24, "5", "6"), series(24, "1", "1"))
	date := historyDate.Format(http.TimeFormat)
	hourStart := historyDate.Truncate(time.Hour)
	for name, tc := range map[string]struct {
		f    *fakeAdGuardHistory
		want string
		// asked is whether /control/stats may be requested at all.
		asked bool
	}{
		"statistics disabled": {&fakeAdGuardHistory{config: `{"enabled":false,"interval":86400000,"ignored":[]}`, stats: hours, date: date}, HistoryStatisticsOff, false},
		"zero window":         {&fakeAdGuardHistory{config: `{"enabled":true,"interval":0,"ignored":[]}`, stats: hours, date: date}, HistoryStatisticsOff, false},
		// Only a 404 means an old server; anything else is not taken as one.
		"config refused":            {&fakeAdGuardHistory{configStatus: http.StatusUnauthorized, stats: hours, date: date}, HistoryUnreachable, false},
		"config server error":       {&fakeAdGuardHistory{configStatus: http.StatusInternalServerError, stats: hours, date: date}, HistoryUnreachable, false},
		"config not JSON":           {&fakeAdGuardHistory{config: `<html>login</html>`, stats: hours, date: date}, HistoryInvalid, false},
		"config without interval":   {&fakeAdGuardHistory{config: `{"enabled":true,"ignored":[]}`, stats: hours, date: date}, HistoryInvalid, false},
		"config without enabled":    {&fakeAdGuardHistory{config: `{"interval":86400000,"ignored":[]}`, stats: hours, date: date}, HistoryInvalid, false},
		"per-day series":            {&fakeAdGuardHistory{stats: `{"time_units":"days","dns_queries":[5,6],"blocked_filtering":[1,1]}`, date: date}, HistoryDailyOnly, true},
		"no Date header":            {&fakeAdGuardHistory{config: enabled, stats: hours}, HistoryNoServerTime, true},
		"first seconds of an hour":  {&fakeAdGuardHistory{config: enabled, stats: hours, date: hourStart.Add(5 * time.Second).Format(http.TimeFormat)}, HistoryDeferred, true},
		"late in the first minute":  {&fakeAdGuardHistory{config: enabled, stats: hours, date: hourStart.Add(55 * time.Second).Format(http.TimeFormat)}, HistoryDeferred, true},
		"server clock a day ahead":  {&fakeAdGuardHistory{config: enabled, stats: hours, date: historyDate.Add(24 * time.Hour).Format(http.TimeFormat), now: historyDate}, HistoryClockSkew, true},
		"server clock 6 min behind": {&fakeAdGuardHistory{config: enabled, stats: hours, date: historyDate.Add(-6 * time.Minute).Format(http.TimeFormat), now: historyDate}, HistoryClockSkew, true},
		"only the hour in progress": {&fakeAdGuardHistory{config: `{"enabled":true,"interval":3600000,"ignored":[]}`, stats: hourly("[5]", "[1]"), date: date}, HistoryWindowTooShort, true},
		"blocked above queries":     {&fakeAdGuardHistory{config: enabled, stats: hourly(series(24, "5", "6"), series(24, "9", "1")), date: date}, HistoryInvalid, true},
		"negative count":            {&fakeAdGuardHistory{config: enabled, stats: hourly(series(24, "-5", "6"), series(24, "0", "1")), date: date}, HistoryInvalid, true},
		"null query count":          {&fakeAdGuardHistory{config: enabled, stats: hourly(series(24, "null", "6"), series(24, "0", "1")), date: date}, HistoryInvalid, true},
		"null blocked count":        {&fakeAdGuardHistory{config: enabled, stats: hourly(series(24, "5", "6"), series(24, "0", "null")), date: date}, HistoryInvalid, true},
		"lengths differ":            {&fakeAdGuardHistory{config: enabled, stats: hourly(series(24, "5", "6"), series(23, "1")), date: date}, HistoryInvalid, true},
		// A series of any length but the one asked for cannot be placed.
		"shorter than asked":    {&fakeAdGuardHistory{config: enabled, stats: hourly(series(2, "5", "6"), series(2, "1", "1")), date: date}, HistoryInvalid, true},
		"longer than asked":     {&fakeAdGuardHistory{config: enabled, stats: hourly(series(25, "5", "6"), series(25, "1", "1")), date: date}, HistoryInvalid, true},
		"old server, no preset": {&fakeAdGuardHistory{stats: hourly(series(30, "5", "6"), series(30, "1", "1")), date: date}, HistoryInvalid, true},
		// An empty series is no series: it must not reach the hour placement.
		"old server, empty series": {&fakeAdGuardHistory{stats: hourly("[]", "[]"), date: date}, HistoryInvalid, true},
		"empty series":             {&fakeAdGuardHistory{config: enabled, stats: hourly("[]", "[]"), date: date}, HistoryInvalid, true},
		// A whole window over seven days is never per hour, so it is not taken as one.
		"whole 30-day window per hour": {&fakeAdGuardHistory{config: `{"enabled":true,"interval":2592000000,"ignored":[]}`,
			stats: hourly(series(720, "5"), series(720, "1")), date: date}, HistoryInvalid, true},
		"series missing": {&fakeAdGuardHistory{config: enabled, stats: `{"time_units":"hours","num_dns_queries":11}`, date: date}, HistoryInvalid, true},
		"not JSON":       {&fakeAdGuardHistory{config: enabled, stats: `<html>login</html>`, date: date}, HistoryInvalid, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.f
			read := f.checker(t).ReadHistory(context.Background(), aghConfig)
			if read.Outcome != tc.want || len(read.Hours) != 0 {
				t.Fatalf("read=%+v, want outcome %s and no hours", read, tc.want)
			}
			if !tc.asked && len(f.recent) != 0 {
				t.Fatalf("asked for statistics after %s", name)
			}
		})
	}
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// A poll is due one interval after the last attempt, failed or not, and is
// never recorded against a schedule other than the one it started under. A
// deferred poll is tried again two minutes later, not a whole interval.
func TestAdGuardHistoryPollerHonoursTheScheduleAndItsRevision(t *testing.T) {
	now := historyDate
	last := now.Add(-30 * time.Minute).Unix()
	schedule := AdGuardHistorySchedule{Enabled: true, IntervalSeconds: 3600, Revision: 7, LastAttemptAt: &last, Config: &aghConfig}
	reads := 0
	outcome := HistoryUnreachable
	var recorded []int64
	p := &AdGuardHistoryPoller{
		Load: func(context.Context) (AdGuardHistorySchedule, error) { return schedule, nil },
		Read: func(context.Context, AdGuardConfig) AdGuardHistoryRead {
			reads++
			return AdGuardHistoryRead{Outcome: outcome}
		},
		Record: func(_ context.Context, revision, attemptedAt int64, read AdGuardHistoryRead) error {
			recorded = append(recorded, revision)
			schedule.LastAttemptAt, schedule.LastOutcome = &attemptedAt, read.Outcome
			return nil
		},
		Now: func() time.Time { return now },
	}
	if wait := p.step(context.Background(), quiet, time.Hour); reads != 0 || wait != 30*time.Minute {
		t.Fatalf("polled %d time(s) before due; wait=%s", reads, wait)
	}
	now = now.Add(30 * time.Minute)
	p.step(context.Background(), quiet, time.Hour)
	if reads != 1 || len(recorded) != 1 || recorded[0] != 7 {
		t.Fatalf("due poll: reads=%d recorded=%v", reads, recorded)
	}

	// An hourly schedule landing in the first seconds of the hour, again and
	// again: the deferral is retried two minutes later, outside the guard.
	outcome = HistoryDeferred
	now = now.Add(time.Hour)
	if wait := p.step(context.Background(), quiet, 6*time.Hour); reads != 2 || wait != HistoryDeferRetry {
		t.Fatalf("deferred poll: reads=%d wait=%s", reads, wait)
	}
	now = now.Add(time.Minute)
	if p.step(context.Background(), quiet, 6*time.Hour); reads != 2 {
		t.Fatal("retried a deferral before two minutes")
	}
	outcome = HistoryOK
	now = now.Add(time.Minute)
	if wait := p.step(context.Background(), quiet, 6*time.Hour); reads != 3 || wait != time.Hour {
		t.Fatalf("retry after a deferral: reads=%d wait=%s", reads, wait)
	}

	schedule.Enabled = false
	now = now.Add(24 * time.Hour)
	p.step(context.Background(), quiet, time.Hour)
	if reads != 3 {
		t.Fatal("polled while the schedule was off")
	}
	schedule.Enabled, schedule.Config = true, nil
	p.step(context.Background(), quiet, time.Hour)
	if reads != 3 {
		t.Fatal("polled with no connection saved")
	}
}

// Turning history off (or replacing or removing the connection) interrupts
// a poll in progress: no request starts after Interrupt returns and the poll
// records nothing, whether it was still waiting for a checker slot or was
// already between its two requests.
func TestAdGuardHistoryInterruptStopsAPollInProgress(t *testing.T) {
	date := historyDate.Format(http.TimeFormat)
	newPoller := func(c *AdGuardChecker, loaded chan<- struct{}) (*AdGuardHistoryPoller, *int) {
		recorded := 0
		return &AdGuardHistoryPoller{
			Load: func(context.Context) (AdGuardHistorySchedule, error) {
				if loaded != nil {
					close(loaded)
				}
				return AdGuardHistorySchedule{Enabled: true, IntervalSeconds: 3600, Revision: 1, Config: &aghConfig}, nil
			},
			Read:   c.ReadHistory,
			Record: func(context.Context, int64, int64, AdGuardHistoryRead) error { recorded++; return nil },
			Now:    func() time.Time { return historyDate },
		}, &recorded
	}

	t.Run("between the two requests", func(t *testing.T) {
		f := &fakeAdGuardHistory{config: `{"enabled":true,"interval":86400000,"ignored":[]}`,
			stats: `{"time_units":"hours","dns_queries":[5,6],"blocked_filtering":[1,1]}`, date: date,
			pause: make(chan struct{}), arrived: make(chan struct{})}
		p, recorded := newPoller(f.checker(t), nil)
		done := make(chan struct{})
		go func() { defer close(done); p.step(context.Background(), quiet, time.Hour) }()
		<-f.arrived
		p.Interrupt()
		close(f.pause)
		<-done
		if got := f.requested(); len(got) != 1 || got[0] != "/control/stats/config" || *recorded != 0 {
			t.Fatalf("requests after Interrupt=%v recorded=%d", got, *recorded)
		}
	})

	t.Run("waiting for a checker slot", func(t *testing.T) {
		f := &fakeAdGuardHistory{config: `{"enabled":true,"interval":86400000,"ignored":[]}`,
			stats: `{"time_units":"hours","dns_queries":[5,6],"blocked_filtering":[1,1]}`, date: date}
		c := f.checker(t)
		for range cap(c.slots) {
			c.slots <- struct{}{}
		}
		loaded := make(chan struct{})
		p, recorded := newPoller(c, loaded)
		done := make(chan struct{})
		go func() { defer close(done); p.step(context.Background(), quiet, time.Hour) }()
		<-loaded
		time.Sleep(20 * time.Millisecond) // into the slot wait
		p.Interrupt()
		<-done
		for range cap(c.slots) {
			<-c.slots
		}
		if got := f.requested(); len(got) != 0 || *recorded != 0 {
			t.Fatalf("requests after Interrupt=%v recorded=%d", got, *recorded)
		}
	})
}

// Interrupt returns only once the poll has stopped, and from then on the
// poll's network is shut: a connection it already holds writes nothing more,
// and one the transport finishes dialling afterwards (its dial context keeps
// the poll's values but not its cancellation) is closed before a byte is
// written.
func TestAdGuardHistoryInterruptShutsThePollsConnections(t *testing.T) {
	inRead, release := make(chan context.Context), make(chan struct{})
	var recorded atomic.Int32
	p := &AdGuardHistoryPoller{
		Load: func(context.Context) (AdGuardHistorySchedule, error) {
			return AdGuardHistorySchedule{Enabled: true, IntervalSeconds: 3600, Revision: 1, Config: &aghConfig}, nil
		},
		Read: func(ctx context.Context, _ AdGuardConfig) AdGuardHistoryRead {
			inRead <- ctx
			<-release // a read that does not watch ctx
			return AdGuardHistoryRead{Outcome: HistoryOK}
		},
		Record: func(context.Context, int64, int64, AdGuardHistoryRead) error { recorded.Add(1); return nil },
		Now:    func() time.Time { return historyDate },
	}
	go p.step(context.Background(), quiet, time.Hour)
	ctx := <-inRead

	held, peer := net.Pipe()
	defer peer.Close()
	early, err := gateConn(ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, peer) //nolint:errcheck
	if _, err := early.Write([]byte("GET")); err != nil {
		t.Fatalf("write before Interrupt: %v", err)
	}

	interrupted := make(chan struct{})
	go func() { defer close(interrupted); p.Interrupt() }()
	select {
	case <-interrupted:
		t.Fatal("Interrupt returned while the poll was still reading")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-interrupted

	if _, err := early.Write([]byte("GET")); !errors.Is(err, errRequestGateClosed) {
		t.Fatalf("write after Interrupt: %v", err)
	}
	late, latePeer := net.Pipe()
	if _, err := gateConn(context.WithoutCancel(ctx), late); !errors.Is(err, errRequestGateClosed) {
		t.Fatalf("dial finished after Interrupt: %v", err)
	}
	if _, err := latePeer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("late connection left open: %v", err)
	}
	if recorded.Load() != 0 {
		t.Fatal("an interrupted poll was recorded")
	}
}

// A write blocked on a peer that reads nothing does not hold up closing the
// gate: close shuts the socket under it, then returns once the write did.
func TestAdGuardHistoryGateClosesUnderABlockedWrite(t *testing.T) {
	gate := &requestGate{}
	conn, peer := net.Pipe() // unbuffered: a write blocks until the peer reads
	defer peer.Close()
	gated, err := gateConn(withRequestGate(context.Background(), gate), conn)
	if err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() { _, err := gated.Write([]byte("GET /control/stats")); wrote <- err }()
	time.Sleep(20 * time.Millisecond) // into the blocked write
	closed := make(chan struct{})
	go func() { defer close(closed); gate.close() }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("closing the gate waited on a blocked write")
	}
	select {
	case err := <-wrote:
		if err == nil {
			t.Fatal("the blocked write completed after the gate closed")
		}
	default:
		t.Fatal("close returned before the write in progress did")
	}
	if _, err := gated.Write([]byte("GET")); !errors.Is(err, errRequestGateClosed) {
		t.Fatalf("write after close: %v", err)
	}
}
