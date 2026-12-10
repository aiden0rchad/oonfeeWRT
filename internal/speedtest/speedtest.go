// Package speedtest runs explicit, bounded tests from the controller host.
// It has no router or fleet dependency by design.
package speedtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strconv"
	"sync"
	"time"
)

const (
	// MaxHistory is the number of terminal results retained in the controller
	// store (owner decision D21). It was three until the speed trend was built;
	// a trend over weeks needs the results, so the cap was raised on purpose.
	MaxHistory = 500
	// MaxListLimit is the most results one list request returns: all of them.
	MaxListLimit = MaxHistory
	// MaxContractedMbps bounds a contracted rate: 100 Gbit/s.
	MaxContractedMbps = 100_000
)

var (
	ErrActive      = errors.New("a speed test is already active")
	ErrNotFound    = errors.New("speed test not found")
	ErrTerminal    = errors.New("speed test is already finished")
	ErrPlanChanged = errors.New("speed test plan changed; refresh the plan and run again")
)

// CancelledByOperator is the error of a test an operator cancelled. Once the
// store has accepted the cancellation it is the outcome, even when the runner
// finished first.
const CancelledByOperator = "cancelled by operator"

type Descriptor struct {
	Provider         string        `json:"provider"`
	Method           string        `json:"method"`
	Provenance       string        `json:"provenance"`
	Endpoint         string        `json:"endpoint"`
	DownloadEndpoint string        `json:"download_endpoint"`
	UploadEndpoint   string        `json:"upload_endpoint"`
	EstimatedBytes   int64         `json:"estimated_bytes"`
	MaxDuration      time.Duration `json:"-"`
}

func (d Descriptor) PlanID() string {
	encoded, _ := json.Marshal(struct {
		Provider, Method, Provenance, Endpoint, DownloadEndpoint, UploadEndpoint string
		EstimatedBytes, MaxDurationNanoseconds                                   int64
	}{d.Provider, d.Method, d.Provenance, d.Endpoint, d.DownloadEndpoint, d.UploadEndpoint,
		d.EstimatedBytes, int64(d.MaxDuration)})
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type Measurement struct {
	DownloadMbps    *float64
	UploadMbps      *float64
	IdleLatencyMS   *float64
	IdleJitterMS    *float64
	LoadedLatencyMS *float64
	LoadedJitterMS  *float64
	BytesDownloaded int64
	BytesUploaded   int64
}

type Progress struct {
	Phase           string
	Percent         int
	BytesDownloaded int64
	BytesUploaded   int64
}

type Job struct {
	ID              string `json:"id"`
	State           string `json:"state"`
	Phase           string `json:"phase"`
	ProgressPercent int    `json:"progress_percent"`
	Provider        string `json:"provider"`
	Method          string `json:"method"`
	Provenance      string `json:"provenance"`
	Endpoint        string `json:"endpoint"`
	EstimatedBytes  int64  `json:"estimated_bytes"`
	PlanID          string `json:"plan_id"`
	ActorAdminID    int64  `json:"-"`
	ActorUsername   string `json:"-"`
	CreatedAt       int64  `json:"created_at"`
	StartedAt       *int64 `json:"started_at"`
	// FinishedAt is never earlier than CreatedAt (a schema rule), so a clock
	// stepped back during a test lifts it to the creation time.
	// MeasuredFinishedAt is the finish as the controller clock read it, never
	// moved: it is the time shown and the time the below-plan alert ages, so
	// a test that ran before a clock correction never looks newer than it is.
	FinishedAt         *int64   `json:"finished_at"`
	MeasuredFinishedAt *int64   `json:"measured_finished_at"`
	DownloadMbps       *float64 `json:"download_mbps"`
	UploadMbps         *float64 `json:"upload_mbps"`
	IdleLatencyMS      *float64 `json:"idle_latency_ms"`
	IdleJitterMS       *float64 `json:"idle_jitter_ms"`
	LoadedLatencyMS    *float64 `json:"loaded_latency_ms"`
	LoadedJitterMS     *float64 `json:"loaded_jitter_ms"`
	BytesDownloaded    int64    `json:"bytes_downloaded"`
	BytesUploaded      int64    `json:"bytes_uploaded"`
	Error              *string  `json:"error"`
	// The contracted plan in force when the test was created, so each result is
	// read against what was paid for then, not against a later plan. Nil where
	// no rate was set.
	ContractedDownloadMbps *float64 `json:"contracted_download_mbps"`
	ContractedUploadMbps   *float64 `json:"contracted_upload_mbps"`
	// ContractedPlanRevision is the plan's UpdatedAt at creation; zero where no
	// rate was set. Evidence for the below-plan alert requires it to equal the
	// plan in force, so a plan changed and changed back never revives a result;
	// the Dashboard compares it with the plan's UpdatedAt to say so.
	ContractedPlanRevision int64 `json:"contracted_plan_revision"`
	// Sequence orders attempts by creation, unaffected by the clock; the
	// below-plan alert uses it to tell one test's evidence from another's.
	Sequence int64 `json:"-"`
}

// ContractedPlan is the owner's internet plan: the download and upload rates
// paid for, in Mbit/s. Either may be unset. It is controller data only; it is
// never rendered to a router.
type ContractedPlan struct {
	DownloadMbps *float64 `json:"download_mbps"`
	UploadMbps   *float64 `json:"upload_mbps"`
	// UpdatedAt is unix milliseconds; zero means the plan was never set.
	UpdatedAt int64  `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

// Validate accepts an unset rate or one in (0, MaxContractedMbps].
func (p ContractedPlan) Validate() error {
	for _, rate := range []struct {
		name  string
		value *float64
	}{{"download_mbps", p.DownloadMbps}, {"upload_mbps", p.UploadMbps}} {
		if rate.value == nil {
			continue
		}
		v := *rate.value
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > MaxContractedMbps {
			return fmt.Errorf("%s must be empty or greater than 0 and at most %d", rate.name, MaxContractedMbps)
		}
	}
	return nil
}

// SameRates reports whether two plans hold the same download and upload rates.
func SameRates(aDown, aUp, bDown, bUp *float64) bool {
	same := func(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	return same(aDown, bDown) && same(aUp, bUp)
}

// MaxPlanPercent bounds a measured share of the plan. A result ten times the
// plan says only that the plan is set wrong; the bound keeps a tiny plan rate
// (any rate above zero is accepted) from producing an infinite share, which
// the below-plan rule could never compare.
const MaxPlanPercent = 1000

// PlanPercent is a measured rate as a whole percentage of a contracted one,
// rounded down and bounded to [0, MaxPlanPercent]. Rounded down, a share
// short of a whole percent never reads as it, so for a whole-number threshold
// T the rounded share is below T exactly when the measured share is: 79.99 %
// is 79 and below 80, 80.0 % is 80 and not. Each rate is taken as the
// shortest decimal that names its float64, the number the API received and
// the UI prints, and the quotient is computed exactly in rationals: binary
// rounding never costs a percent (0.29 of 1 is 29, not 28.999…), and no
// tolerance lifts a genuine near-miss onto the threshold (79.9999999995 of
// 100 is 79). False when either rate is missing or not a usable number.
func PlanPercent(measured, contracted *float64) (int, bool) {
	if measured == nil || contracted == nil {
		return 0, false
	}
	m, c := *measured, *contracted
	if math.IsNaN(m) || math.IsInf(m, 0) || m < 0 || math.IsNaN(c) || math.IsInf(c, 0) || c <= 0 {
		return 0, false
	}
	share := new(big.Rat).Quo(new(big.Rat).Mul(decimalRat(m), big.NewRat(100, 1)), decimalRat(c))
	whole := new(big.Int).Quo(share.Num(), share.Denom())
	if whole.Cmp(big.NewInt(MaxPlanPercent)) >= 0 {
		return MaxPlanPercent, true
	}
	return int(whole.Int64()), true
}

// decimalRat is v as the shortest decimal that round-trips to it.
func decimalRat(v float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'e', -1, 64))
	return r
}

type Repository interface {
	// CreateSpeedTest returns the job as stored, with the plan snapshot and
	// sequence the creating transaction gave it.
	CreateSpeedTest(context.Context, Job, int) (Job, error)
	SpeedTest(context.Context, string) (*Job, error)
	SpeedTests(context.Context, int) ([]Job, error)
	// LatestComparableSpeedTest is the newest completed attempt by attempt
	// order whose provider ComparesWithPlan, nil when there is none.
	LatestComparableSpeedTest(context.Context) (*Job, error)
	ActiveSpeedTest(context.Context) (*Job, error)
	StartSpeedTest(context.Context, string, int64) error
	UpdateSpeedTestProgress(context.Context, string, Progress) error
	RequestSpeedTestCancel(context.Context, string) error
	FinishSpeedTest(context.Context, string, string, Measurement, string, int64, int) error
}

type Runner interface {
	Descriptor() Descriptor
	Run(context.Context, func(Progress)) (Measurement, error)
}

type AuditFunc func(context.Context, string, string, Job) error

type Manager struct {
	repo   Repository
	runner Runner
	audit  AuditFunc
	log    *slog.Logger
	now    func() time.Time
	// Serialize, when set, runs each write that changes the attempt order or
	// which attempt is the latest completed: creating a test and recording
	// its outcome. The API sets it to the alert manager's Exclusive, so
	// neither can commit between a below-plan evaluation reading its evidence
	// and saving what it decided. Set it before the first Start.
	Serialize func(func() error) error
	// Runners, when set, chooses the runner each test runs on and each
	// disclosure describes: the API reads the owner's provider setting here.
	// Without it every test uses the runner New was given. Set it before the
	// first Start.
	Runners func(context.Context) (Runner, error)

	// selectMu orders choosing a runner against Exclusive's writes.
	selectMu sync.Mutex

	mu            sync.Mutex
	cancels       map[string]context.CancelFunc
	cancelReasons map[string]string
	closing       bool
	running       int
	wg            sync.WaitGroup
}

func New(repo Repository, runner Runner, audit AuditFunc, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{repo: repo, runner: runner, audit: audit, log: log,
		now: time.Now, cancels: make(map[string]context.CancelFunc),
		cancelReasons: make(map[string]string)}
}

// Describe calls read, then chooses the runner a test started now would run
// on and returns what it would disclose, both under the lock a provider
// change is written under (Exclusive), so whatever read saw and the
// descriptor are about the same setting.
func (m *Manager) Describe(ctx context.Context, read func()) (Descriptor, error) {
	m.selectMu.Lock()
	defer m.selectMu.Unlock()
	read()
	runner, err := m.currentRunner(ctx)
	if err != nil {
		return Descriptor{}, err
	}
	return runner.Descriptor(), nil
}

// Exclusive runs change, a write of what Runners reads, so that no test is
// started between the write and the next read: a start already past its plan
// check finishes creating its test first, and a later start is checked against
// the runner the write chose.
func (m *Manager) Exclusive(change func() error) error {
	m.selectMu.Lock()
	defer m.selectMu.Unlock()
	return change()
}

func (m *Manager) currentRunner(ctx context.Context) (Runner, error) {
	if m.Runners == nil {
		return m.runner, nil
	}
	return m.Runners(ctx)
}

func (m *Manager) Start(ctx context.Context, acknowledged bool, reviewedPlanID string,
	actorID int64, username string) (*Job, error) {
	return m.start(ctx, acknowledged, reviewedPlanID, actorID, username, nil)
}

// StartWithCompletion transfers complete to the manager only on success. The
// callback runs after terminal persistence, audit and in-memory cleanup.
func (m *Manager) StartWithCompletion(ctx context.Context, acknowledged bool, reviewedPlanID string,
	actorID int64, username string, complete func()) (*Job, error) {
	return m.start(ctx, acknowledged, reviewedPlanID, actorID, username, complete)
}

func (m *Manager) start(ctx context.Context, acknowledged bool, reviewedPlanID string,
	actorID int64, username string, complete func()) (*Job, error) {
	if !acknowledged {
		return nil, errors.New("data-use acknowledgement is required")
	}
	// The runner is chosen, checked against the reviewed plan and handed to
	// the test under one lock, so a provider change cannot slip between them.
	m.selectMu.Lock()
	defer m.selectMu.Unlock()
	runner, err := m.currentRunner(ctx)
	if err != nil {
		return nil, fmt.Errorf("speed test provider is unavailable: %w", err)
	}
	d := runner.Descriptor()
	if d.Provider == "" || d.Method == "" || d.Provenance != "controller-host" ||
		d.Endpoint == "" || d.DownloadEndpoint == "" || d.UploadEndpoint == "" ||
		d.EstimatedBytes <= 0 || d.MaxDuration <= 0 {
		return nil, errors.New("speed test runner has an invalid descriptor")
	}
	planID := d.PlanID()
	if reviewedPlanID != planID {
		return nil, ErrPlanChanged
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil, errors.New("speed test service is shutting down")
	}
	id, err := newID()
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	job := Job{ID: id, State: "queued", Phase: "queued", Provider: d.Provider,
		Method: d.Method, Provenance: d.Provenance, Endpoint: d.Endpoint,
		EstimatedBytes: d.EstimatedBytes, PlanID: planID, ActorAdminID: actorID,
		ActorUsername: username, CreatedAt: m.now().UnixMilli()}
	// The store snapshots the plan in force in the creating transaction and
	// gives the test its place in the attempt order; the response carries what
	// was stored, as every later read does.
	var stored Job
	err = m.serialize(func() (err error) {
		stored, err = m.repo.CreateSpeedTest(ctx, job, MaxHistory)
		return err
	})
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	job = stored
	runCtx, cancel := context.WithTimeout(context.Background(), d.MaxDuration)
	m.cancels[id] = cancel
	started := atLeast(m.now().UnixMilli(), job.CreatedAt)
	if err := m.repo.StartSpeedTest(ctx, id, started); err != nil {
		cancel()
		delete(m.cancels, id)
		m.mu.Unlock()
		if finishErr := m.serialize(func() error {
			return m.repo.FinishSpeedTest(context.Background(), id, "failed", Measurement{},
				"could not begin speed test: "+err.Error(), m.now().UnixMilli(), MaxHistory)
		}); finishErr == nil {
			m.emitOutcome(id)
		}
		return nil, err
	}
	job.State, job.Phase, job.ProgressPercent = "running", "idle-latency", 1
	job.StartedAt = &started
	m.running++
	m.wg.Add(1)
	m.mu.Unlock()

	m.emitBackground("speedtest.start", "info", job)
	go m.run(runCtx, runner, job, complete)
	return &job, nil
}

func (m *Manager) run(ctx context.Context, runner Runner, job Job, complete func()) {
	defer func() {
		m.mu.Lock()
		m.running--
		m.mu.Unlock()
		m.wg.Done()
	}()
	if complete != nil {
		defer complete()
	}
	defer func() {
		m.mu.Lock()
		delete(m.cancels, job.ID)
		delete(m.cancelReasons, job.ID)
		m.mu.Unlock()
	}()
	result, err := runner.Run(ctx, func(p Progress) {
		if p.Percent < 0 {
			p.Percent = 0
		} else if p.Percent > 99 {
			p.Percent = 99
		}
		if updateErr := m.repo.UpdateSpeedTestProgress(context.Background(), job.ID, p); updateErr != nil &&
			!errors.Is(updateErr, ErrTerminal) {
			m.log.Warn("could not persist speed-test progress", "job", job.ID, "err", updateErr)
		}
	})
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if ctx.Err() != nil {
		m.mu.Lock()
		reason := m.cancelReasons[job.ID]
		m.mu.Unlock()
		if reason != "" {
			err = errors.New(reason)
		}
	}
	m.finish(job, result, err)
}

func (m *Manager) finish(job Job, result Measurement, runErr error) {
	state, detail := "completed", ""
	if runErr != nil {
		state, detail = "failed", runErr.Error()
	}
	// The clock as read: the store keeps it as the measured finish and lifts
	// only the schema's finished_at to the creation time if the clock stepped
	// back during the test.
	if err := m.serialize(func() error {
		return m.repo.FinishSpeedTest(context.Background(), job.ID, state, result, detail,
			m.now().UnixMilli(), MaxHistory)
	}); err != nil {
		m.log.Error("could not persist speed-test outcome", "job", job.ID, "err", err)
		return
	}
	m.emitOutcome(job.ID)
}

func (m *Manager) serialize(fn func() error) error {
	if m.Serialize == nil {
		return fn()
	}
	return m.Serialize(fn)
}

// emitOutcome audits a test's committed outcome. The store decides it: a
// cancellation it accepted wins over a runner that finished or failed
// meanwhile, so the event is read back rather than assumed.
func (m *Manager) emitOutcome(id string) {
	stored, err := m.repo.SpeedTest(context.Background(), id)
	if err != nil || stored == nil {
		return
	}
	severity, event := "info", "speedtest.complete"
	if stored.State == "failed" {
		severity, event = "error", "speedtest.failure"
		if stored.Error != nil && *stored.Error == CancelledByOperator {
			severity, event = "warning", "speedtest.cancelled"
		}
	}
	m.emitBackground(event, severity, *stored)
}

func (m *Manager) Cancel(ctx context.Context, id string) (*Job, error) {
	if err := m.repo.RequestSpeedTestCancel(ctx, id); err != nil {
		return nil, err
	}
	m.mu.Lock()
	cancel := m.cancels[id]
	if cancel != nil {
		m.cancelReasons[id] = CancelledByOperator
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	job, err := m.repo.SpeedTest(readCtx, id)
	if err == nil && job != nil {
		m.emitBackground("speedtest.cancel", "warning", *job)
	}
	return job, err
}

func (m *Manager) Job(ctx context.Context, id string) (*Job, error) {
	return m.repo.SpeedTest(ctx, id)
}

func (m *Manager) List(ctx context.Context, limit int) ([]Job, *Job, error) {
	jobs, err := m.repo.SpeedTests(ctx, limit)
	if err != nil {
		return nil, nil, err
	}
	active, err := m.repo.ActiveSpeedTest(ctx)
	return jobs, active, err
}

// LatestComparable returns the newest completed attempt whose result can be
// compared with the internet plan (ComparesWithPlan), nil when there is none.
// The below-plan alert takes its evidence from it: a failed, cancelled or
// running attempt is never a result, and a LibreSpeed result is not about the
// internet connection, so neither replaces nor counts as one.
func (m *Manager) LatestComparable(ctx context.Context) (*Job, error) {
	return m.repo.LatestComparableSpeedTest(ctx)
}

// Close cancels all active work and waits up to timeout. A false result means
// the database must remain open: a runner goroutine may still persist outcome.
func (m *Manager) Close(timeout time.Duration) bool {
	m.mu.Lock()
	m.closing = true
	for id, cancel := range m.cancels {
		// Close is lifecycle cancellation, not an operator result.
		m.cancelReasons[id] = "controller shutting down"
		cancel()
	}
	idle := m.running == 0
	m.mu.Unlock()
	if idle {
		return true
	}
	if timeout <= 0 {
		return false
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (m *Manager) emit(ctx context.Context, event, severity string, job Job) {
	if m.audit != nil {
		if err := m.audit(ctx, event, severity, job); err != nil {
			m.log.Warn("could not write speed-test audit event", "event", event,
				"job", job.ID, "err", err)
		}
	}
}

func (m *Manager) emitBackground(event, severity string, job Job) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m.emit(ctx, event, severity, job)
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate speed-test id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func atLeast(value int64, floors ...int64) int64 {
	for _, floor := range floors {
		if value < floor {
			value = floor
		}
	}
	return value
}
