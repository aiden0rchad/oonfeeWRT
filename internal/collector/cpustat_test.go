package collector

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func statText(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func mustParse(t *testing.T, data string) cpuSample {
	t.Helper()
	s, err := parseProcStat(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return s
}

func TestCPUShareIsBusyOverTotalBetweenTwoReadings(t *testing.T) {
	// user nice system idle iowait irq softirq steal guest guest_nice
	first := mustParse(t, statText(
		"cpu  1000 0 500 8000 500 0 0 0 300 0",
		"cpu0 600 0 300 3600 300 0 0 0 300 0",
		"cpu1 400 0 200 4400 200 0 0 0 0 0",
		"intr 1 2 3"))
	// cpu0: +300 busy (200 user, 100 softirq), +100 idle, +0 iowait -> 75 %.
	// cpu1: +50 busy, +350 idle, +100 iowait -> 10 %. guest moved by 200 on
	// cpu0 and must not count twice (the kernel already has it in user).
	second := mustParse(t, statText(
		"cpu  1250 0 500 8450 600 0 100 0 500 0",
		"cpu0 800 0 300 3700 300 0 100 0 500 0",
		"cpu1 450 0 200 4750 300 0 0 0 0 0"))
	at := time.Unix(1_000, 0)
	prev := &cpuBaseline{sample: first, at: at, uptime: 500, bootID: bootA, maxGap: 2 * time.Minute}
	got := compareCPU(prev, second, at.Add(60*time.Second), 560, bootA)
	if got.State != CPUMeasured || got.Interval != time.Minute {
		t.Fatalf("reading = %+v, want measured over a minute", got)
	}
	// all: +350 busy, +550 idle+iowait -> 350/900.
	if want := 350.0 * 100 / 900; math.Abs(got.Total-want) > 1e-9 {
		t.Fatalf("total = %v, want %v", got.Total, want)
	}
	if len(got.Cores) != 2 || !got.Cores[0].Known || !got.Cores[1].Known ||
		math.Abs(got.Cores[0].Pct-75) > 1e-9 || math.Abs(got.Cores[1].Pct-10) > 1e-9 {
		t.Fatalf("cores = %+v, want cpu0 75 %% and cpu1 10 %%", got.Cores)
	}
}

func TestCPUFirstSampleRestartWrapAndGapGiveNoFigure(t *testing.T) {
	base := mustParse(t, statText("cpu  1000 0 500 8000 500 0 0 0 0 0", "cpu0 1000 0 500 8000 500 0 0 0 0 0"))
	later := mustParse(t, statText("cpu  1100 0 550 8300 520 0 0 0 0 0", "cpu0 1100 0 550 8300 520 0 0 0 0 0"))
	backwards := mustParse(t, statText("cpu  10 0 5 80 5 0 0 0 0 0", "cpu0 10 0 5 80 5 0 0 0 0 0"))
	at := time.Unix(1_000, 0)
	prev := &cpuBaseline{sample: base, at: at, uptime: 5_000, bootID: bootA, maxGap: 2 * time.Minute}
	for _, tc := range []struct {
		name   string
		prev   *cpuBaseline
		cur    cpuSample
		after  time.Duration
		uptime int64
		reason string
	}{
		{"first reading", nil, later, time.Minute, 5_060, "first one"},
		{"router restarted", prev, later, time.Minute, 40, "restarted"},
		{"counters went backwards with no restart", prev, backwards, time.Minute, 5_060, "backwards"},
		{"reading after a gap", prev, later, 3 * time.Minute, 5_180, "too old"},
		{"no time passed on the counters", prev, base, time.Minute, 5_060, "did not move"},
		{"one field went back while another went forward", prev,
			mustParse(t, statText("cpu  900 0 900 8300 520 0 0 0 0 0")), time.Minute, 5_060, "backwards"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compareCPU(tc.prev, tc.cur, at.Add(tc.after), tc.uptime, bootA)
			if got.State != CPUSettling || got.Total != 0 || got.Cores != nil || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("reading = %+v, want settling because %q", got, tc.reason)
			}
		})
	}
}

// iowait may step back on NO_HZ kernels (proc(5)). That is not a reset: the
// interval is measured, with the step counted as no iowait.
func TestCPUIowaitSteppingBackIsMeasuredNotAReset(t *testing.T) {
	base := mustParse(t, statText("cpu  1000 0 0 8000 500 0 0 0 0 0"))
	later := mustParse(t, statText("cpu  1100 0 0 8300 480 0 0 0 0 0"))
	at := time.Unix(1_000, 0)
	got := compareCPU(&cpuBaseline{sample: base, at: at, uptime: 5_000, bootID: bootA, maxGap: 2 * time.Minute}, later, at.Add(time.Minute), 5_060, bootA)
	if got.State != CPUMeasured || math.Abs(got.Total-25) > 1e-9 {
		t.Fatalf("reading = %+v, want measured 100/(100+300) = 25 %%", got)
	}
}

const (
	bootA = "01234567-89ab-cdef-0123-456789abcdef"
	bootB = "fedcba98-7654-3210-fedc-ba9876543210"
)

// A reboot the uptime test cannot see: uptimes of 5 s and then 58 s a minute
// apart, with the new boot's counters already past the old ones. The kernel
// boot ID gives it away; the same boot ID with the same numbers is measured.
func TestCPURebootHiddenFromUptimeIsCaughtByBootID(t *testing.T) {
	before := mustParse(t, statText("cpu  100 0 0 400 0 0 0 0 0 0"))
	after := mustParse(t, statText("cpu  1000 0 0 4800 0 0 0 0 0 0"))
	at := time.Unix(1_700_000_005, 0)
	prev := &cpuBaseline{sample: before, at: at, uptime: 5, bootID: bootA, maxGap: 2 * time.Minute}
	if got := compareCPU(prev, after, at.Add(time.Minute), 58, bootB); got.State != CPUSettling || !strings.Contains(got.Reason, "restarted") {
		t.Fatalf("reading = %+v, want settling because the router restarted", got)
	}
	if got := compareCPU(prev, after, at.Add(time.Minute), 65, bootA); got.State != CPUMeasured {
		t.Fatalf("reading = %+v, want measured", got)
	}
}

func TestCPUCoreTheLastReadingDidNotListIsUnknownNotZero(t *testing.T) {
	one := mustParse(t, statText("cpu  100 0 0 900 0 0 0 0 0 0", "cpu0 100 0 0 900 0 0 0 0 0 0"))
	two := mustParse(t, statText("cpu  200 0 0 1800 0 0 0 0 0 0", "cpu0 150 0 0 950 0 0 0 0 0 0", "cpu1 50 0 0 850 0 0 0 0 0 0"))
	at := time.Unix(1_000, 0)
	got := compareCPU(&cpuBaseline{sample: one, at: at, uptime: 100, bootID: bootA, maxGap: time.Hour}, two, at.Add(time.Minute), 160, bootA)
	if got.State != CPUMeasured || len(got.Cores) != 2 || !got.Cores[0].Known || got.Cores[1].Known || got.Cores[1].Name != "cpu1" {
		t.Fatalf("reading = %+v, want cpu1 unknown", got)
	}
}

func TestParseProcStatRefusesWhatIsNotCPUCounters(t *testing.T) {
	for name, data := range map[string]string{
		"no summary line":  statText("cpu0 1 2 3 4"),
		"too few counters": statText("cpu  1 2 3"),
		"not a number":     statText("cpu  1 2 x 4"),
		"odd cpu line":     statText("cpu  1 2 3 4", "cpufreq 1 2 3 4"),
	} {
		if _, err := parseProcStat(data); err == nil {
			t.Errorf("%s: parsed, want an error", name)
		}
	}
}

// Parse errors reach logs and the device detail; they carry no router bytes,
// and a core name is at most "cpu" and five unpadded digits.
func TestParseProcStatErrorsCarryNoRouterText(t *testing.T) {
	for _, data := range []string{
		statText("cpu  1 2 3 4", "cpu<b>INJECT</b> 1 2 3 4"),
		statText("cpu  1 2 <b>INJECT</b> 4"),
		statText("cpu  1 2 3 4", "cpu"+strings.Repeat("0", 4000)+"1 1 2 3 4"),
		statText("cpu  1 2 3 4", "cpu01 1 2 3 4"),
	} {
		_, err := parseProcStat(data)
		if err == nil || strings.Contains(err.Error(), "INJECT") || len(err.Error()) > 120 {
			t.Errorf("error = %.200v, want a short one without the router's text", err)
		}
	}
}

func setProcstat(t *testing.T, args map[string]any) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer admin.Close()
	if err := admin.Call(ctx, "__test", "set_procstat", args, nil); err != nil {
		t.Fatalf("set_procstat %v: %v", args, err)
	}
}

// cpuPoller polls the mock on the real clock: the mock's uptime and CPU
// counters advance with wall time, so a fake clock would read as a restart.
func cpuPoller(t *testing.T) (*poller, func() Snapshot) {
	t.Helper()
	t.Cleanup(func() {
		setProcstat(t, map[string]any{"defaults": true, "mode": "present"})
	})
	now := time.Now()
	p := &poller{
		c:      New(newRecorder(), Options{Log: quiet()}),
		target: Target{DeviceID: 1},
		meshAt: now, logAt: now, netAt: now, boardAt: now,
	}
	client, err := mockConnect(t)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p, func() Snapshot {
		t.Helper()
		before := client.Requests()
		snap := p.poll(context.Background(), client, p.target, Baseline, nil, nil)
		if snap.Err != nil {
			t.Fatalf("poll failed: %v", snap.Err)
		}
		if n := client.Requests() - before; n != 1 {
			t.Fatalf("poll made %d requests, want the one batch", n)
		}
		return snap
	}
}

func TestCPUReadRidesThePollBatchAndMeasuresEveryCore(t *testing.T) {
	setProcstat(t, map[string]any{"mode": "present", "cores": 4, "busy": []float64{0.1, 0.2, 0.4, 0.8}})
	_, poll := cpuPoller(t)
	first := poll()
	if first.CPU.State != CPUSettling {
		t.Fatalf("first poll = %+v, want settling", first.CPU)
	}
	time.Sleep(1100 * time.Millisecond)
	second := poll()
	total, ok := second.CPU.Measured()
	if !ok || len(second.CPU.Cores) != 4 {
		t.Fatalf("second poll = %+v, want measured on four cores", second.CPU)
	}
	// The mock's shares wander by at most a few points around their bases.
	for i, want := range []float64{10, 20, 40, 80} {
		if c := second.CPU.Cores[i]; !c.Known || math.Abs(c.Pct-want) > 8 {
			t.Errorf("%s = %+v, want about %v %%", c.Name, c, want)
		}
	}
	if math.Abs(total-37.5) > 8 {
		t.Errorf("total = %v, want about 37.5 %%", total)
	}
}

func TestCPUAfterARestartOrAFailedPollSettlesAgain(t *testing.T) {
	p, poll := cpuPoller(t)
	poll()
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUMeasured {
		t.Fatalf("baseline = %+v", s.CPU)
	}
	setProcstat(t, map[string]any{"reboot": true})
	if s := poll(); s.CPU.State != CPUSettling || !strings.Contains(s.CPU.Reason, "restarted") {
		t.Fatalf("after a restart = %+v, want settling", s.CPU)
	}
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUMeasured {
		t.Fatalf("poll after the restart = %+v, want measured", s.CPU)
	}
	setProcstat(t, map[string]any{"wrap": true})
	if s := poll(); s.CPU.State != CPUSettling || !strings.Contains(s.CPU.Reason, "backwards") {
		t.Fatalf("after a counter reset = %+v, want settling", s.CPU)
	}
	time.Sleep(1100 * time.Millisecond)
	poll()
	p.fail(context.Background(), Snapshot{Err: context.DeadlineExceeded})
	if s := poll(); s.CPU.State != CPUSettling {
		t.Fatalf("after a failed poll = %+v, want settling", s.CPU)
	}
}

func TestCPUDeniedOrMissingReadIsUnavailableNeverZero(t *testing.T) {
	for _, tc := range []struct {
		mode, reason string
		held         bool
	}{
		{"denied", "access list", true},
		{"missing", "no /proc/stat", true},
		{"garbage", "did not read as CPU counters", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			setProcstat(t, map[string]any{"mode": tc.mode})
			p, poll := cpuPoller(t)
			s := poll()
			if s.CPU.State != CPUUnavailable || s.CPU.Total != 0 || !strings.Contains(s.CPU.Reason, tc.reason) {
				t.Fatalf("reading = %+v, want unavailable because %q", s.CPU, tc.reason)
			}
			found := false
			for _, d := range s.Degraded {
				found = found || d.Object == "file" && d.Method == "read"
			}
			if !found {
				t.Fatalf("degradations %+v do not name the refused read", s.Degraded)
			}
			// A permanent refusal is not asked again every poll, and the
			// reading keeps saying why until the read is due again.
			again := poll()
			if again.cpuAsked == tc.held || again.CPU.State != CPUUnavailable || again.CPU.Reason != s.CPU.Reason {
				t.Fatalf("next poll asked=%v reading=%+v, want asked=%v and the same reason", again.cpuAsked, again.CPU, !tc.held)
			}
			if tc.held {
				// An acknowledged access refresh asks again at once.
				p.c.pollers[1] = p
				setProcstat(t, map[string]any{"mode": "present"})
				if !p.c.RefreshAccess(1) {
					t.Fatal("RefreshAccess found no poller")
				}
				if s := poll(); !s.cpuAsked || s.CPU.State != CPUSettling {
					t.Fatalf("after an access refresh = asked %v %+v, want a fresh first reading", s.cpuAsked, s.CPU)
				}
			}
		})
	}
}

// A target replaced by Add, or a poll in flight across that replacement, is
// not compared with the old router's reading; a quiesced (skipped) full poll
// breaks the chain too.
func TestCPUBaselineDoesNotSurviveReplacementOrASkippedPoll(t *testing.T) {
	p, poll := cpuPoller(t)
	p.target.MAC, p.target.ConnectionKey = "aa:bb:cc:00:00:01", "k1"
	p.c.pollers[1] = p
	poll()
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUMeasured {
		t.Fatalf("baseline = %+v", s.CPU)
	}
	p.c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:02", ConnectionKey: "k2"})
	if s := poll(); s.CPU.State != CPUSettling {
		t.Fatalf("after a replacement = %+v, want settling", s.CPU)
	}
	// In flight: the cycle started before the replacement.
	time.Sleep(1100 * time.Millisecond)
	p.mu.Lock()
	p.cpuCycleGen = p.cpuGen
	p.mu.Unlock()
	p.c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:03", ConnectionKey: "k3"})
	if s := poll(); s.CPU.State != CPUSettling || !strings.Contains(s.CPU.Reason, "connection changed") {
		t.Fatalf("poll in flight across a replacement = %+v, want settling", s.CPU)
	}
	p.mu.Lock()
	p.cpuCycleGen = p.cpuGen
	p.mu.Unlock()
	poll()
	p.mu.Lock()
	p.quiesce = 1
	p.mu.Unlock()
	p.tick(context.Background())
	p.mu.Lock()
	p.quiesce = 0
	p.mu.Unlock()
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUSettling {
		t.Fatalf("after a skipped full poll = %+v, want settling", s.CPU)
	}
}

// While focused the next full poll is due within the focused interval, so a
// reading further off than that allows is a gap, not the next poll.
func TestCPUGapFollowsTheFocusedCadence(t *testing.T) {
	p, _ := cpuPoller(t)
	p.c.opts.Focused, p.c.opts.Baseline, p.c.opts.MaxInterval = 10*time.Second, time.Minute, 10*time.Minute
	p.focus = 1
	at := time.Unix(1_000, 0)
	// Also right after recovering from failures: the backoff this success
	// clears is not the cadence the next poll keeps.
	for _, fails := range []int{0, 2} {
		p.mu.Lock()
		p.cpuPrev, p.fails = nil, fails
		p.mu.Unlock()
		first := mustParse(t, statText("cpu  100 0 0 900 0 0 0 0 0 0"))
		p.settleCPU(&Snapshot{At: at, Uptime: 500, cpuSample: &first, cpuBootBefore: bootA, cpuBootAfter: bootA})
		later := mustParse(t, statText("cpu  200 0 0 4000 0 0 0 0 0 0"))
		s := Snapshot{At: at.Add(45 * time.Second), Uptime: 545, cpuSample: &later, cpuBootBefore: bootA, cpuBootAfter: bootA}
		p.settleCPU(&s)
		if s.CPU.State != CPUSettling || !strings.Contains(s.CPU.Reason, "too old") {
			t.Fatalf("fails=%d: 45 s after a focused poll = %+v, want settling", fails, s.CPU)
		}
	}
}

// Without the kernel boot ID a restart cannot be ruled out: no figure, shown
// as unavailable rather than a "next poll" that would never come, and the
// reason says what would fix it. The figure returns with the boot ID.
func TestCPUWithoutABootIDGivesNoFigure(t *testing.T) {
	setProcstat(t, map[string]any{"boot_id": false})
	t.Cleanup(func() { setProcstat(t, map[string]any{"boot_id": true}) })
	_, poll := cpuPoller(t)
	poll()
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUUnavailable || !strings.Contains(s.CPU.Reason, "boot ID") {
		t.Fatalf("reading = %+v, want unavailable because the boot ID is missing", s.CPU)
	}
	setProcstat(t, map[string]any{"boot_id": true})
	poll()
	time.Sleep(1100 * time.Millisecond)
	if s := poll(); s.CPU.State != CPUMeasured {
		t.Fatalf("with the boot ID back = %+v, want measured", s.CPU)
	}
}

// A restart between the boot ID read before /proc/stat and the one after it
// (a batch split across chunks) yields no figure and no baseline.
func TestCPUBootIDChangingAcrossTheReadGivesNoFigure(t *testing.T) {
	p, _ := cpuPoller(t)
	at := time.Unix(1_700_000_000, 0)
	const bootB = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	first := mustParse(t, statText("cpu  100 0 0 900 0 0 0 0 0 0"))
	p.settleCPU(&Snapshot{At: at, Uptime: 500, cpuSample: &first, cpuBootBefore: bootA, cpuBootAfter: bootA})
	later := mustParse(t, statText("cpu  200 0 0 4000 0 0 0 0 0 0"))
	s := Snapshot{At: at.Add(60 * time.Second), Uptime: 560, cpuSample: &later, cpuBootBefore: bootA, cpuBootAfter: bootB}
	p.settleCPU(&s)
	if s.CPU.State != CPUSettling || !strings.Contains(s.CPU.Reason, "restarted during this poll") {
		t.Fatalf("reading = %+v, want settling", s.CPU)
	}
	if p.cpuPrev != nil {
		t.Fatal("a reading straddling a restart became the baseline")
	}
}

// A session opened to a target that Add replaced while the dial was in
// flight is closed, not cached: later polls must not talk to the old router.
func TestDialAcrossATargetReplacementIsNotCached(t *testing.T) {
	p, _ := cpuPoller(t)
	p.c.pollers[1] = p
	connect := mockConnect(t)
	entered, release := make(chan struct{}), make(chan struct{})
	old := Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:01", ConnectionKey: "k1",
		Connect: func(ctx context.Context) (*ubus.Client, error) {
			close(entered)
			<-release
			return connect(ctx)
		}}
	p.target = old
	done := make(chan error, 1)
	go func() {
		_, err := p.dial(context.Background(), old, p.cpuGen)
		done <- err
	}()
	<-entered
	p.c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:02", ConnectionKey: "k2", Connect: connect})
	close(release)
	if err := <-done; !errors.Is(err, errTargetReplaced) {
		t.Fatalf("dial = %v, want errTargetReplaced", err)
	}
	p.mu.Lock()
	cached := p.client
	p.mu.Unlock()
	if cached != nil {
		t.Fatal("the old target's session was cached")
	}
}

// A target copied before Add replaced it is refused at dial even when a
// session to the old router is already cached.
func TestDialWithAReplacedGenerationIsRefused(t *testing.T) {
	p, _ := cpuPoller(t)
	p.c.pollers[1] = p
	connect := mockConnect(t)
	old := Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:01", ConnectionKey: "k1", Connect: connect}
	p.target = old
	gen := p.cpuGen
	if _, err := p.dial(context.Background(), old, gen); err != nil {
		t.Fatal(err)
	}
	p.c.Add(Target{DeviceID: 1, MAC: "aa:bb:cc:00:00:02", ConnectionKey: "k2", Connect: connect})
	if _, err := p.dial(context.Background(), old, gen); !errors.Is(err, errTargetReplaced) {
		t.Fatalf("dial = %v, want errTargetReplaced", err)
	}
}
