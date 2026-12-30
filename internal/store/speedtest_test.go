package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

func speedJob(id string, created int64) speedtest.Job {
	return speedtest.Job{ID: id, State: "queued", Phase: "queued",
		Provider: "test", Method: "controller-http-single-stream-v1",
		Provenance: "controller-host", Endpoint: "http://127.0.0.1",
		EstimatedBytes: 100, PlanID: "sha256:test", ActorAdminID: 1,
		ActorUsername: "admin", CreatedAt: created}
}

func TestSpeedTestsEnforceOneActiveAndBoundHistory(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	first := speedJob("active", 1)
	if _, err := db.CreateSpeedTest(ctx, first, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSpeedTest(ctx, speedJob("second", 2), 2); !errors.Is(err, speedtest.ErrActive) {
		t.Fatalf("second active error=%v", err)
	}
	if err := db.StartSpeedTest(ctx, first.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSpeedTest(ctx, first.ID, "completed", speedtest.Measurement{}, "", 3, 2); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"one", "two", "three"} {
		job := speedJob(id, int64(10+i))
		if _, err := db.CreateSpeedTest(ctx, job, 2); err != nil {
			t.Fatal(err)
		}
		if err := db.StartSpeedTest(ctx, id, job.CreatedAt+1); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, id, "failed", speedtest.Measurement{}, "test", job.CreatedAt+2, 2); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := db.SpeedTests(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].ID != "three" || jobs[1].ID != "two" {
		t.Fatalf("history=%+v", jobs)
	}
}

// fillSpeedHistory writes n finished tests t-0000… with created_at 1…n under a
// cap that keeps them all.
func fillSpeedHistory(t *testing.T, db *DB, n int) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("t-%04d", i)
		job := speedJob(id, int64(i+1))
		if _, err := db.CreateSpeedTest(ctx, job, n); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, id, "completed", speedtest.Measurement{}, "",
			job.CreatedAt+1, n); err != nil {
			t.Fatal(err)
		}
	}
}

// D21 retention: 500 finished tests are kept, the oldest goes first, and the
// active test neither counts nor is listed.
func TestSpeedTestsKeepActiveSeparateFromTerminalHistory(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	fillSpeedHistory(t, db, speedtest.MaxHistory+1)
	active := speedJob("active", speedtest.MaxHistory+2)
	if _, err := db.CreateSpeedTest(ctx, active, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	history, err := db.SpeedTests(ctx, speedtest.MaxListLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 500 || history[0].ID != fmt.Sprintf("t-%04d", speedtest.MaxHistory) ||
		history[len(history)-1].ID != "t-0001" {
		t.Fatalf("history len=%d newest=%s oldest=%s", len(history), history[0].ID, history[len(history)-1].ID)
	}
	gotActive, err := db.ActiveSpeedTest(ctx)
	if err != nil || gotActive == nil || gotActive.ID != active.ID {
		t.Fatalf("active=%+v err=%v", gotActive, err)
	}
	if _, err := db.SpeedTest(ctx, "t-0000"); !errors.Is(err, speedtest.ErrNotFound) {
		t.Fatalf("oldest terminal result was not pruned: %v", err)
	}
}

// Each test keeps the plan in force when it was created; a later change of
// plan does not rewrite it, a test made with no plan has none, and pruning a
// test removes its plan record with it.
func TestSpeedTestsKeepTheContractedPlanTheyRanUnder(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	run := func(id string, created int64) *speedtest.Job {
		t.Helper()
		if _, err := db.CreateSpeedTest(ctx, speedJob(id, created), 2); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, id, "completed", speedtest.Measurement{}, "", created+1, 2); err != nil {
			t.Fatal(err)
		}
		job, err := db.SpeedTest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	if none := run("before-plan", 1); none.ContractedDownloadMbps != nil || none.ContractedUploadMbps != nil {
		t.Fatalf("test before any plan carries %v/%v", none.ContractedDownloadMbps, none.ContractedUploadMbps)
	}
	down, up := 500.0, 50.0
	if _, changed, err := db.SetInternetPlan(ctx, &down, &up, 1, "owner", 1000); err != nil || !changed {
		t.Fatalf("set plan changed=%v err=%v", changed, err)
	}
	first := run("under-500", 2)
	if first.ContractedDownloadMbps == nil || *first.ContractedDownloadMbps != 500 ||
		first.ContractedUploadMbps == nil || *first.ContractedUploadMbps != 50 {
		t.Fatalf("snapshot=%v/%v", first.ContractedDownloadMbps, first.ContractedUploadMbps)
	}
	down = 1000
	if _, _, err := db.SetInternetPlan(ctx, &down, nil, 1, "owner", 2000); err != nil {
		t.Fatal(err)
	}
	again, err := db.SpeedTest(ctx, "under-500")
	if err != nil || *again.ContractedDownloadMbps != 500 || *again.ContractedUploadMbps != 50 {
		t.Fatalf("plan change rewrote an old result: %+v %v", again, err)
	}
	second := run("under-1000", 3)
	if *second.ContractedDownloadMbps != 1000 || second.ContractedUploadMbps != nil {
		t.Fatalf("second snapshot=%v/%v", second.ContractedDownloadMbps, second.ContractedUploadMbps)
	}
	var contracts int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM speed_test_contracts`).Scan(&contracts); err != nil {
		t.Fatal(err)
	}
	// Cap 2: "before-plan" was pruned by the third run; it had no record.
	// One more run prunes "under-500" and its record goes with it.
	run("under-1000-b", 4)
	var orphans int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM speed_test_contracts
WHERE job_id NOT IN (SELECT id FROM speed_tests)`).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SpeedTest(ctx, "under-500"); !errors.Is(err, speedtest.ErrNotFound) || contracts != 2 || orphans != 0 {
		t.Fatalf("prune: err=%v contracts before=%d orphans=%d", err, contracts, orphans)
	}
}

// The plan accepts unset rates and rates in (0, 100000]; a save writes its
// audit event in the same transaction, and an unchanged save writes nothing.
func TestInternetPlanValidatesAndAuditsEachChange(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if plan, err := db.InternetPlan(ctx); err != nil || plan.UpdatedAt != 0 || plan.DownloadMbps != nil {
		t.Fatalf("fresh plan=%+v err=%v", plan, err)
	}
	for _, bad := range []float64{0, -1, 100001, math.NaN(), math.Inf(1)} {
		v := bad
		if _, _, err := db.SetInternetPlan(ctx, &v, nil, 1, "owner", 1000); err == nil {
			t.Fatalf("download %v accepted", bad)
		}
	}
	down, up := 100000.0, 0.5
	plan, changed, err := db.SetInternetPlan(ctx, &down, &up, 7, "owner", 5000)
	if err != nil || !changed || plan.UpdatedAt != 5000 || plan.UpdatedBy != "owner" {
		t.Fatalf("plan=%+v changed=%v err=%v", plan, changed, err)
	}
	if _, changed, err := db.SetInternetPlan(ctx, &down, &up, 7, "owner", 6000); err != nil || changed {
		t.Fatalf("unchanged save changed=%v err=%v", changed, err)
	}
	if plan, _, err := db.SetInternetPlan(ctx, nil, nil, 7, "owner", 7000); err != nil || plan.DownloadMbps != nil || plan.UploadMbps != nil {
		t.Fatalf("cleared plan=%+v err=%v", plan, err)
	}
	// Set again in the same millisecond, then with the clock stepped back: the
	// revision still moves forward, so a test from an earlier plan with the
	// same rates never matches the plan in force.
	again, _, err := db.SetInternetPlan(ctx, &down, &up, 7, "owner", 7000)
	if err != nil || again.UpdatedAt != 7001 {
		t.Fatalf("same-millisecond revision=%d err=%v", again.UpdatedAt, err)
	}
	if back, _, err := db.SetInternetPlan(ctx, nil, &up, 7, "owner", 3000); err != nil || back.UpdatedAt != 7002 {
		t.Fatalf("clock-step revision=%d err=%v", back.UpdatedAt, err)
	}
	if stored, err := db.InternetPlan(ctx); err != nil || stored.UpdatedAt != 7002 {
		t.Fatalf("stored revision=%d err=%v", stored.UpdatedAt, err)
	}
	events, err := db.RecentEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	audits := 0
	for _, event := range events {
		if event.Event == "internet_plan.update" {
			audits++
		}
	}
	if audits != 4 {
		t.Fatalf("internet_plan.update events=%d, want 4 (set, clear, set, change)", audits)
	}
}

// Attempts keep their order when the clock steps back or two share a
// millisecond: the later attempt is listed first and survives pruning, so a
// later failure is never hidden behind an earlier success.
func TestSpeedTestOrderSurvivesClockStepBack(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	for _, step := range []struct {
		id, state string
		created   int64
	}{{"first", "completed", 5000}, {"stepped-back", "failed", 1000}, {"same-ms", "failed", 1000}} {
		if _, err := db.CreateSpeedTest(ctx, speedJob(step.id, step.created), 2); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, step.id, step.state, speedtest.Measurement{}, "x", 6000, 2); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := db.SpeedTests(ctx, 10)
	if err != nil || len(jobs) != 2 || jobs[0].ID != "same-ms" || jobs[1].ID != "stepped-back" ||
		jobs[0].CreatedAt != 1000 || jobs[1].CreatedAt != 1000 {
		t.Fatalf("history=%+v err=%v", jobs, err)
	}
	// The one completed attempt was the oldest, so pruning removed it; a
	// later failure is never taken in its place.
	if latest, err := db.LatestComparableSpeedTest(ctx); err != nil || latest != nil {
		t.Fatalf("latest completed=%+v err=%v", latest, err)
	}
}

// Among retained completed tests, the later attempt is the latest even when
// the clock stepped back or two finished in the same millisecond, so the alert
// never takes an earlier result for the newest. A later LibreSpeed result is
// passed over: it measured the path to the owner's server, not the internet;
// so is a provider this controller does not know (a restored or hand-edited
// row, or a differently cased name), and a Cloudflare row recorded against
// another endpoint, which are never taken as one.
func TestLatestComparableSpeedTestFollowsAttemptOrder(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	cf := speedtest.CloudflareEndpoint
	for _, step := range []struct {
		id       string
		provider string
		endpoint string
		created  int64
		finished int64
		latest   string
	}{
		{"first", "Cloudflare", cf, 5000, 6000, "first"}, {"stepped-back", "Cloudflare", cf, 1000, 2000, "stepped-back"},
		{"same-ms", "Cloudflare", cf, 1000, 2000, "same-ms"}, {"lan", speedtest.ProviderLibreSpeedName, "http://10.0.0.5/lt/", 7000, 8000, "same-ms"},
		{"restored", "Ookla", cf, 9000, 9500, "same-ms"}, {"cased", "cloudflare", cf, 9600, 9700, "same-ms"},
		{"cloudflare-named-lan", "Cloudflare", "http://10.0.0.5/lt/", 9800, 9900, "same-ms"},
	} {
		job := speedJob(step.id, step.created)
		job.Provider, job.Endpoint = step.provider, step.endpoint
		if _, err := db.CreateSpeedTest(ctx, job, 10); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, step.id, "completed", speedtest.Measurement{}, "", step.finished, 10); err != nil {
			t.Fatal(err)
		}
		latest, err := db.LatestComparableSpeedTest(ctx)
		if err != nil || latest == nil || latest.ID != step.latest {
			t.Fatalf("after %s: latest comparable=%+v err=%v", step.id, latest, err)
		}
	}
}

// Once the store accepts an operator's cancellation, a runner that finishes
// meanwhile cannot turn the test into a completed result: it ends failed as
// cancelled, keeping what it measured, and so is never alert evidence.
func TestAcceptedCancellationWinsOverALateCompletion(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	job := speedJob("raced", 1)
	if _, err := db.CreateSpeedTest(ctx, job, 10); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, job.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.RequestSpeedTestCancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	down := 900.0
	if err := db.FinishSpeedTest(ctx, job.ID, "completed", speedtest.Measurement{DownloadMbps: &down}, "", 3, 10); err != nil {
		t.Fatal(err)
	}
	got, err := db.SpeedTest(ctx, job.ID)
	if err != nil || got.State != "failed" || got.Error == nil || *got.Error != speedtest.CancelledByOperator ||
		got.DownloadMbps == nil || *got.DownloadMbps != down {
		t.Fatalf("raced=%+v err=%v", got, err)
	}
}

func TestSpeedTestCreateAndFinishRollbackWhenPruneFails(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	seed := speedJob("seed", 1)
	if _, err := db.CreateSpeedTest(ctx, seed, 10); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, seed.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSpeedTest(ctx, seed.ID, "completed", speedtest.Measurement{}, "", 3, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER reject_speed_prune BEFORE DELETE ON speed_tests
BEGIN SELECT RAISE(ABORT, 'prune blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateSpeedTest(ctx, speedJob("rolled-back", 4), 0); err == nil {
		t.Fatal("creation succeeded despite prune failure")
	}
	if _, err := db.SpeedTest(ctx, "rolled-back"); !errors.Is(err, speedtest.ErrNotFound) {
		t.Fatalf("failed creation persisted: %v", err)
	}
	active := speedJob("finish-rollback", 5)
	if _, err := db.CreateSpeedTest(ctx, active, 10); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, active.ID, 6); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishSpeedTest(ctx, active.ID, "completed", speedtest.Measurement{}, "", 7, 0); err == nil {
		t.Fatal("finish succeeded despite prune failure")
	}
	got, err := db.SpeedTest(ctx, active.ID)
	if err != nil || got.State != "running" {
		t.Fatalf("failed finish state=%+v err=%v", got, err)
	}
}

// A clock stepped back during a test lifts started_at and finished_at to the
// creation time, as the schema requires, but the measured finish stays the
// time the clock read: that is what the result is shown and aged by.
func TestSpeedTestTransitionsClampBackwardClock(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	job := speedJob("clock-rollback", 1_000)
	if _, err := db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, job.ID, 1); err != nil {
		t.Fatal(err)
	}
	started, err := db.SpeedTest(ctx, job.ID)
	if err != nil || started.StartedAt == nil || *started.StartedAt != job.CreatedAt {
		t.Fatalf("started=%+v err=%v", started, err)
	}
	if err := db.FinishSpeedTest(ctx, job.ID, "completed", speedtest.Measurement{}, "",
		2, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	finished, err := db.SpeedTest(ctx, job.ID)
	if err != nil || finished.FinishedAt == nil || *finished.FinishedAt != job.CreatedAt ||
		finished.MeasuredFinishedAt == nil || *finished.MeasuredFinishedAt != 2 {
		t.Fatalf("finished=%+v err=%v", finished, err)
	}
}

func TestRecoverSpeedTestsFailsInterruptedJobs(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	job := speedJob("interrupted", 10)
	if _, err := db.CreateSpeedTest(ctx, job, 50); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, job.ID, 11); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `CREATE TRIGGER reject_speed_audit BEFORE INSERT ON events
WHEN NEW.event='speedtest.failure' BEGIN SELECT RAISE(ABORT, 'audit blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecoverSpeedTests(ctx, 12); err == nil {
		t.Fatal("recovery succeeded without its required audit row")
	}
	stillRunning, err := db.SpeedTest(ctx, job.ID)
	if err != nil || stillRunning.State != "running" {
		t.Fatalf("failed recovery was not atomic: job=%+v err=%v", stillRunning, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TRIGGER reject_speed_audit`); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.RecoverSpeedTests(ctx, 12)
	if err != nil || len(recovered) != 1 {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
	got, err := db.SpeedTest(ctx, job.ID)
	if err != nil || got.State != "failed" || got.Error == nil ||
		!strings.Contains(*got.Error, "controller restarted") {
		t.Fatalf("job=%+v err=%v", got, err)
	}
	events, err := db.RecentEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Event != "speedtest.failure" {
		t.Fatalf("recovery audit=%+v err=%v", events, err)
	}
}

func TestRecoverSpeedTestsBoundsHistory(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	for i := 0; i < speedtest.MaxHistory; i++ {
		id := fmt.Sprintf("complete-%02d", i)
		job := speedJob(id, int64(i+1))
		if _, err := db.CreateSpeedTest(ctx, job, speedtest.MaxHistory+1); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, id, "completed", speedtest.Measurement{}, "",
			job.CreatedAt+1, speedtest.MaxHistory+1); err != nil {
			t.Fatal(err)
		}
	}
	interrupted := speedJob("interrupted", speedtest.MaxHistory+1)
	if _, err := db.CreateSpeedTest(ctx, interrupted, speedtest.MaxHistory+1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecoverSpeedTests(ctx, interrupted.CreatedAt+1); err != nil {
		t.Fatal(err)
	}
	jobs, err := db.SpeedTests(ctx, speedtest.MaxHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != speedtest.MaxHistory || jobs[0].ID != interrupted.ID {
		t.Fatalf("history count=%d newest=%q", len(jobs), jobs[0].ID)
	}
	if _, err := db.SpeedTest(ctx, "complete-00"); !errors.Is(err, speedtest.ErrNotFound) {
		t.Fatalf("oldest recovered history entry was not pruned: %v", err)
	}
}

func TestRecoverSpeedTestsPrunesExistingHistoryWithoutActiveWork(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	fillSpeedHistory(t, db, speedtest.MaxHistory+1)
	if err := db.LogEvent(ctx, Event{TS: 1, Category: "audit", Severity: "info",
		Event: "speedtest.complete", Detail: map[string]any{"job_id": "t-0000"}}); err != nil {
		t.Fatal(err)
	}
	recovered, err := db.RecoverSpeedTests(ctx, 10_000)
	if err != nil || len(recovered) != 0 {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
	history, err := db.SpeedTests(ctx, speedtest.MaxListLimit)
	if err != nil || len(history) != speedtest.MaxHistory || history[len(history)-1].ID != "t-0001" {
		t.Fatalf("history len=%d err=%v", len(history), err)
	}
	if _, err := db.SpeedTest(ctx, "t-0000"); !errors.Is(err, speedtest.ErrNotFound) {
		t.Fatalf("oldest terminal result was not pruned: %v", err)
	}
	// Pruning a result never prunes its audit record.
	events, err := db.RecentEvents(ctx, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("audit events=%+v err=%v", events, err)
	}
}

func TestRecoverSpeedTestsClampsFutureDatedJobAndAudit(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	const created = int64(2_000_000_000_000)
	job := speedJob("future", created)
	if _, err := db.CreateSpeedTest(ctx, job, speedtest.MaxHistory); err != nil {
		t.Fatal(err)
	}
	if err := db.StartSpeedTest(ctx, job.ID, created+10); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecoverSpeedTests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	got, err := db.SpeedTest(ctx, job.ID)
	if err != nil || got.FinishedAt == nil || *got.FinishedAt != created+10 ||
		got.MeasuredFinishedAt == nil || *got.MeasuredFinishedAt != 1 {
		t.Fatalf("recovered=%+v err=%v", got, err)
	}
	events, err := db.RecentEvents(ctx, 1)
	if err != nil || len(events) != 1 || events[0].TS != (created+10)/1_000 ||
		events[0].IngestedAt != created+10 {
		t.Fatalf("recovery audit=%+v err=%v", events, err)
	}
}

func TestSchema18MigratesAndAttestsActiveIndex(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v17.db")
	protector := testProtector(t, path)
	db, err := Open(ctx, driver, path, protector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP TABLE speed_tests;
UPDATE schema_version SET version=17 WHERE version=(SELECT MAX(version) FROM schema_version)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, driver, path, protector)
	if err != nil {
		t.Fatalf("migrate v17: %v", err)
	}
	if _, err := db.SQL().ExecContext(ctx, `DROP INDEX speed_tests_one_active;
CREATE UNIQUE INDEX speed_tests_one_active ON speed_tests(provenance)
WHERE state IN ('queued','running')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := OpenReadOnly(ctx, driver, path, protector); err == nil {
		reopened.Close()
		t.Fatal("read-only open accepted tampered speed-test active index")
	} else if !strings.Contains(err.Error(), "speed_tests_one_active has the wrong predicate") {
		t.Fatalf("attestation error=%v", err)
	}
}

func TestSchema18AttestsSpeedTestChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "checks.db")
	protector := testProtector(t, path)
	db, err := Open(ctx, driver, path, protector)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.SQL().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA writable_schema=ON`); err != nil {
		t.Fatal(err)
	}
	res, err := conn.ExecContext(ctx, `UPDATE sqlite_master SET sql=replace(sql,?,?)
WHERE type='table' AND name='speed_tests'`,
		"provenance TEXT NOT NULL CHECK (provenance = 'controller-host')",
		"provenance TEXT NOT NULL")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("tampered rows=%d err=%v", n, err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA writable_schema=OFF`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := OpenReadOnly(ctx, driver, path, protector); err == nil {
		reopened.Close()
		t.Fatal("read-only open accepted speed_tests without its provenance CHECK")
	} else if !strings.Contains(err.Error(), "table speed_tests has CHECK constraints") {
		t.Fatalf("attestation error=%v", err)
	}
}
