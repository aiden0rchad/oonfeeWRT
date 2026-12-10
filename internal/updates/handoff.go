package updates

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/processlock"
)

const (
	// HealthTimeout bounds how long a new version has to come up healthy.
	HealthTimeout = 2 * time.Minute
	// SettleTime is how long it must then stay healthy and running.
	SettleTime = 10 * time.Second
	// childStopGrace is how long a failed new version gets to stop on SIGTERM
	// before its process group is killed.
	childStopGrace = 20 * time.Second
	// dataDirWait bounds how long startup recovery waits for an orphaned new
	// version to notice its parent is gone and let go of the data directory.
	dataDirWait = 60 * time.Second

	EnvTrial       = "OONFEE_UPDATE_TRIAL"
	EnvReadyFD     = "OONFEE_UPDATE_READY_FD"
	PreviousSuffix = ".previous"
	// TrialHeader is set on /healthz by a new version on trial; the old
	// controller only counts a health answer that carries its update ID.
	TrialHeader = "X-Oonfee-Update-Trial"
	readyFD     = 3 // child to parent: "ready <version> <listen address>"
	lifelineFD  = 4 // parent to child: "accept", or end of file when the parent is gone
	acceptLine  = "accept\n"
)

// Handoff runs in the old controller's process after its daemon has shut
// down cleanly (database closed, port released, process lock dropped). It is
// the old, known-good code throughout:
//
//  1. copy the controller database and keyring aside, and record durably
//     that a swap is about to happen (state "swapping"), so a crash from here
//     on is undone by RecoverInterrupted at the next start;
//  2. keep the old executable beside the new one (<exe>.previous) and rename
//     the verified new executable over <exe>, which is atomic;
//  3. record the trial, then start the new version as a child in its own
//     process group. On trial it answers /healthz only and starts no fleet
//     work, integration or router call. It must report its version and
//     listening address, pass /healthz there, and stay healthy for
//     SettleTime, all within HealthTimeout;
//  4. healthy: record completion durably, then accept the trial, which lets
//     the new version start its normal work; stay as a small parent that
//     passes signals to it and exits with its status, so a service manager
//     sees the same process. The new version stops if this parent goes away;
//  5. not healthy: stop its whole process group, put the old executable and
//     the copied database back, record why, and let the old controller open
//     again in this process.
type Handoff struct {
	DataDir string
	Args    []string
	Env     []string
	// Files are the controller state files (relative to DataDir) copied before
	// the swap and put back on rollback; one missing at snapshot time is
	// removed on rollback. Discard is removed on rollback (SQLite's -shm).
	Files   []string
	Discard []string
	// Running is the executable this process was started from, taken at
	// start. The swap refuses to go on if <exe> is no longer that file.
	Running os.FileInfo
	// Probe checks /healthz at the address the new version reported and
	// requires the trial header to equal id.
	Probe func(addr, id string) error
	Log   *slog.Logger

	HealthTimeout time.Duration
	Settle        time.Duration
	StopGrace     time.Duration
	ProbeEvery    time.Duration
	Now           func() time.Time
}

// Outcome tells the caller what to do next. Reopen: open the old controller
// again in this process. Otherwise exit with ExitCode (the new version's,
// when this process was its parent).
type Outcome struct {
	Reopen   bool
	ExitCode int
	Err      error
}

type child struct {
	cmd   *exec.Cmd
	done  chan struct{}
	ready <-chan readyReport
	// life is the write end of the lifeline. Holding it open keeps the new
	// version running; writing acceptLine ends its trial.
	life *os.File
}

type readyReport struct {
	version, addr string
}

type verdict struct {
	ok     bool
	stop   bool
	code   string
	reason string
}

func (h *Handoff) defaults() {
	if h.HealthTimeout <= 0 {
		h.HealthTimeout = HealthTimeout
	}
	if h.Settle <= 0 {
		h.Settle = SettleTime
	}
	if h.StopGrace <= 0 {
		h.StopGrace = childStopGrace
	}
	if h.ProbeEvery <= 0 {
		h.ProbeEvery = 500 * time.Millisecond
	}
	if h.Now == nil {
		h.Now = time.Now
	}
	if h.Log == nil {
		h.Log = slog.Default()
	}
}

// Run performs the handoff described on Handoff.
func (h *Handoff) Run(ctx context.Context) Outcome {
	h.defaults()
	j, ok, err := ReadJournal(h.DataDir)
	if err != nil {
		return Outcome{Reopen: true, Err: err}
	}
	if !ok || j.State != JournalStaged {
		return Outcome{Reopen: true, Err: errors.New("updates: no staged update to hand off to")}
	}
	fail := func(code, reason string) Outcome {
		RemoveStaged(j.Staged, j.Executable)
		_ = os.RemoveAll(filepath.Join(Dir(h.DataDir), rollbackDirName))
		h.finish(&j, JournalFailed, code, reason)
		h.Log.Error("controller update stopped before the new version ran; the old version continues", "reason", reason)
		return Outcome{Reopen: true}
	}
	if err := checkStaged(j.Staged, j.StagedSHA256); err != nil {
		return fail("staged_changed", "The verified new executable changed on disk before it could be swapped in, so it was not used.")
	}
	// Fail closed: without the identity captured at startup there is no way
	// to tell that the file at the executable path is still this program.
	if h.Running == nil {
		return fail("executable_changed", "The controller couldn't identify its own executable, so the update didn't swap it.")
	}
	if info, err := os.Lstat(j.Executable); err != nil || !sameExecutable(info, h.Running) {
		return fail("executable_changed", "The controller's executable was replaced by something else while it ran, so the update didn't swap it.")
	}
	fromSum, err := fileSHA256(j.Executable)
	if err != nil {
		return fail("executable_changed", "The controller couldn't read its own executable, so the update didn't swap it.")
	}
	snapshot, err := h.snapshot()
	if err != nil {
		return fail("snapshot_failed", "The controller couldn't copy its database aside before the swap, so it did not swap.")
	}
	j.Snapshot, j.State, j.FromSHA256 = snapshot, JournalSwapping, fromSum
	if err := WriteJournal(h.DataDir, j); err != nil {
		return fail("journal_failed", "The controller couldn't record that it was about to swap, so it did not swap.")
	}
	replaced, err := swapIn(j.Executable, j.Previous, j.Staged)
	if err != nil && !replaced {
		return fail("swap_failed", "The controller couldn't swap in the new executable. The old executable is unchanged.")
	}
	if err != nil {
		return h.rollback(j, "swap_failed", fmt.Sprintf("The new executable was put in place but the swap couldn't be made durable, so the controller went back to %s.", j.FromVersion), false)
	}
	// Recorded before the child starts, so a new version that reads the
	// journal always finds itself on trial.
	j.State = JournalTrial
	if err := WriteJournal(h.DataDir, j); err != nil {
		return h.rollback(j, "journal_failed", "The controller couldn't record the trial start, so it put the old version back.", false)
	}
	h.Log.Info("controller update: new executable in place; starting it on trial", "to", j.ToTag, "previous", j.Previous)

	c, err := h.start(j)
	if err != nil {
		return h.rollback(j, "start_failed", fmt.Sprintf("%s could not be started at all, so the controller went back to %s.", j.ToTag, j.FromVersion), false)
	}
	v := h.watch(ctx, j, c)
	if !v.ok {
		h.stop(c)
		return h.rollback(j, v.code, v.reason+fmt.Sprintf(" The controller went back to %s on its own.", j.FromVersion), v.stop)
	}
	finished := h.Now().UTC()
	done := j
	done.State, done.FinishedAt, done.AuditRecorded = JournalCompleted, &finished, false
	if err := WriteJournal(h.DataDir, done); err != nil {
		h.stop(c)
		return h.rollback(j, "journal_failed", fmt.Sprintf("%s came up healthy but the controller couldn't record that, so it went back to %s.", j.ToTag, j.FromVersion), false)
	}
	if _, err := io.WriteString(c.life, acceptLine); err != nil {
		// The new version stopped between the last probe and now: it was
		// never accepted, so it is not kept. rollback overwrites "completed".
		h.stop(c)
		return h.rollback(j, "exited", fmt.Sprintf("%s stopped just as it was being accepted. The controller went back to %s on its own.", j.ToTag, j.FromVersion), false)
	}
	_ = os.RemoveAll(filepath.Join(Dir(h.DataDir), rollbackDirName))
	h.Log.Info("controller update: the new version is healthy; this process now only passes signals to it",
		"to", j.ToTag, "pid", c.cmd.Process.Pid)
	return Outcome{ExitCode: supervise(c)}
}

// finish records a terminal outcome and reports whether it is durable.
func (h *Handoff) finish(j *Journal, state JournalState, code, reason string) bool {
	finished := h.Now().UTC()
	j.State, j.FinishedAt, j.ReasonCode, j.Reason, j.AuditRecorded = state, &finished, code, reason, false
	if err := WriteJournal(h.DataDir, *j); err != nil {
		h.Log.Error("controller update: could not record the outcome", "state", state, "err", err)
		return false
	}
	return true
}

func (h *Handoff) start(j Journal) (*child, error) {
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	lifeR, lifeW, err := os.Pipe()
	if err != nil {
		readyR.Close()
		readyW.Close()
		return nil, err
	}
	cmd := exec.Command(j.Executable, h.Args...)
	env := make([]string, 0, len(h.Env)+2)
	for _, kv := range h.Env {
		if strings.HasPrefix(kv, EnvTrial+"=") || strings.HasPrefix(kv, EnvReadyFD+"=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, EnvTrial+"="+j.ID, fmt.Sprintf("%s=%d", EnvReadyFD, readyFD))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{readyW, lifeR}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		readyR.Close()
		readyW.Close()
		lifeR.Close()
		lifeW.Close()
		return nil, err
	}
	readyW.Close()
	lifeR.Close()
	ready := make(chan readyReport, 1)
	c := &child{cmd: cmd, done: make(chan struct{}), ready: ready, life: lifeW}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	go func() {
		defer readyR.Close()
		defer close(ready)
		line, err := bufio.NewReader(io.LimitReader(readyR, 512)).ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(strings.TrimSuffix(line, "\n"))
		if len(fields) == 3 && fields[0] == "ready" {
			ready <- readyReport{version: fields[1], addr: fields[2]}
		} else if len(fields) >= 2 && fields[0] == "ready" {
			ready <- readyReport{version: fields[1]}
		}
	}()
	return c, nil
}

func (h *Handoff) watch(ctx context.Context, j Journal, c *child) verdict {
	tag := j.ToTag
	deadline := time.NewTimer(h.HealthTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(h.ProbeEvery)
	defer tick.Stop()
	ready := c.ready
	addr := ""
	var healthySince time.Time
	for {
		select {
		case <-ctx.Done():
			return verdict{stop: true, code: "stopped", reason: fmt.Sprintf("The controller was asked to stop while %s was being checked.", tag)}
		case <-c.done:
			return verdict{code: "exited", reason: fmt.Sprintf("%s stopped during startup (%s) before it came up healthy.", tag, exitText(c))}
		case r, open := <-ready:
			ready = nil
			if !open {
				continue
			}
			if r.version != tag {
				return verdict{code: "wrong_version", reason: fmt.Sprintf("The new executable reports version %q, not %s.", clip(r.version, 64), tag)}
			}
			if r.addr == "" {
				return verdict{code: "no_address", reason: fmt.Sprintf("%s didn't report where it is listening.", tag)}
			}
			addr = r.addr
		case <-tick.C:
			if addr == "" {
				continue
			}
			if h.Probe(addr, j.ID) != nil {
				healthySince = time.Time{}
				continue
			}
			now := h.Now()
			if healthySince.IsZero() {
				healthySince = now
			} else if now.Sub(healthySince) >= h.Settle {
				return verdict{ok: true}
			}
		case <-deadline.C:
			return verdict{code: "health_timeout", reason: fmt.Sprintf("%s didn't come up healthy within %s.", tag, h.HealthTimeout)}
		}
	}
}

func exitText(c *child) string {
	if c.cmd.ProcessState == nil {
		return "unknown status"
	}
	return c.cmd.ProcessState.String()
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// stop ends the new version's whole process group: SIGTERM, then SIGKILL
// after StopGrace. Closing the lifeline also tells it to stop.
func (h *Handoff) stop(c *child) {
	_ = c.life.Close()
	pgid := c.cmd.Process.Pid
	select {
	case <-c.done:
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return
	default:
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	timer := time.NewTimer(h.StopGrace)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	<-c.done
}

func (h *Handoff) rollback(j Journal, code, reason string, stop bool) Outcome {
	if err := putBack(h.DataDir, j, h.Files, h.Discard); err != nil {
		// Not terminal: the journal stays in swapping or trial with the
		// snapshot kept, so the next start retries the rollback before it
		// opens anything.
		j.ReasonCode, j.Reason = "rollback_failed", reason+" "+err.Error()
		if werr := WriteJournal(h.DataDir, j); werr != nil {
			h.Log.Error("controller update: could not record the failed rollback", "err", werr)
		}
		h.Log.Error("controller update: rollback failed; the next start tries again", "reason", j.Reason)
		return Outcome{ExitCode: 1, Err: err}
	}
	if !h.finish(&j, JournalRolledBack, code, reason) {
		// The files are back but the outcome isn't recorded: don't open state
		// on an unrecorded outcome. The journal still says swapping or trial
		// with the snapshot kept, so the next start finishes the rollback.
		return Outcome{ExitCode: 1, Err: errors.New("updates: the rollback could not be recorded; the next start finishes it")}
	}
	_ = os.RemoveAll(filepath.Join(Dir(h.DataDir), rollbackDirName))
	h.Log.Error("controller update rolled back; the previous version continues", "reason", reason)
	if stop {
		return Outcome{}
	}
	return Outcome{Reopen: true}
}

// putBack restores the old executable and the pre-swap copies of the state
// files. It is idempotent, so recovery can run it again after a crash part
// way through. The journal is left as it was; the caller records the outcome.
func putBack(dataDir string, j Journal, files, discard []string) error {
	// Put the old executable back unless it is still in place (a crash
	// before the rename), and only from a copy that is that same file.
	if sum, err := fileSHA256(j.Executable); err != nil || sum != j.FromSHA256 {
		if prev, err := fileSHA256(j.Previous); err != nil || prev != j.FromSHA256 {
			return fmt.Errorf("The copy of the old executable at %s is missing or changed: put %s back by hand.", j.Previous, j.FromVersion)
		}
		if err := restoreExecutable(j.Executable, j.Previous); err != nil {
			return fmt.Errorf("Putting the old executable back failed too: start %s by hand.", j.Previous)
		}
	}
	if err := restoreSnapshot(dataDir, j.Snapshot, files, discard); err != nil {
		return errors.New("The old executable is back, but restoring the pre-update database failed: restore the portable backup taken before the update.")
	}
	RemoveStaged(j.Staged, j.Executable)
	// The snapshot stays until the caller has durably recorded the outcome.
	return nil
}

// supervise passes signals to the new version and returns its exit status.
func supervise(c *child) int {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	for {
		select {
		case s := <-signals:
			_ = c.cmd.Process.Signal(s)
		case <-c.done:
			code := c.cmd.ProcessState.ExitCode()
			if code < 0 {
				code = 1
			}
			return code
		}
	}
}

func (h *Handoff) snapshot() ([]SnapshotFile, error) {
	dir := filepath.Join(Dir(h.DataDir), rollbackDirName)
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(Dir(h.DataDir)); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	var out []SnapshotFile
	for _, name := range h.Files {
		source := filepath.Join(h.DataDir, name)
		info, err := os.Lstat(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("updates: %s is not a regular file", name)
		}
		sum, size, err := copyFileDurable(source, filepath.Join(dir, name), 0o600)
		if err != nil {
			return nil, err
		}
		out = append(out, SnapshotFile{Name: name, Size: size, SHA256: sum})
	}
	return out, syncDir(dir)
}

func restoreSnapshot(dataDir string, files []SnapshotFile, names, discard []string) error {
	dir := filepath.Join(Dir(dataDir), rollbackDirName)
	saved := map[string]SnapshotFile{}
	for _, f := range files {
		saved[f.Name] = f
	}
	for _, name := range names {
		target := filepath.Join(dataDir, name)
		f, ok := saved[name]
		if !ok {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		tmp := filepath.Join(dataDir, "."+name+".update-restore")
		sum, _, err := copyFileDurable(filepath.Join(dir, name), tmp, 0o600)
		if err != nil {
			return err
		}
		if sum != f.SHA256 {
			os.Remove(tmp)
			return fmt.Errorf("updates: the copy of %s changed", name)
		}
		if err := os.Rename(tmp, target); err != nil {
			return err
		}
	}
	for _, name := range discard {
		if err := os.Remove(filepath.Join(dataDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return syncDir(dataDir)
}

// checkStaged requires the staged executable to be a regular file (not a
// link), owned by this user, writable by nobody else, and still the bytes
// that were verified.
func checkStaged(path, want string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		return errors.New("updates: staged executable is not a private regular file")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return errors.New("updates: staged executable is owned by another user")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("updates: staged executable changed")
	}
	return nil
}

// syncSwappedDir makes the rename of the new executable durable; a variable
// so tests can make it fail after the rename.
var syncSwappedDir = syncDir

// swapIn keeps the old executable as previous (a hard link where possible,
// so it is the very file that was running) and renames staged over exe.
// replaced reports whether exe now names the new executable, which decides
// whether a failure needs a rollback.
func swapIn(exe, previous, staged string) (replaced bool, err error) {
	if err := keepCopy(exe, previous); err != nil {
		return false, err
	}
	if err := syncDir(filepath.Dir(exe)); err != nil {
		return false, err
	}
	if err := os.Rename(staged, exe); err != nil {
		return false, err
	}
	return true, syncSwappedDir(filepath.Dir(exe))
}

// restoreExecutable puts previous back over exe. It is a no-op when exe
// already is previous, so running it twice is safe.
func restoreExecutable(exe, previous string) error {
	if a, err := os.Lstat(exe); err == nil {
		if b, err := os.Lstat(previous); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	tmp := exe + ".rollback-tmp"
	if err := linkOrCopy(previous, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, exe); err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Dir(exe))
}

func keepCopy(source, target string) error {
	// Already the same file (after a rollback, previous is a link to exe):
	// renaming one link over another of the same inode does nothing and
	// would leave the temporary link behind.
	if a, err := os.Lstat(source); err == nil {
		if b, err := os.Lstat(target); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	tmp := target + ".tmp"
	if err := linkOrCopy(source, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func linkOrCopy(source, target string) error {
	_ = os.Remove(target)
	if err := os.Link(source, target); err == nil {
		return nil
	}
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	_, _, err = copyFileDurable(source, target, info.Mode().Perm())
	return err
}

func copyFileDurable(source, target string, mode os.FileMode) (string, int64, error) {
	in, err := os.Open(source)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(target)
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// RecoveryOutcome says what startup recovery did. Reexec: the executable on
// disk is now the old version and this process is not it, so the caller must
// exec it before opening any state.
type RecoveryOutcome struct {
	Recovered bool
	Reexec    bool
	Journal   Journal
}

// RecoverInterrupted runs before a starting controller (old or new code)
// opens its data directory, when it is not itself a new version on trial. An
// update left in "swapping" or "trial" means the controller stopped in the
// middle of a swap or a health check (power loss, SIGKILL of the parent):
// the old executable and the pre-swap database are put back, the journal says
// rolled back, and if this process is the new version it asks to be replaced
// by the old one. It waits for an orphaned new version, which stops when its
// parent's lifeline closes, to release the data directory first.
func RecoverInterrupted(dataDir, runningVersion string, files, discard []string, log *slog.Logger) (RecoveryOutcome, error) {
	j, ok, err := ReadJournal(dataDir)
	if err != nil || !ok {
		return RecoveryOutcome{}, err
	}
	if j.State.Terminal() {
		_ = os.RemoveAll(filepath.Join(Dir(dataDir), rollbackDirName))
		return RecoveryOutcome{}, nil
	}
	if j.State != JournalSwapping && j.State != JournalTrial {
		return RecoveryOutcome{}, nil
	}
	lock, err := acquireWithin(dataDir, dataDirWait)
	if err != nil {
		return RecoveryOutcome{}, fmt.Errorf("updates: recover interrupted update: %w", err)
	}
	defer lock.Close()
	// Another process may have finished or rolled back while this one waited.
	if j, ok, err = ReadJournal(dataDir); err != nil || !ok || (j.State != JournalSwapping && j.State != JournalTrial) {
		return RecoveryOutcome{}, err
	}
	if err := putBack(dataDir, j, files, discard); err != nil {
		// Left in swapping or trial with the snapshot, so every start tries
		// again instead of opening a half-restored data directory.
		j.ReasonCode, j.Reason = "rollback_failed", "The controller stopped in the middle of the update. "+err.Error()
		_ = WriteJournal(dataDir, j)
		return RecoveryOutcome{Journal: j}, errors.New("updates: " + j.Reason)
	}
	finished := time.Now().UTC()
	j.State, j.FinishedAt, j.ReasonCode, j.AuditRecorded = JournalRolledBack, &finished, "interrupted", false
	j.Reason = fmt.Sprintf("The controller stopped in the middle of the update to %s, before the new version was confirmed healthy. "+
		"At the next start it put %s and its database back on its own.", j.ToTag, j.FromVersion)
	if err := WriteJournal(dataDir, j); err != nil {
		return RecoveryOutcome{Journal: j}, err
	}
	_ = os.RemoveAll(filepath.Join(Dir(dataDir), rollbackDirName))
	if log != nil {
		log.Warn("recovered an interrupted controller update; the previous version is back", "to", j.ToTag, "from", j.FromVersion)
	}
	return RecoveryOutcome{Recovered: true, Reexec: runningVersion != j.FromVersion, Journal: j}, nil
}

func acquireWithin(dataDir string, wait time.Duration) (*processlock.Lock, error) {
	deadline := time.Now().Add(wait)
	for {
		lock, err := processlock.Acquire(dataDir)
		if err == nil || !errors.Is(err, processlock.ErrInUse) || time.Now().After(deadline) {
			return lock, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// Trial is this process's side of a handoff when it is a new version under
// trial: it reports readiness to the old controller and learns whether it
// was accepted.
type Trial struct {
	ID    string
	ready *os.File
	life  *os.File
	once  sync.Once
}

// TrialFromEnv is called first thing by a starting controller. It returns
// nil unless this process is a new version under trial. Either way the trial
// variables are removed from the environment so nothing this process starts
// inherits them.
func TrialFromEnv() *Trial {
	id, fd := os.Getenv(EnvTrial), os.Getenv(EnvReadyFD)
	_ = os.Unsetenv(EnvTrial)
	_ = os.Unsetenv(EnvReadyFD)
	if id == "" || fd != fmt.Sprint(readyFD) {
		return nil
	}
	return &Trial{ID: id, ready: os.NewFile(readyFD, "update-ready"), life: os.NewFile(lifelineFD, "update-lifeline")}
}

// Ready reports, once, that this version opened its state and listens at addr.
func (t *Trial) Ready(version, addr string) {
	t.once.Do(func() {
		_, _ = fmt.Fprintf(t.ready, "ready %s %s\n", version, addr)
		_ = t.ready.Close()
	})
}

// Watch reads the lifeline in the background. accept runs once when the old
// controller accepts the trial; gone runs when the lifeline closes, before
// or after acceptance, because without its parent this version stops.
func (t *Trial) Watch(accept, gone func()) {
	go func() {
		defer t.life.Close()
		r := bufio.NewReader(t.life)
		line, err := r.ReadString('\n')
		if err == nil && line == acceptLine {
			accept()
			_, _ = io.Copy(io.Discard, r)
		}
		gone()
	}()
}

// sameExecutable reports whether now is still the file running was taken from.
// The inode alone does not say so: a filesystem hands a freed inode number to
// the next file created, so an executable deleted and replaced can compare as
// the same file (it did on Linux). Size and modification time must match too.
func sameExecutable(now, running os.FileInfo) bool {
	return os.SameFile(now, running) && now.Size() == running.Size() &&
		now.ModTime().Equal(running.ModTime())
}
