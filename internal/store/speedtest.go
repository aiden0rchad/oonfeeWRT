package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// speedTestSelect reads a test with the contracted plan it ran under, its
// place in the attempt order and its measured finish.
const speedTestSelect = `SELECT s.id,s.state,s.phase,s.progress_percent,s.provider,s.method,s.provenance,
s.endpoint,s.estimated_bytes,s.actor_admin_id,s.actor_username,s.created_at,s.started_at,s.finished_at,
s.plan_id,
s.download_mbps,s.upload_mbps,s.idle_latency_ms,s.idle_jitter_ms,s.loaded_latency_ms,s.loaded_jitter_ms,
s.bytes_downloaded,s.bytes_uploaded,s.error,c.download_mbps,c.upload_mbps,c.plan_updated_at,a.seq,
a.measured_finished_at
FROM speed_tests s LEFT JOIN speed_test_contracts c ON c.job_id=s.id
LEFT JOIN speed_test_attempts a ON a.job_id=s.id`

// newestFirst orders attempts by when they were created, by sequence rather
// than by a clock that can step back. The v30 attestation guarantees every
// test has a sequence.
const newestFirst = ` ORDER BY a.seq DESC`

// CreateSpeedTest records a queued test together with the contracted plan in
// force at that moment, read in the same transaction, and gives it the next
// number in the attempt order. It returns the job as stored, plan included.
func (db *DB) CreateSpeedTest(ctx context.Context, job speedtest.Job, maxHistory int) (speedtest.Job, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return job, fmt.Errorf("store: begin speed test creation: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
INSERT INTO speed_tests (id,state,phase,progress_percent,provider,method,provenance,
 endpoint,estimated_bytes,actor_admin_id,actor_username,created_at,plan_id)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		job.ID, job.State, job.Phase, job.ProgressPercent,
		job.Provider, job.Method, job.Provenance, job.Endpoint, job.EstimatedBytes,
		job.ActorAdminID, job.ActorUsername, job.CreatedAt, job.PlanID)
	if err != nil {
		_ = tx.Rollback()
		if active, activeErr := db.ActiveSpeedTest(ctx); activeErr == nil && active != nil {
			return job, speedtest.ErrActive
		}
		return job, fmt.Errorf("store: create speed test: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `
INSERT INTO speed_test_attempts (job_id,seq)
SELECT ?,COALESCE(MAX(seq),0)+1 FROM speed_test_attempts RETURNING seq`, job.ID).Scan(&job.Sequence); err != nil {
		return job, fmt.Errorf("store: number speed test: %w", err)
	}
	var download, upload sql.NullFloat64
	var revision sql.NullInt64
	err = tx.QueryRowContext(ctx, `
INSERT INTO speed_test_contracts (job_id,download_mbps,upload_mbps,plan_updated_at)
SELECT ?,download_mbps,upload_mbps,updated_at FROM internet_plan
WHERE id=1 AND (download_mbps IS NOT NULL OR upload_mbps IS NOT NULL)
RETURNING download_mbps,upload_mbps,plan_updated_at`, job.ID).Scan(&download, &upload, &revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return job, fmt.Errorf("store: record speed test contracted plan: %w", err)
	}
	job.ContractedDownloadMbps, job.ContractedUploadMbps = float64Ptr(download), float64Ptr(upload)
	job.ContractedPlanRevision = revision.Int64
	if err := pruneSpeedTestsOn(ctx, tx, maxHistory); err != nil {
		return job, err
	}
	if err := tx.Commit(); err != nil {
		return job, fmt.Errorf("store: commit speed test creation: %w", err)
	}
	return job, nil
}

func (db *DB) SpeedTest(ctx context.Context, id string) (*speedtest.Job, error) {
	return scanSpeedTest(db.sql.QueryRowContext(ctx, speedTestSelect+` WHERE s.id=?`, id))
}

// SpeedTests returns terminal history, newest first; ActiveSpeedTest owns live job state.
func (db *DB) SpeedTests(ctx context.Context, limit int) ([]speedtest.Job, error) {
	if limit < 1 {
		limit = speedtest.MaxHistory
	} else if limit > speedtest.MaxListLimit {
		limit = speedtest.MaxListLimit
	}
	rows, err := db.sql.QueryContext(ctx, speedTestSelect+`
WHERE s.state IN ('completed','failed')`+newestFirst+` LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list speed tests: %w", err)
	}
	defer rows.Close()
	jobs := make([]speedtest.Job, 0, limit)
	for rows.Next() {
		job, err := scanSpeedTest(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, *job)
	}
	return jobs, rows.Err()
}

// LatestComparableSpeedTest returns the newest completed attempt by attempt
// order whose result can be compared with the internet plan, read in one
// query; nil when there is none. A failed, cancelled or running attempt after
// it is skipped, never taken as its replacement, and so is any result other
// than Cloudflare's at its fixed origin (the SQL form of
// speedtest.ComparesWithPlan).
func (db *DB) LatestComparableSpeedTest(ctx context.Context) (*speedtest.Job, error) {
	job, err := scanSpeedTest(db.sql.QueryRowContext(ctx, speedTestSelect+`
WHERE s.state='completed' AND s.provider=? AND s.endpoint=?`+newestFirst+` LIMIT 1`,
		speedtest.ProviderCloudflareName, speedtest.CloudflareEndpoint))
	if errors.Is(err, speedtest.ErrNotFound) {
		return nil, nil
	}
	return job, err
}

func (db *DB) ActiveSpeedTest(ctx context.Context) (*speedtest.Job, error) {
	job, err := scanSpeedTest(db.sql.QueryRowContext(ctx, speedTestSelect+`
WHERE s.state IN ('queued','running','cancelling') LIMIT 1`))
	if errors.Is(err, speedtest.ErrNotFound) {
		return nil, nil
	}
	return job, err
}

func (db *DB) StartSpeedTest(ctx context.Context, id string, at int64) error {
	res, err := db.sql.ExecContext(ctx, `UPDATE speed_tests
SET state='running',phase='idle-latency',progress_percent=1,started_at=max(?,created_at)
WHERE id=? AND state='queued'`, at, id)
	return speedTestTransition(res, err)
}

func (db *DB) UpdateSpeedTestProgress(ctx context.Context, id string, p speedtest.Progress) error {
	res, err := db.sql.ExecContext(ctx, `UPDATE speed_tests
SET phase=?,progress_percent=?,bytes_downloaded=?,bytes_uploaded=?
WHERE id=? AND state='running'`, p.Phase, p.Percent, p.BytesDownloaded, p.BytesUploaded, id)
	return speedTestTransition(res, err)
}

func (db *DB) RequestSpeedTestCancel(ctx context.Context, id string) error {
	res, err := db.sql.ExecContext(ctx, `UPDATE speed_tests
SET state='cancelling',phase='cancelling'
WHERE id=? AND state IN ('queued','running')`, id)
	if err != nil {
		return fmt.Errorf("store: cancel speed test: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	job, readErr := db.SpeedTest(ctx, id)
	if errors.Is(readErr, speedtest.ErrNotFound) {
		return speedtest.ErrNotFound
	}
	if readErr != nil {
		return readErr
	}
	if job.State == "cancelling" {
		return nil
	}
	return speedtest.ErrTerminal
}

// FinishSpeedTest records a test's outcome. An operator's cancellation, once
// accepted (state cancelling), wins over a runner that finished meanwhile: the
// test ends failed as cancelled, keeping what it measured, and is never a
// completed result. at is the controller clock as read: it is kept as the
// measured finish, and finished_at alone is lifted to the creation or start
// time when the clock stepped back during the test. Read the job back for the
// outcome that was committed.
func (db *DB) FinishSpeedTest(ctx context.Context, id, state string, m speedtest.Measurement,
	detail string, at int64, maxHistory int) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin speed test outcome: %w", err)
	}
	defer tx.Rollback()
	var errorValue any
	if detail != "" {
		errorValue = detail
	}
	progress := 100
	if state == "failed" {
		progress = 0
	}
	res, err := tx.ExecContext(ctx, `UPDATE speed_tests SET
 state=CASE WHEN state='cancelling' THEN 'failed' ELSE ? END,
 phase=CASE WHEN state='cancelling' THEN 'failed' ELSE ? END,
 progress_percent=CASE WHEN state='cancelling' OR progress_percent>? THEN progress_percent ELSE ? END,
	 finished_at=max(?,created_at,coalesce(started_at,created_at)),download_mbps=?,upload_mbps=?,idle_latency_ms=?,idle_jitter_ms=?,
 loaded_latency_ms=?,loaded_jitter_ms=?,bytes_downloaded=?,bytes_uploaded=?,
 error=CASE WHEN state='cancelling' THEN ? ELSE ? END
WHERE id=? AND state IN ('queued','running','cancelling')`, state, state, progress, progress,
		at, m.DownloadMbps, m.UploadMbps, m.IdleLatencyMS, m.IdleJitterMS,
		m.LoadedLatencyMS, m.LoadedJitterMS, m.BytesDownloaded, m.BytesUploaded,
		speedtest.CancelledByOperator, errorValue, id)
	if err := speedTestTransition(res, err); err != nil {
		return err
	}
	if err := recordMeasuredFinish(ctx, tx, `job_id=?`, at, id); err != nil {
		return err
	}
	if err := pruneSpeedTestsOn(ctx, tx, maxHistory); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit speed test outcome: %w", err)
	}
	return nil
}

// RecoverSpeedTests marks work abandoned by a previous controller process and
// enforces terminal retention. Daemon startup calls it before accepting requests.
func (db *DB) RecoverSpeedTests(ctx context.Context, at int64) ([]speedtest.Job, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin speed-test recovery: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, speedTestSelect+`
WHERE s.state IN ('queued','running','cancelling') ORDER BY a.seq`)
	if err != nil {
		return nil, fmt.Errorf("store: read interrupted speed tests: %w", err)
	}
	var jobs []speedtest.Job
	for rows.Next() {
		job, err := scanSpeedTest(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, *job)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(jobs) > 0 {
		if err := recordMeasuredFinish(ctx, tx,
			`job_id IN (SELECT id FROM speed_tests WHERE state IN ('queued','running','cancelling'))`, at); err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE speed_tests
SET state='failed',phase='failed',finished_at=max(?,created_at,coalesce(started_at,created_at)),error='controller restarted before the speed test finished'
WHERE state IN ('queued','running','cancelling')`, at)
		if err != nil {
			return nil, fmt.Errorf("store: recover interrupted speed tests: %w", err)
		}
		for _, job := range jobs {
			recoveredAt := at
			if recoveredAt < job.CreatedAt {
				recoveredAt = job.CreatedAt
			}
			if job.StartedAt != nil && recoveredAt < *job.StartedAt {
				recoveredAt = *job.StartedAt
			}
			event, detail, err := normalizeEvent(Event{TS: recoveredAt / 1000, IngestedAt: recoveredAt,
				Category: "audit", Severity: "error", Event: "speedtest.failure",
				Detail: map[string]any{
					"job_id": job.ID, "username": job.ActorUsername,
					"provider": job.Provider, "method": job.Method,
					"provenance": job.Provenance, "plan_id": job.PlanID,
					"reason": "controller restarted before the speed test finished",
				}})
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, detail)...); err != nil {
				return nil, fmt.Errorf("store: audit interrupted speed test: %w", err)
			}
		}
	}
	if err := pruneSpeedTestsOn(ctx, tx, speedtest.MaxHistory); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit speed-test recovery: %w", err)
	}
	return jobs, nil
}

type contextExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// recordMeasuredFinish keeps the finish as the clock read it for the tests
// the where clause selects.
func recordMeasuredFinish(ctx context.Context, exec contextExecer, where string, at int64, args ...any) error {
	if _, err := exec.ExecContext(ctx, `UPDATE speed_test_attempts SET measured_finished_at=? WHERE `+where,
		append([]any{at}, args...)...); err != nil {
		return fmt.Errorf("store: record speed test finish: %w", err)
	}
	return nil
}

func pruneSpeedTestsOn(ctx context.Context, exec contextExecer, maxHistory int) error {
	if maxHistory < 0 {
		maxHistory = 0
	}
	_, err := exec.ExecContext(ctx, `DELETE FROM speed_tests
WHERE state IN ('completed','failed') AND id NOT IN (
 SELECT s.id FROM speed_tests s JOIN speed_test_attempts a ON a.job_id=s.id
 WHERE s.state IN ('completed','failed')`+newestFirst+` LIMIT ?
)`, maxHistory)
	if err != nil {
		return fmt.Errorf("store: prune speed tests: %w", err)
	}
	return nil
}

type rowScanner interface{ Scan(...any) error }

func scanSpeedTest(row rowScanner) (*speedtest.Job, error) {
	var job speedtest.Job
	var started, finished, measuredFinished sql.NullInt64
	var download, upload, idleLatency, idleJitter, loadedLatency, loadedJitter sql.NullFloat64
	var contractedDownload, contractedUpload sql.NullFloat64
	var planRevision, sequence sql.NullInt64
	var detail sql.NullString
	err := row.Scan(&job.ID, &job.State, &job.Phase, &job.ProgressPercent, &job.Provider,
		&job.Method, &job.Provenance, &job.Endpoint, &job.EstimatedBytes,
		&job.ActorAdminID, &job.ActorUsername, &job.CreatedAt, &started, &finished, &job.PlanID,
		&download, &upload, &idleLatency, &idleJitter, &loadedLatency, &loadedJitter,
		&job.BytesDownloaded, &job.BytesUploaded, &detail, &contractedDownload, &contractedUpload, &planRevision,
		&sequence, &measuredFinished)
	job.Sequence = sequence.Int64
	if errors.Is(err, sql.ErrNoRows) {
		return nil, speedtest.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: scan speed test: %w", err)
	}
	job.StartedAt = int64Ptr(started)
	job.FinishedAt = int64Ptr(finished)
	job.MeasuredFinishedAt = int64Ptr(measuredFinished)
	job.DownloadMbps = float64Ptr(download)
	job.UploadMbps = float64Ptr(upload)
	job.IdleLatencyMS = float64Ptr(idleLatency)
	job.IdleJitterMS = float64Ptr(idleJitter)
	job.LoadedLatencyMS = float64Ptr(loadedLatency)
	job.LoadedJitterMS = float64Ptr(loadedJitter)
	job.ContractedDownloadMbps = float64Ptr(contractedDownload)
	job.ContractedUploadMbps = float64Ptr(contractedUpload)
	job.ContractedPlanRevision = planRevision.Int64
	if detail.Valid {
		job.Error = &detail.String
	}
	return &job, nil
}

func speedTestTransition(res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("store: transition speed test: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return speedtest.ErrTerminal
	}
	return nil
}

func int64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func float64Ptr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// InternetPlan returns the contracted plan; a zero UpdatedAt means it was
// never set.
func (db *DB) InternetPlan(ctx context.Context) (speedtest.ContractedPlan, error) {
	var plan speedtest.ContractedPlan
	var download, upload sql.NullFloat64
	err := db.sql.QueryRowContext(ctx,
		`SELECT download_mbps,upload_mbps,updated_at,updated_by FROM internet_plan WHERE id=1`).
		Scan(&download, &upload, &plan.UpdatedAt, &plan.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return speedtest.ContractedPlan{}, nil
	}
	if err != nil {
		return speedtest.ContractedPlan{}, fmt.Errorf("store: read internet plan: %w", err)
	}
	plan.DownloadMbps = float64Ptr(download)
	plan.UploadMbps = float64Ptr(upload)
	return plan, nil
}

// SetInternetPlan replaces the contracted plan and writes the audit event in
// the same transaction, so neither exists without the other. It returns the
// stored plan and whether anything changed; an unchanged save writes nothing.
func (db *DB) SetInternetPlan(ctx context.Context, download, upload *float64,
	actorID int64, username string, at int64) (speedtest.ContractedPlan, bool, error) {
	if err := (speedtest.ContractedPlan{DownloadMbps: download, UploadMbps: upload}).Validate(); err != nil {
		return speedtest.ContractedPlan{}, false, err
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return speedtest.ContractedPlan{}, false, fmt.Errorf("store: begin internet plan update: %w", err)
	}
	defer tx.Rollback()
	var oldDown, oldUp sql.NullFloat64
	var oldAt int64
	var oldBy string
	err = tx.QueryRowContext(ctx,
		`SELECT download_mbps,upload_mbps,updated_at,updated_by FROM internet_plan WHERE id=1`).
		Scan(&oldDown, &oldUp, &oldAt, &oldBy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return speedtest.ContractedPlan{}, false, fmt.Errorf("store: read internet plan: %w", err)
	}
	previous := speedtest.ContractedPlan{DownloadMbps: float64Ptr(oldDown), UploadMbps: float64Ptr(oldUp),
		UpdatedAt: oldAt, UpdatedBy: oldBy}
	if speedtest.SameRates(previous.DownloadMbps, previous.UploadMbps, download, upload) {
		return previous, false, nil
	}
	// updated_at is also the plan's revision, which tests record and the
	// below-plan alert compares: it must never repeat, even for two changes
	// in one millisecond or after the clock stepped back.
	if at <= oldAt {
		at = oldAt + 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO internet_plan (id,download_mbps,upload_mbps,updated_at,updated_by)
VALUES (1,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET download_mbps=excluded.download_mbps,upload_mbps=excluded.upload_mbps,
 updated_at=excluded.updated_at,updated_by=excluded.updated_by`, download, upload, at, username); err != nil {
		return speedtest.ContractedPlan{}, false, fmt.Errorf("store: write internet plan: %w", err)
	}
	event, detail, err := normalizeEvent(Event{TS: at / 1000, IngestedAt: at,
		Category: "audit", Severity: "info", Event: "internet_plan.update",
		Detail: map[string]any{
			"username": username, "admin_id": actorID,
			"previous_download_mbps": previous.DownloadMbps, "previous_upload_mbps": previous.UploadMbps,
			"download_mbps": download, "upload_mbps": upload,
		}})
	if err != nil {
		return speedtest.ContractedPlan{}, false, err
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(event, detail)...); err != nil {
		return speedtest.ContractedPlan{}, false, fmt.Errorf("store: audit internet plan update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return speedtest.ContractedPlan{}, false, fmt.Errorf("store: commit internet plan update: %w", err)
	}
	return speedtest.ContractedPlan{DownloadMbps: download, UploadMbps: upload,
		UpdatedAt: at, UpdatedBy: username}, true, nil
}
