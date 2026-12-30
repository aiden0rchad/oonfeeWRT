package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/portablebackup"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

const (
	controllerUpdateAuditTimeout = 2 * time.Second
	// controllerUpdateFenceWait bounds how long the worker holds its lease
	// after asking for the handoff, waiting for shutdown to fence new work.
	controllerUpdateFenceWait = 30 * time.Second
)

// updatesResponse is the update status plus, for the owner of a standalone
// binary installation only, what "Update now" would do.
type updatesResponse struct {
	updates.Status
	Install *controllerInstallView `json:"install,omitempty"`
}

type controllerInstallView struct {
	Ready                         bool                  `json:"ready"`
	ReasonCode                    string                `json:"reason_code,omitempty"`
	Reason                        string                `json:"reason,omitempty"`
	PlanID                        string                `json:"plan_id,omitempty"`
	TargetTag                     string                `json:"target_tag,omitempty"`
	Source                        string                `json:"source"`
	SourceOverridden              bool                  `json:"source_overridden"`
	KeyFingerprint                string                `json:"key_fingerprint,omitempty"`
	Executable                    string                `json:"executable,omitempty"`
	HealthTimeoutSeconds          int64                 `json:"health_timeout_seconds"`
	MinExportPassphraseCharacters int                   `json:"min_export_passphrase_characters"`
	Job                           *controllerUpdateJob  `json:"job,omitempty"`
	Last                          *controllerUpdateLast `json:"last,omitempty"`
}

// controllerUpdateJob is the in-process part of an update: download, verify,
// back up, hand off. Everything after the handoff is in the journal.
type controllerUpdateJob struct {
	ID              string `json:"id"`
	State           string `json:"state"` // running, failed, cancelled, restarting
	Phase           string `json:"phase"` // downloading, verifying, backing_up, restarting
	Message         string `json:"message"`
	ProgressPercent int    `json:"progress_percent"`
	Tag             string `json:"tag"`
	StartedAt       int64  `json:"started_at"`
	FinishedAt      *int64 `json:"finished_at,omitempty"`
	ErrorCode       string `json:"error_code,omitempty"`
	Error           string `json:"error,omitempty"`
	// Cancelling is set once a cancel was accepted; the job then ends as
	// cancelled, never as restarting.
	Cancelling bool `json:"cancelling,omitempty"`
}

// controllerUpdateLast is the outcome of the last update that reached the
// handoff, read from the journal.
type controllerUpdateLast struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	FromVersion string `json:"from_version"`
	ToTag       string `json:"to_tag"`
	ReasonCode  string `json:"reason_code,omitempty"`
	Reason      string `json:"reason,omitempty"`
	BackupFile  string `json:"backup_file,omitempty"`
	Previous    string `json:"previous,omitempty"`
	StartedAt   int64  `json:"started_at"`
	FinishedAt  *int64 `json:"finished_at,omitempty"`
}

type startControllerUpdateRequest struct {
	PlanID                  string      `json:"plan_id"`
	Tag                     string      `json:"tag"`
	Acknowledge             bool        `json:"acknowledge_restart"`
	ExportPassphrase        secretBytes `json:"export_passphrase"`
	ConfirmExportPassphrase secretBytes `json:"confirm_export_passphrase"`
}

type controllerUpdateManager struct {
	mu     sync.Mutex
	job    *controllerUpdateJob
	cancel context.CancelFunc
	root   context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	closed bool
	stager func(*updates.Installer) *updates.Stager
}

func newControllerUpdateManager() *controllerUpdateManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &controllerUpdateManager{root: ctx, stop: cancel}
}

func (m *controllerUpdateManager) snapshot() *controllerUpdateJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job == nil {
		return nil
	}
	job := *m.job
	return &job
}

func (m *controllerUpdateManager) update(id string, apply func(*controllerUpdateJob)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.job != nil && m.job.ID == id {
		apply(m.job)
	}
}

func (m *controllerUpdateManager) close(timeout time.Duration) bool {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.stop()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (s *Server) controllerUpdates() *controllerUpdateManager {
	s.controllerUpdateOnce.Do(func() { s.controllerUpdate = newControllerUpdateManager() })
	return s.controllerUpdate
}

// installView is nil unless this is a standalone binary installation and the
// caller is the owner: container and unknown installations, and every other
// role, keep the plain notice.
func (s *Server) installView(r *http.Request, status updates.Status) *controllerInstallView {
	sess, ok := sessionFrom(r.Context())
	if !ok || sess.role != store.RoleOwner || status.InstallKind != "binary" || s.UpdateInstaller == nil {
		return nil
	}
	in := s.UpdateInstaller
	ready := in.Check(status)
	view := &controllerInstallView{
		Ready: ready.Ready, ReasonCode: ready.Code, Reason: ready.Reason,
		Source: in.Source.Base(), SourceOverridden: in.Source.Overridden(),
		KeyFingerprint: in.KeyFingerprint(), Executable: in.Executable,
		HealthTimeoutSeconds:          int64(updates.HealthTimeout / time.Second),
		MinExportPassphraseCharacters: minExportPassphraseRunes,
		Job:                           s.controllerUpdates().snapshot(),
	}
	if ready.Ready {
		view.TargetTag, view.PlanID = status.LatestTag, in.PlanID(status.LatestTag)
	}
	if j, ok, err := updates.ReadJournal(in.DataDir); err == nil && ok {
		view.Last = lastFromJournal(j)
	}
	return view
}

func lastFromJournal(j updates.Journal) *controllerUpdateLast {
	last := &controllerUpdateLast{ID: j.ID, State: string(j.State), FromVersion: j.FromVersion, ToTag: j.ToTag,
		ReasonCode: j.ReasonCode, Reason: j.Reason, BackupFile: j.BackupFile, Previous: j.Previous,
		StartedAt: j.StartedAt.UnixMilli()}
	if j.FinishedAt != nil {
		finished := j.FinishedAt.UnixMilli()
		last.FinishedAt = &finished
	}
	return last
}

func (s *Server) handleStartControllerUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireBackupTransport(w, r) {
		return
	}
	var req startControllerUpdateRequest
	if !decodeJSON(w, r, &req) {
		clear(req.ExportPassphrase)
		clear(req.ConfirmExportPassphrase)
		return
	}
	defer clear(req.ExportPassphrase)
	defer clear(req.ConfirmExportPassphrase)
	in := s.UpdateInstaller
	if s.ControllerInstallKind != "binary" || in == nil || s.UpdateChecker == nil {
		writeCodedErr(w, http.StatusConflict, "update_not_supported",
			"Only a standalone binary installation can update itself from here.")
		return
	}
	// Refresh bypasses the success cache but not the 60 s manual floor, so a
	// release withdrawn within the last minute can still be the target here.
	status := s.UpdateChecker.Refresh(r.Context(), s.ControllerVersion)
	status.InstallKind = s.ControllerInstallKind
	if ready := in.Check(status); !ready.Ready {
		writeCodedErr(w, http.StatusConflict, ready.Code, ready.Reason)
		return
	}
	if req.Tag != status.LatestTag || req.PlanID != in.PlanID(req.Tag) {
		writeCodedErr(w, http.StatusConflict, "update_plan_changed",
			"What would be installed has changed since you reviewed it; review it again.")
		return
	}
	if !req.Acknowledge {
		writeCodedErr(w, http.StatusBadRequest, "update_acknowledgement_required", "acknowledge_restart must be true")
		return
	}
	if err := validateExportPassphrase(req.ExportPassphrase); err != nil {
		writeCodedErr(w, http.StatusBadRequest, "invalid_export_passphrase", err.Error())
		return
	}
	if len(req.ExportPassphrase) != len(req.ConfirmExportPassphrase) ||
		subtle.ConstantTimeCompare(req.ExportPassphrase, req.ConfirmExportPassphrase) != 1 {
		writeCodedErr(w, http.StatusBadRequest, "export_passphrase_mismatch", "export passphrase confirmation does not match")
		return
	}
	if journal, ok, err := updates.ReadJournal(in.DataDir); err != nil || ok && !journal.State.Terminal() {
		writeCodedErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress.")
		return
	}
	sess, _ := sessionFrom(r.Context())
	releaseHash, ok := s.beginBackupHashSlot()
	if !ok {
		w.Header().Set("Retry-After", "2")
		writeCodedErr(w, http.StatusServiceUnavailable, "backup_capacity_busy",
			"controller password work is busy; retry shortly")
		return
	}
	release, ok := s.beginOperation(w, operationControllerUpdate)
	if !ok {
		releaseHash()
		return
	}
	id, err := randomToken()
	if err != nil {
		release()
		releaseHash()
		writeCodedErr(w, http.StatusInternalServerError, "update_start_failed", "could not start the controller update")
		return
	}
	id = id[:32]
	m := s.controllerUpdates()
	m.mu.Lock()
	if m.closed || m.job != nil && (m.job.State == "running" || m.job.State == "restarting") {
		closed := m.closed
		m.mu.Unlock()
		release()
		releaseHash()
		if closed {
			writeErr(w, http.StatusServiceUnavailable, shutdownNoWrite)
		} else {
			writeCodedErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress.")
		}
		return
	}
	ctx, cancel := context.WithCancel(m.root)
	job := &controllerUpdateJob{ID: id, State: "running", Phase: "downloading", Tag: req.Tag,
		Message: "Downloading the signed release manifest.", StartedAt: s.now().UnixMilli()}
	m.job, m.cancel = job, cancel
	snapshot := *job
	m.wg.Add(1)
	m.mu.Unlock()
	passphrase := append([]byte(nil), req.ExportPassphrase...)
	actor := controllerUpdateActor{adminID: sess.adminID, username: sess.username}
	s.auditControllerUpdate("controller.update.started", "info", actor, map[string]any{
		"update_id": id, "from_version": s.ControllerVersion, "to_tag": req.Tag,
		"source": in.Source.Base(), "key_fingerprint": in.KeyFingerprint(),
	})
	go func() {
		defer m.wg.Done()
		defer cancel()
		defer clear(passphrase)
		s.runControllerUpdate(ctx, m, in, snapshot, actor, passphrase, func() {
			release()
			releaseHash()
		})
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"job": snapshot})
}

// handleCancelControllerUpdate stops a download or backup. It is mutually
// exclusive with the worker's commit (both under m.mu): once the job says
// restarting, it can no longer be cancelled, and a 202 here means the worker
// will stop before it records anything.
func (s *Server) handleCancelControllerUpdate(w http.ResponseWriter, r *http.Request) {
	if !emptyRequestBody(w, r) {
		return
	}
	m := s.controllerUpdates()
	m.mu.Lock()
	if m.job == nil || m.job.State != "running" {
		m.mu.Unlock()
		writeCodedErr(w, http.StatusConflict, "update_not_cancellable", "There is no update download or backup to cancel; the controller may already be restarting.")
		return
	}
	m.cancel()
	m.job.Cancelling = true
	job := *m.job
	m.mu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

type controllerUpdateActor struct {
	adminID  int64
	username string
}

func (s *Server) runControllerUpdate(ctx context.Context, m *controllerUpdateManager, in *updates.Installer,
	job controllerUpdateJob, actor controllerUpdateActor, passphrase []byte, releaseLease func()) {
	leaseHeld := true
	defer func() {
		if leaseHeld {
			releaseLease()
		}
	}()
	staged := ""
	fail := func(code, message string) {
		updates.RemoveStaged(staged, in.Executable)
		state, severity, event := "failed", "warning", "controller.update.failed"
		if errors.Is(ctx.Err(), context.Canceled) && code == "download_interrupted" || code == "cancelled" {
			state, severity, event = "cancelled", "info", "controller.update.cancelled"
			code, message = "cancelled", "The update was cancelled."
		}
		finished := s.now().UnixMilli()
		m.update(job.ID, func(j *controllerUpdateJob) {
			j.State, j.ErrorCode, j.Error, j.FinishedAt = state, code, message, &finished
			j.Message = message
		})
		s.auditControllerUpdate(event, severity, actor, map[string]any{
			"update_id": job.ID, "from_version": s.ControllerVersion, "to_tag": job.Tag, "reason_code": code,
		})
	}
	progress := func(p updates.Progress) {
		m.update(job.ID, func(j *controllerUpdateJob) {
			switch p.Phase {
			case "manifest":
				j.Phase, j.Message, j.ProgressPercent = "downloading", "Checking the release manifest's signature.", 2
			case "archive":
				j.Phase = "downloading"
				j.Message = fmt.Sprintf("Downloading %s.", job.Tag)
				if p.Total > 0 {
					j.ProgressPercent = 5 + int(p.Done*55/p.Total)
				}
			case "verifying":
				j.Phase, j.Message, j.ProgressPercent = "verifying", "Checking the download against the signed SHA-256 list.", 62
			}
		})
	}
	stager := &updates.Stager{Source: in.Source, Key: in.Key, Client: updates.NewDownloadClient(in.Source),
		Executable: in.Executable, WorkDir: filepath.Join(updates.Dir(in.DataDir), "download"),
		GOOS: in.GOOS, GOARCH: in.GOARCH}
	if m.stager != nil {
		stager = m.stager(in)
	}
	stage, err := stager.Run(ctx, job.Tag, s.ControllerVersion, progress)
	if err != nil {
		var installErr *updates.InstallError
		if errors.As(err, &installErr) {
			fail(installErr.Code, installErr.Message)
		} else {
			fail("staging_failed", "The update could not be prepared.")
		}
		return
	}
	staged = stage.BinaryPath

	m.update(job.ID, func(j *controllerUpdateJob) {
		j.Phase, j.Message, j.ProgressPercent = "backing_up", "Taking a portable backup of the controller before the swap.", 70
	})
	backupPath, backupSum, err := s.takeUpdateBackup(ctx, in.DataDir, job.ID, passphrase)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fail("cancelled", "")
		} else {
			fail("backup_failed", "The portable backup before the update failed, so the update stopped.")
		}
		return
	}
	// The commit point. Cancel and this step both hold m.mu: either a cancel
	// already landed and nothing is recorded, or the job is now restarting
	// and can no longer be cancelled.
	m.mu.Lock()
	if ctx.Err() != nil || m.closed || m.job == nil || m.job.ID != job.ID {
		m.mu.Unlock()
		_ = os.Remove(backupPath)
		fail("cancelled", "")
		return
	}
	m.job.State, m.job.Phase, m.job.ProgressPercent = "restarting", "restarting", 80
	m.job.Message = fmt.Sprintf("Verified and backed up. Restarting into %s; the old version takes over again on its own if it doesn't come up healthy.", job.Tag)
	m.mu.Unlock()

	journal := updates.Journal{
		ID: job.ID, State: updates.JournalStaged, FromVersion: s.ControllerVersion, ToTag: job.Tag,
		Executable: in.Executable, Previous: in.Previous(), Staged: stage.BinaryPath, StagedSHA256: stage.BinarySHA256,
		ArchiveName: stage.Archive.Name, ArchiveSHA256: stage.Archive.SHA256, KeyFingerprint: in.KeyFingerprint(),
		Source: in.Source.Base(), BackupFile: backupPath, BackupSHA256: backupSum,
		ActorAdminID: actor.adminID, ActorUsername: actor.username, StartedAt: time.UnixMilli(job.StartedAt).UTC(),
	}
	if err := updates.WriteJournal(in.DataDir, journal); err != nil {
		_ = os.Remove(backupPath)
		fail("journal_failed", "The controller couldn't record the update before restarting, so it stopped. The controller was not replaced or restarted.")
		return
	}
	// Older pre-update backups are pruned only after this update's outcome is recorded.
	s.auditControllerUpdate("controller.update.restarting", "info", actor, map[string]any{
		"update_id": job.ID, "from_version": s.ControllerVersion, "to_tag": job.Tag,
		"archive_sha256": stage.Archive.SHA256, "backup_file": filepath.Base(backupPath),
	})
	if s.RequestUpdateHandoff != nil && s.RequestUpdateHandoff() {
		// Keep the lease until shutdown has fenced new work, so nothing else
		// is admitted between here and the swap; shutdown then waits for it.
		if s.requests != nil {
			select {
			case <-s.requests.stopping:
			case <-time.After(controllerUpdateFenceWait):
			}
		}
		return
	}
	journal.State = updates.JournalFailed
	finished := s.now().UTC()
	journal.FinishedAt, journal.ReasonCode = &finished, "restart_refused"
	journal.Reason = "The controller couldn't begin its restart, so it did not swap. The controller was not replaced or restarted."
	journal.AuditRecorded = true
	_ = updates.WriteJournal(in.DataDir, journal)
	fail("restart_refused", journal.Reason)
}

// takeUpdateBackup writes a Backup & Restore portable backup into the update
// folder, where it outlives restarts, and keeps only the newest few.
func (s *Server) takeUpdateBackup(ctx context.Context, dataDir, id string, passphrase []byte) (string, string, error) {
	dir := updates.BackupsDir(dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", "", err
	}
	controllerState, err := s.Store.DiagnosticController(ctx)
	if err != nil {
		return "", "", err
	}
	snapshotPath := filepath.Join(dir, id+".snapshot.db")
	artifactPath := filepath.Join(dir, "before-update-"+id+".oowrtbak")
	defer os.Remove(snapshotPath)
	if err := s.Store.BackupTo(ctx, snapshotPath); err != nil {
		return "", "", err
	}
	create := s.backupCreate
	if create == nil {
		create = portablebackup.Create
	}
	result, err := create(ctx, artifactPath, snapshotPath, s.Keys, passphrase, portablebackup.Metadata{
		ControllerVersion: s.ControllerVersion, SchemaVersion: controllerState.Schema, CreatedAt: s.now().UTC(),
	})
	if err != nil {
		_ = os.Remove(artifactPath)
		return "", "", err
	}
	if result.Path != artifactPath || result.Size <= 0 || !validSHA256Hex(result.SHA256) ||
		result.Manifest.SchemaVersion != controllerState.Schema {
		_ = os.Remove(artifactPath)
		return "", "", errors.New("portable backup result metadata is inconsistent")
	}
	return artifactPath, result.SHA256, nil
}

func (s *Server) auditControllerUpdate(event, severity string, actor controllerUpdateActor, detail map[string]any) {
	ctx, cancel := context.WithTimeout(context.Background(), controllerUpdateAuditTimeout)
	defer cancel()
	detail["actor_admin_id"], detail["actor_username"] = actor.adminID, actor.username
	_ = s.Store.LogEvent(ctx, store.Event{Category: "audit", Severity: severity, Event: event, Detail: detail})
}
