package updates

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The journal is the one durable record of an update in progress or just
// finished. It lives in the data directory, so it survives the restart, the
// swap and a rollback, and it is what the Updates screen and the audit log
// read afterwards.
const (
	updatesDirName  = "updates"
	journalFileName = "journal.json"
	rollbackDirName = "rollback"
	backupsDirName  = "backups"
)

type JournalState string

const (
	JournalStaged      JournalState = "staged"      // verified, backed up, waiting for the old controller to stop
	JournalSwapping    JournalState = "swapping"    // database copied aside; the executable is being swapped
	JournalTrial       JournalState = "trial"       // the new executable is in place, starting and being health-checked
	JournalCompleted   JournalState = "completed"   // the new version came up healthy
	JournalRolledBack  JournalState = "rolled_back" // the new version did not, or the swap was interrupted; the old one is back
	JournalFailed      JournalState = "failed"      // stopped before the new version ran, or a rollback failed; see Reason
	JournalInterrupted JournalState = "interrupted" // the controller restarted before the swap began; the old version kept running
)

// Terminal reports whether the update has finished one way or another.
func (s JournalState) Terminal() bool {
	switch s {
	case JournalCompleted, JournalRolledBack, JournalFailed, JournalInterrupted:
		return true
	}
	return false
}

// SnapshotFile is one controller file copied before the swap so a rollback
// can put the database back the way the old version left it.
type SnapshotFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Journal struct {
	ID             string         `json:"id"`
	State          JournalState   `json:"state"`
	FromVersion    string         `json:"from_version"`
	ToTag          string         `json:"to_tag"`
	Executable     string         `json:"executable"`
	Previous       string         `json:"previous"`
	FromSHA256     string         `json:"from_sha256,omitempty"` // the executable that was running, recorded before the swap
	Staged         string         `json:"staged"`
	StagedSHA256   string         `json:"staged_sha256"`
	ArchiveName    string         `json:"archive_name"`
	ArchiveSHA256  string         `json:"archive_sha256"`
	KeyFingerprint string         `json:"key_fingerprint"`
	Source         string         `json:"source"`
	BackupFile     string         `json:"backup_file"`
	BackupSHA256   string         `json:"backup_sha256"`
	ActorAdminID   int64          `json:"actor_admin_id"`
	ActorUsername  string         `json:"actor_username"`
	StartedAt      time.Time      `json:"started_at"`
	FinishedAt     *time.Time     `json:"finished_at,omitempty"`
	ReasonCode     string         `json:"reason_code,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	ChildPID       int            `json:"child_pid,omitempty"`
	Snapshot       []SnapshotFile `json:"snapshot,omitempty"`
	AuditRecorded  bool           `json:"audit_recorded"`
}

// Dir is the private update folder inside the data directory.
func Dir(dataDir string) string { return filepath.Join(dataDir, updatesDirName) }

// BackupsDir holds the portable backups taken before each update. They are
// kept across restarts, unlike Backup & Restore exports.
func BackupsDir(dataDir string) string { return filepath.Join(Dir(dataDir), backupsDirName) }

// BackupsKept is how many pre-update backups PruneBackups leaves.
const BackupsKept = 3

// PruneBackups removes all but the newest BackupsKept pre-update backups,
// never keep (the backup the last update's receipt names), whatever its
// mtime. It runs only once an update's outcome is recorded, so a backup an
// unfinished update might still need is never removed.
func PruneBackups(dataDir, keep string) {
	dir := BackupsDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type backup struct {
		path string
		mod  time.Time
	}
	var found []backup
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "before-update-") || !strings.HasSuffix(name, ".oowrtbak") ||
			filepath.Join(dir, name) == filepath.Clean(keep) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			found = append(found, backup{filepath.Join(dir, name), info.ModTime()})
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].mod.After(found[j].mod) })
	kept := BackupsKept
	if keep != "" {
		kept--
	}
	for i := max(kept, 0); i < len(found); i++ {
		_ = os.Remove(found[i].path)
	}
}

func journalPath(dataDir string) string { return filepath.Join(Dir(dataDir), journalFileName) }

// ReadJournal returns the journal, or ok=false when there is none.
func ReadJournal(dataDir string) (Journal, bool, error) {
	raw, err := os.ReadFile(journalPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return Journal{}, false, nil
	}
	if err != nil {
		return Journal{}, false, fmt.Errorf("updates: read journal: %w", err)
	}
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil || j.ID == "" || j.State == "" {
		return Journal{}, false, errors.New("updates: the update journal is unreadable")
	}
	return j, true, nil
}

// WriteJournal replaces the journal atomically and durably.
func WriteJournal(dataDir string, j Journal) error {
	dir := Dir(dataDir)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, journalFileName, raw)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("updates: create %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("updates: %s is not a private directory", dir)
	}
	return os.Chmod(dir, 0o700)
}

func writeFileAtomic(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return fmt.Errorf("updates: write %s: %w", name, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("updates: write %s: %w", name, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("updates: publish %s: %w", name, err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// StartupOutcome is what a starting controller has to record about the last
// update. Event is empty when there is nothing to record.
type StartupOutcome struct {
	Journal Journal
	Event   string
}

// ErrRollbackPending means the journal says an update is mid-swap or on
// trial, so no state may be opened until RecoverInterrupted finishes it.
var ErrRollbackPending = errors.New("updates: an interrupted update has not been rolled back yet")

// ReconcileAtStartup runs when a controller opens its data directory, after
// RecoverInterrupted.
//
//   - A new version on trial (trialID set) records nothing: if it is rolled
//     back, the database it opened is replaced, so nothing it wrote counts.
//     It records the outcome after it is accepted.
//   - An update left staged means the old controller stopped before the
//     swap began: it is marked interrupted.
//   - A finished update not yet in the audit log is returned for recording;
//     the caller writes the audit entry idempotently, then calls MarkAudited.
func ReconcileAtStartup(dataDir, runningVersion, trialID string, now time.Time) (StartupOutcome, error) {
	if trialID != "" {
		return StartupOutcome{}, nil
	}
	j, ok, err := ReadJournal(dataDir)
	if err != nil || !ok {
		return StartupOutcome{}, err
	}
	if j.State == JournalSwapping || j.State == JournalTrial {
		// Only RecoverInterrupted, under the lock, may finish these; calling
		// it "interrupted" here would delete what the rollback still needs.
		return StartupOutcome{}, fmt.Errorf("%w: the update to %s is still %s; restart the controller so it can finish the rollback", ErrRollbackPending, j.ToTag, j.State)
	}
	if !j.State.Terminal() {
		RemoveStaged(j.Staged, j.Executable)
		finished := now.UTC()
		j.State, j.FinishedAt = JournalInterrupted, &finished
		j.ReasonCode = "interrupted"
		j.Reason = fmt.Sprintf("The controller stopped before the swap began and was started again outside the update. It is still running %s.", runningVersion)
		j.AuditRecorded = false
		if err := WriteJournal(dataDir, j); err != nil {
			return StartupOutcome{}, err
		}
	}
	if j.AuditRecorded {
		return StartupOutcome{Journal: j}, nil
	}
	return StartupOutcome{Journal: j, Event: "controller.update." + string(j.State)}, nil
}

// MarkAudited records that the journal's outcome is in the audit log, so it is
// written there once.
func MarkAudited(dataDir, id string) error {
	j, ok, err := ReadJournal(dataDir)
	if err != nil || !ok || j.ID != id || j.AuditRecorded {
		return err
	}
	j.AuditRecorded = true
	return WriteJournal(dataDir, j)
}
