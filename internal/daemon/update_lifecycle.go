package daemon

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

// ErrUpdateHandoff is returned by Serve after a clean shutdown requested by a
// verified, backed-up controller update. The caller then runs
// updates.Handoff, which swaps the executable and starts the new version.
var ErrUpdateHandoff = errors.New("daemon: shut down to hand over to a controller update")

// RequestUpdateHandoff asks Serve to shut down for an update. It never blocks
// and only the first call counts.
func (d *Daemon) RequestUpdateHandoff() bool {
	if d == nil {
		return false
	}
	accepted := false
	d.updateHandoffOnce.Do(func() {
		select {
		case d.updateHandoff <- struct{}{}:
			accepted = true
		default:
		}
	})
	return accepted
}

// UpdateStateFiles are the controller state files an update copies aside
// before the swap and puts back on rollback, and the one it discards.
func UpdateStateFiles(cfg Config) (files, discard []string) {
	db := filepath.Base(cfg.DBPath())
	return []string{db, db + "-wal", filepath.Base(secrets.DefaultPath(cfg.DataDir))}, []string{db + "-shm"}
}

// OnUpdateTrial reports whether this daemon is a new version still being
// health-checked by the old one. While it is, it answers /healthz only.
func (d *Daemon) OnUpdateTrial() bool { return d != nil && d.updateTrial.Load() }

// AcceptUpdateTrial ends the trial once the old controller has recorded the
// new version as healthy: the API opens and the outcome is audited. The
// caller then starts the fleet workers.
func (d *Daemon) AcceptUpdateTrial(ctx context.Context) error {
	d.updateTrial.Store(false)
	return d.recordUpdateOutcome(ctx, "")
}

// trialGate refuses everything but /healthz while on trial, so the new
// version takes no sign-in, API call or change before it is accepted.
func (d *Daemon) trialGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.updateTrial.Load() && (r.URL.Path != "/healthz" || r.Method != http.MethodGet && r.Method != http.MethodHead) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "The controller is finishing an update; try again shortly.", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// recordUpdateOutcome writes the last update's outcome to the audit log
// once, keyed by update ID, so a crash between writing the row and marking
// the journal does not record it twice.
func (d *Daemon) recordUpdateOutcome(ctx context.Context, trialID string) error {
	outcome, err := updates.ReconcileAtStartup(d.Config.DataDir, d.Config.Version, trialID, time.Now())
	if err != nil {
		if errors.Is(err, updates.ErrRollbackPending) {
			return err
		}
		d.Log.Error("could not read the controller update journal", "err", err)
		return nil
	}
	if outcome.Event == "" {
		return nil
	}
	j := outcome.Journal
	severity := "info"
	switch j.State {
	case updates.JournalRolledBack, updates.JournalFailed, updates.JournalInterrupted:
		severity = "warning"
	}
	detail := map[string]any{
		"update_id": j.ID, "from_version": j.FromVersion, "to_tag": j.ToTag, "state": string(j.State),
		"running_version": d.Config.Version, "actor_admin_id": j.ActorAdminID, "actor_username": j.ActorUsername,
	}
	if j.ReasonCode != "" {
		detail["reason_code"], detail["reason"] = j.ReasonCode, j.Reason
	}
	if _, err := d.Store.LogEventOnce(ctx, store.Event{Category: "audit", Severity: severity, Event: outcome.Event, Detail: detail},
		"update_id", j.ID); err != nil {
		return err
	}
	if j.State == updates.JournalRolledBack {
		d.Log.Warn("the last controller update was rolled back", "to", j.ToTag, "reason", j.Reason)
	}
	if err := updates.MarkAudited(d.Config.DataDir, j.ID); err != nil {
		return err
	}
	updates.PruneBackups(d.Config.DataDir, j.BackupFile)
	return nil
}
