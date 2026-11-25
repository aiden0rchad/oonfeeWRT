package speedtest

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"
)

type memoryRepo struct {
	mu               sync.Mutex
	job              *Job
	createMaxHistory int
	finishMaxHistory int
	finished         chan struct{}
}

func (r *memoryRepo) CreateSpeedTest(_ context.Context, job Job, maxHistory int) (Job, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.job = &job
	r.createMaxHistory = maxHistory
	return job, nil
}

func (r *memoryRepo) SpeedTest(context.Context, string) (*Job, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.job == nil {
		return nil, ErrNotFound
	}
	job := *r.job
	return &job, nil
}

func (r *memoryRepo) SpeedTests(context.Context, int) ([]Job, error) { return nil, nil }

func (r *memoryRepo) ActiveSpeedTest(context.Context) (*Job, error) {
	return r.SpeedTest(context.Background(), "")
}

func (r *memoryRepo) LatestComparableSpeedTest(context.Context) (*Job, error) {
	return r.SpeedTest(context.Background(), "")
}

func (r *memoryRepo) StartSpeedTest(_ context.Context, _ string, at int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.job.State, r.job.Phase, r.job.StartedAt = "running", "idle-latency", &at
	return nil
}

func (r *memoryRepo) UpdateSpeedTestProgress(context.Context, string, Progress) error { return nil }
func (r *memoryRepo) RequestSpeedTestCancel(context.Context, string) error            { return nil }

func (r *memoryRepo) FinishSpeedTest(_ context.Context, _, state string, _ Measurement,
	detail string, at int64, maxHistory int) error {
	r.mu.Lock()
	r.job.State, r.job.FinishedAt = state, &at
	r.finishMaxHistory = maxHistory
	if detail != "" {
		r.job.Error = &detail
	}
	r.mu.Unlock()
	close(r.finished)
	return nil
}

type instantRunner struct{ descriptor Descriptor }

func (r instantRunner) Descriptor() Descriptor { return r.descriptor }
func (instantRunner) Run(context.Context, func(Progress)) (Measurement, error) {
	return Measurement{}, nil
}

func TestManagerCloseWithZeroTimeoutReportsIdle(t *testing.T) {
	manager := New(nil, nil, nil, nil)
	if !manager.Close(0) {
		t.Fatal("idle manager reported undrained with a zero timeout")
	}
}

// The share of the plan is a whole percentage rounded down, bounded to
// [0, MaxPlanPercent], never a percent short through binary rounding and
// never lifted onto a threshold it missed by a hair.
// ui/src/lib/speedtest.test.ts pins the same cases for planShare, so every
// screen prints the number the below-plan rule compares.
func TestPlanPercentIsABoundedWholePercentage(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		measured, contracted float64
		want                 int
	}{
		{0, 500, 0},
		{399.95, 500, 79}, // 79.99 % is below 80
		{400, 500, 80},
		{500, 500, 100},
		{0.29, 1, 29}, // 0.29 × 100 is 28.999… in binary
		{0.57, 1, 57}, // 56.999…
		{4999.95, 500, 999},
		{5000, 500, MaxPlanPercent},
		{1e9, 0.001, MaxPlanPercent},
		{79.9999999995, 100, 79}, // a genuine near-miss stays below 80
		{0.7999999999995, 1, 79},
		{1.1, 1.1, 100},
		{0.3, 0.1, 300},
		{333.3, 1000, 33},
	} {
		if got, ok := PlanPercent(f(c.measured), f(c.contracted)); !ok || got != c.want {
			t.Errorf("%v of %v: %d %v, want %d", c.measured, c.contracted, got, ok, c.want)
		}
	}
	// At every legal threshold T, a share exactly T is T and a hair under it is below T.
	for threshold := 1; threshold <= 100; threshold++ {
		at := float64(threshold)
		under := math.Nextafter(at, 0)
		if got, _ := PlanPercent(f(at), f(100)); got != threshold {
			t.Errorf("%v of 100: %d", at, got)
		}
		if got, _ := PlanPercent(f(under), f(100)); got != threshold-1 {
			t.Errorf("%v of 100: %d, want %d", under, got, threshold-1)
		}
	}
	for _, c := range []struct{ measured, contracted *float64 }{
		{nil, f(500)}, {f(400), nil},
		{f(math.NaN()), f(500)}, {f(math.Inf(1)), f(500)}, {f(-1), f(500)},
		{f(400), f(0)}, {f(400), f(-500)}, {f(400), f(math.NaN())}, {f(400), f(math.Inf(1))},
	} {
		if got, ok := PlanPercent(c.measured, c.contracted); ok {
			t.Errorf("%v of %v compared: %d", c.measured, c.contracted, got)
		}
	}
}

// A clock stepped back lifts the start to the creation time, but the finish
// is handed to the store as the clock read it: the store keeps that as the
// measured finish, so a test is never aged from a time it did not end at.
func TestManagerClampsTheStartAndReportsTheMeasuredFinish(t *testing.T) {
	d := Descriptor{Provider: "test", Method: "controller-http-single-stream-v1",
		Provenance: "controller-host", Endpoint: "http://127.0.0.1",
		DownloadEndpoint: "http://127.0.0.1/down", UploadEndpoint: "http://127.0.0.1/up",
		EstimatedBytes: 2, MaxDuration: time.Second}
	repo := &memoryRepo{finished: make(chan struct{})}
	manager := New(repo, instantRunner{descriptor: d}, nil, nil)
	times := []int64{1_000, 1, 2}
	manager.now = func() time.Time {
		at := times[0]
		times = times[1:]
		return time.UnixMilli(at)
	}
	job, err := manager.Start(context.Background(), true, d.PlanID(), 1, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if job.StartedAt == nil || job.CreatedAt != 1_000 || *job.StartedAt != job.CreatedAt {
		t.Fatalf("started job=%+v", job)
	}
	select {
	case <-repo.finished:
	case <-time.After(time.Second):
		t.Fatal("job did not finish")
	}
	stored, err := repo.SpeedTest(context.Background(), job.ID)
	if err != nil || stored.FinishedAt == nil || *stored.FinishedAt != 2 {
		t.Fatalf("finished job=%+v err=%v", stored, err)
	}
	if repo.createMaxHistory != MaxHistory || repo.finishMaxHistory != MaxHistory {
		t.Fatalf("retention create=%d finish=%d, want %d", repo.createMaxHistory, repo.finishMaxHistory, MaxHistory)
	}
	if !manager.Close(time.Second) {
		t.Fatal("manager did not drain")
	}
}

// The disclosure's read of the setting, the runner it describes, and a
// provider change all run under the one selection lock, so a change can
// never fall between the provider line and the plan a Run is checked against.
func TestDescribeAndExclusiveHoldTheSelectionLock(t *testing.T) {
	manager := New(&memoryRepo{}, nil, nil, nil)
	held := func(where string) {
		t.Helper()
		if manager.selectMu.TryLock() {
			manager.selectMu.Unlock()
			t.Errorf("%s ran without the selection lock", where)
		}
	}
	manager.Runners = func(context.Context) (Runner, error) {
		held("choosing the runner")
		return instantRunner{descriptor: Descriptor{Provider: "test"}}, nil
	}
	if d, err := manager.Describe(context.Background(), func() { held("reading the setting") }); err != nil || d.Provider != "test" {
		t.Fatalf("describe=%+v err=%v", d, err)
	}
	if err := manager.Exclusive(func() error { held("the provider change"); return nil }); err != nil {
		t.Fatal(err)
	}
	if !manager.selectMu.TryLock() {
		t.Fatal("the selection lock is still held afterwards")
	}
	manager.selectMu.Unlock()
}
