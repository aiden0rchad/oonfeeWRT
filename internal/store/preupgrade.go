package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PreUpgradeDirName is the folder inside the data directory that holds the
// safety copies taken before a schema upgrade.
const PreUpgradeDirName = "pre-upgrade"

// preUpgradeKeep is how many safety copies stay on disk.
const preUpgradeKeep = 3

const preUpgradeTempPrefix = ".tmp-"

var preUpgradeName = regexp.MustCompile(`^schema-\d+-to-\d+-(\d{8}T\d{6}Z)(?:-(\d+))?$`)

// PreUpgrade describes a safety copy that PreUpgradeCopy made.
type PreUpgrade struct {
	Dir  string // the finished folder; holds the database and the keyring copy
	From int    // schema version of the copied database
	To   int    // schema version this build migrates it to
}

// PreUpgradeCopy copies an existing database, and the keyring beside it, into
// <data dir>/pre-upgrade/ before Open migrates it. It does nothing, and returns
// nil, for a database that does not exist yet or is already at this build's
// schema version (a newer one is left for Open to refuse).
//
// It is a separate step from Open so that tools, restores and tests that open
// a store do not copy anything; the daemon calls it on its read-write path.
// The database is read through SQLite's online backup, which includes the WAL,
// so the copy is consistent while nothing else writes. The folder is built
// under a temporary name and renamed once every file is on disk, so a crash
// leaves either no folder or a complete one. Migration is one-way, so a failed
// copy is an error: the caller must not migrate.
func PreUpgradeCopy(ctx context.Context, driverName, dbPath, keyringPath string) (*PreUpgrade, error) {
	return preUpgradeCopy(ctx, driverName, dbPath, keyringPath, time.Now().UTC())
}

func preUpgradeCopy(ctx context.Context, driverName, dbPath, keyringPath string, now time.Time) (*PreUpgrade, error) {
	existing, err := existingDatabase(dbPath)
	if err != nil {
		return nil, err
	}
	if !existing {
		return nil, nil
	}
	current, err := schemaOfFile(ctx, driverName, dbPath)
	if err != nil {
		return nil, err
	}
	if current >= schemaVersion {
		return nil, nil
	}
	base := filepath.Join(filepath.Dir(dbPath), PreUpgradeDirName)
	fail := func(err error) (*PreUpgrade, error) {
		return nil, fmt.Errorf("store: the controller database is at schema v%d and this version migrates it to v%d, "+
			"but the safety copy could not be made, so the upgrade was stopped and nothing was changed. "+
			"It tried to write to %s and needs about %s of free space there: %w",
			current, schemaVersion, base, humanBytes(preUpgradeSize(dbPath, keyringPath)), err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return fail(err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		return fail(err)
	}
	// A temporary left by a crashed earlier start is never a usable copy.
	if err := removePreUpgradeTemps(base); err != nil {
		return fail(err)
	}
	tmp, err := os.MkdirTemp(base, preUpgradeTempPrefix)
	if err != nil {
		return fail(err)
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(tmp)
		}
	}()
	if err := os.Chmod(tmp, 0o700); err != nil {
		return fail(err)
	}
	if err := writePreUpgradeFiles(ctx, dbPath, keyringPath, tmp, current); err != nil {
		return fail(err)
	}
	if err := syncDirPath(tmp); err != nil {
		return fail(err)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	prefix := fmt.Sprintf("schema-%d-to-%d-%s", current, schemaVersion, stamp)
	final := filepath.Join(base, prefix)
	for n := 2; ; n++ {
		if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return fail(err)
		}
		if n > 99 {
			return fail(errors.New("too many copies in the same second"))
		}
		final = filepath.Join(base, prefix+"-"+strconv.Itoa(n))
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	done = true
	if err := syncDirPath(base); err != nil {
		return fail(err)
	}
	// Only now, with a new copy safe, drop the oldest ones. Failing to prune
	// must not fail the upgrade; the next start tries again.
	_ = prunePreUpgrade(base, preUpgradeKeep)
	return &PreUpgrade{Dir: final, From: current, To: schemaVersion}, nil
}

func writePreUpgradeFiles(ctx context.Context, dbPath, keyringPath, dir string, current int) error {
	src, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, filepath.Base(dbPath))
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := copyOnlineBackup(ctx, src, dst); err != nil {
		return err
	}
	// Fold the copy's WAL into one self-contained file, as BackupTo does.
	if err := normalizeBackupJournal(ctx, dst); err != nil {
		return err
	}
	if err := rejectBackupSidecars(dst); err != nil {
		return err
	}
	got, err := schemaOfFile(ctx, "sqlite", dst)
	if err != nil {
		return err
	}
	if got != current {
		return fmt.Errorf("copy is at schema v%d, expected v%d", got, current)
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return err
	}
	if err := syncBackupFile(dst); err != nil {
		return err
	}
	if keyringPath == "" {
		return nil
	}
	return copyPrivateFile(keyringPath, filepath.Join(dir, filepath.Base(keyringPath)))
}

// schemaOfFile reads a database's schema version without writing to it.
func schemaOfFile(ctx context.Context, driverName, path string) (int, error) {
	probe, err := openReadOnlySQL(ctx, driverName, path)
	if err != nil {
		return 0, err
	}
	defer probe.Close()
	var tables int
	if err := probe.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_version'`).Scan(&tables); err != nil {
		return 0, fmt.Errorf("store: inspect schema: %w", err)
	}
	if tables == 0 {
		return 0, nil
	}
	return currentSchema(ctx, probe)
}

// copyPrivateFile copies source to a new file target (mode 0600) and fsyncs it.
// A missing source is an error: the keyring is half of the recovery unit.
func copyPrivateFile(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func syncDirPath(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}

func removePreUpgradeTemps(base string) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), preUpgradeTempPrefix) {
			if err := os.RemoveAll(filepath.Join(base, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// prunePreUpgrade keeps the newest keep copies, ordered by the timestamp in
// the folder name. Folders that do not match the naming are not ours; leave them.
func prunePreUpgrade(base string, keep int) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	type copyDir struct {
		name  string
		stamp string
		seq   int
	}
	var dirs []copyDir
	for _, e := range entries {
		m := preUpgradeName.FindStringSubmatch(e.Name())
		if m == nil || !e.IsDir() {
			continue
		}
		seq := 1
		if m[2] != "" {
			seq, _ = strconv.Atoi(m[2])
		}
		dirs = append(dirs, copyDir{e.Name(), m[1], seq})
	}
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i].stamp != dirs[j].stamp {
			return dirs[i].stamp < dirs[j].stamp
		}
		return dirs[i].seq < dirs[j].seq
	})
	var errs []error
	for len(dirs) > keep {
		errs = append(errs, os.RemoveAll(filepath.Join(base, dirs[0].name)))
		dirs = dirs[1:]
	}
	return errors.Join(errs...)
}

// preUpgradeSize estimates the room a copy needs: the database, its WAL, and
// the keyring. It is a figure for the error message only.
func preUpgradeSize(dbPath, keyringPath string) int64 {
	var total int64
	for _, p := range []string{dbPath, dbPath + "-wal", keyringPath} {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil {
			total += info.Size()
		}
	}
	return total
}

func humanBytes(n int64) string {
	const mib = 1 << 20
	if n < mib {
		return "1 MiB"
	}
	return fmt.Sprintf("%d MiB", (n+mib-1)/mib)
}
