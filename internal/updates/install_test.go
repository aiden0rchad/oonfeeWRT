package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeRelease is a local release server. Nothing here contacts the network.
type fakeRelease struct {
	files map[string][]byte // "<tag>/<name>"
	// truncate, when set for a name, sends a full Content-Length but only
	// half the body, then drops the connection.
	truncate map[string]bool
}

func (f *fakeRelease) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/releases/download/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, ok := f.files[rest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if f.truncate[rest] {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
		return
	}
	_, _ = w.Write(body)
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func releaseArchive(t *testing.T, version string, binary []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	prefix := strings.TrimSuffix(ArchiveName(version, runtime.GOOS, runtime.GOARCH), ".tar.gz")
	if err := tw.WriteHeader(&tar.Header{Name: prefix + "/oonfeewrtd", Mode: 0o755, Size: int64(len(binary)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write(binary)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// publish adds a release signed by priv, with manifestTag in the manifest
// (normally tag itself) and the archive listed with listedSum (normally its
// real SHA-256).
func (f *fakeRelease) publish(t *testing.T, priv ed25519.PrivateKey, tag, manifestTag string, archive []byte, listedSum string) {
	t.Helper()
	version := strings.TrimPrefix(manifestTag, "v")
	name := ArchiveName(version, runtime.GOOS, runtime.GOARCH)
	if listedSum == "" {
		sum := sha256.Sum256(archive)
		listedSum = hex.EncodeToString(sum[:])
	}
	manifest, _ := json.Marshal(Manifest{Format: ManifestFormat, FormatVersion: ManifestVersion, Tag: manifestTag,
		Artifacts: []Artifact{{Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH, Size: int64(len(archive)), SHA256: listedSum}}})
	signature, err := SignManifest(priv, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[tag+"/"+ManifestName] = manifest
	f.files[tag+"/"+SignatureName] = signature
	f.files[tag+"/"+ArchiveName(strings.TrimPrefix(manifestTag, "v"), runtime.GOOS, runtime.GOARCH)] = archive
}

func stagerFor(t *testing.T, server *httptest.Server, key ed25519.PublicKey) (*Stager, string) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "oonfeewrtd")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := ParseSourceOverride(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &Stager{Source: source, Key: key, Client: NewDownloadClient(source), Executable: exe,
		WorkDir: filepath.Join(dir, "work"), GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}, dir
}

// Only the executable may ever be left in the executable's folder.
func assertNothingStaged(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagedPrefix) {
			t.Fatalf("a staged executable was left behind: %s", e.Name())
		}
	}
	work, _ := os.ReadDir(filepath.Join(dir, "work"))
	if len(work) != 0 {
		t.Fatalf("a download was left behind: %v", work)
	}
}

func TestStagerRefusesEveryUnverifiedRelease(t *testing.T) {
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	good := releaseArchive(t, "0.2.0", []byte("new controller"))
	f := &fakeRelease{truncate: map[string]bool{}}
	f.publish(t, priv, "v0.2.0", "v0.2.0", good, "")
	f.publish(t, priv, "v0.2.1", "v0.2.1", good, strings.Repeat("0", 64))
	f.publish(t, otherPriv, "v0.2.2", "v0.2.2", good, "")
	f.publish(t, priv, "v0.2.3", "v0.1.0", good, "") // an old signed manifest served for a new tag
	f.publish(t, priv, "v0.2.4", "v0.2.4", good, "")
	f.truncate["v0.2.4/"+ArchiveName("0.2.4", runtime.GOOS, runtime.GOARCH)] = true
	f.publish(t, priv, "v0.2.5", "v0.2.5", good, "")
	f.files["v0.2.5/"+SignatureName] = []byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + "\n")
	f.publish(t, priv, "v0.0.9", "v0.0.9", good, "")
	server := httptest.NewServer(f)
	defer server.Close()

	for _, tc := range []struct {
		tag, want string
	}{
		{"v0.2.1", "checksum_mismatch"},
		{"v0.2.2", "signature_invalid"},
		{"v0.2.3", "tag_mismatch"},
		{"v0.2.4", "download_interrupted"},
		{"v0.2.5", "signature_invalid"},
		{"v0.0.9", "not_newer"},
		{"v0.1.0", "not_newer"},
		{"v0.2.9", "download_failed"},
	} {
		s, dir := stagerFor(t, server, pub)
		_, err := s.Run(context.Background(), tc.tag, "v0.1.0", nil)
		var ie *InstallError
		if !errors.As(err, &ie) || ie.Code != tc.want {
			t.Fatalf("%s: got %v, want %s", tc.tag, err, tc.want)
		}
		assertNothingStaged(t, dir)
		if got, _ := os.ReadFile(s.Executable); string(got) != "old" {
			t.Fatalf("%s: the running executable changed", tc.tag)
		}
	}

	s, dir := stagerFor(t, server, nil)
	if _, err := s.Run(context.Background(), "v0.2.0", "v0.1.0", nil); err == nil {
		t.Fatal("staged with no pinned key")
	}
	assertNothingStaged(t, dir)
}

func TestStagerStagesAVerifiedReleaseBesideTheExecutable(t *testing.T) {
	pub, priv := newKey(t)
	f := &fakeRelease{}
	f.publish(t, priv, "v0.2.0", "v0.2.0", releaseArchive(t, "0.2.0", []byte("new controller")), "")
	server := httptest.NewServer(f)
	defer server.Close()
	s, dir := stagerFor(t, server, pub)
	stage, err := s.Run(context.Background(), "v0.2.0", "v0.1.0-3-gabcdef1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(stage.BinaryPath) != dir {
		t.Fatalf("staged outside the executable's folder: %s", stage.BinaryPath)
	}
	got, _ := os.ReadFile(stage.BinaryPath)
	sum := sha256.Sum256(got)
	if string(got) != "new controller" || hex.EncodeToString(sum[:]) != stage.BinarySHA256 {
		t.Fatalf("staged %q", got)
	}
	if info, _ := os.Stat(stage.BinaryPath); info.Mode().Perm() != 0o755 {
		t.Fatalf("staged mode %v", info.Mode().Perm())
	}
}

func customArchive(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range headers {
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write(bytes.Repeat([]byte("x"), int(h.Size)))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestStagerRefusesUnusableArchivesAndRedirectsAway(t *testing.T) {
	pub, priv := newKey(t)
	prefix := strings.TrimSuffix(ArchiveName("0.3.0", runtime.GOOS, runtime.GOARCH), ".tar.gz")
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the stager connected to a host it was redirected to")
	}))
	defer elsewhere.Close()
	f := &fakeRelease{}
	f.publish(t, priv, "v0.3.0", "v0.3.0", customArchive(t,
		tar.Header{Name: prefix + "/oonfeewrtd", Typeflag: tar.TypeSymlink, Linkname: "/bin/sh"}), "")
	f.publish(t, priv, "v0.3.1", "v0.3.1", customArchive(t,
		tar.Header{Name: "../oonfeewrtd", Typeflag: tar.TypeReg, Mode: 0o755, Size: 4}), "")
	f.publish(t, priv, "v0.3.2", "v0.3.2", releaseArchive(t, "0.3.2", []byte("new")), "")
	// A signed manifest with no archive for this platform.
	manifest, _ := json.Marshal(Manifest{Format: ManifestFormat, FormatVersion: ManifestVersion, Tag: "v0.3.3",
		Artifacts: []Artifact{{Name: ArchiveName("0.3.3", "plan9", "mips"), OS: "plan9", Arch: "mips", Size: 1, SHA256: strings.Repeat("0", 64)}}})
	signature, _ := SignManifest(priv, manifest)
	f.files["v0.3.3/"+ManifestName], f.files["v0.3.3/"+SignatureName] = manifest, signature
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/releases/download/v0.3.2/") && strings.HasSuffix(r.URL.Path, ".tar.gz") {
			http.Redirect(w, r, elsewhere.URL+"/a.tar.gz", http.StatusFound)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer server.Close()

	for _, tc := range []struct{ tag, want string }{
		{"v0.3.0", "archive_invalid"},
		{"v0.3.1", "archive_invalid"},
		{"v0.3.2", "download_failed"},
		{"v0.3.3", "no_artifact"},
	} {
		s, dir := stagerFor(t, server, pub)
		_, err := s.Run(context.Background(), tc.tag, "v0.1.0", nil)
		var ie *InstallError
		if !errors.As(err, &ie) || ie.Code != tc.want {
			t.Fatalf("%s: got %v, want %s", tc.tag, err, tc.want)
		}
		assertNothingStaged(t, dir)
	}
}

func TestInstallerReadinessNamesTheFirstBlocker(t *testing.T) {
	pub, _ := newKey(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "oonfeewrtd")
	os.WriteFile(exe, []byte("x"), 0o755)
	available := Status{State: StateAvailable, UpdateAvailable: true, LatestTag: "v0.2.0"}
	base := Installer{InstallKind: "binary", Key: pub, CurrentVersion: "v0.1.0", Executable: exe,
		DataDir: dir, PassphraseFile: "/p", GOOS: "linux", GOARCH: "amd64"}
	for _, tc := range []struct {
		name   string
		mutate func(*Installer)
		status Status
		want   string
	}{
		{"container", func(in *Installer) { in.InstallKind = "container" }, available, "not_binary"},
		{"no key", func(in *Installer) { in.Key = nil }, available, "no_signing_key"},
		{"bad key", func(in *Installer) { in.Key, in.KeyProblem = nil, "bad" }, available, "bad_signing_key"},
		{"typed passphrase", func(in *Installer) { in.PassphraseFile = "" }, available, "interactive_passphrase"},
		{"windows", func(in *Installer) { in.GOOS = "windows" }, available, "unsupported_platform"},
		{"current", func(*Installer) {}, Status{State: StateCurrent}, "no_update"},
		{"downgrade", func(in *Installer) { in.CurrentVersion = "v0.3.0" }, available, "not_newer"},
		{"ready", func(*Installer) {}, available, ""},
	} {
		in := base
		tc.mutate(&in)
		got := in.Check(tc.status)
		if got.Code != tc.want || got.Ready != (tc.want == "") || !got.Ready && got.Reason == "" {
			t.Fatalf("%s: %+v", tc.name, got)
		}
	}
}

// --- handoff ---------------------------------------------------------------

const oldScript = "#!/bin/sh\necho old\n"

type handoffFixture struct {
	dir, data, exe string
	health         string
	h              *Handoff
}

// newHandoffFixture stages newScript as the new version. The fake probe
// passes once the script has touched $HEALTH_FILE, and only for the address
// the script reported and this update's ID.
func newHandoffFixture(t *testing.T, newScript string) *handoffFixture {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	os.MkdirAll(data, 0o700)
	exe := filepath.Join(dir, "oonfeewrtd")
	os.WriteFile(exe, []byte(oldScript), 0o755)
	os.WriteFile(filepath.Join(data, "db"), []byte("before"), 0o600)
	os.WriteFile(filepath.Join(data, "keyring.json"), []byte("keys"), 0o600)
	staged := filepath.Join(dir, stagedPrefix+"test")
	os.WriteFile(staged, []byte(newScript), 0o755)
	sum, _ := fileSHA256(staged)
	j := Journal{ID: "u1", State: JournalStaged, FromVersion: "v0.1.0", ToTag: "v0.2.0", Executable: exe,
		Previous: exe + PreviousSuffix, Staged: staged, StagedSHA256: sum, StartedAt: time.Now()}
	if err := WriteJournal(data, j); err != nil {
		t.Fatal(err)
	}
	running, _ := os.Lstat(exe)
	health := filepath.Join(dir, "healthy")
	f := &handoffFixture{dir: dir, data: data, exe: exe, health: health}
	f.h = &Handoff{DataDir: data, Env: append(os.Environ(), "HEALTH_FILE="+health, "DATA_DIR="+data),
		Files: []string{"db", "db-wal", "keyring.json"}, Discard: []string{"db-shm"}, Running: running,
		Probe: func(addr, id string) error {
			if addr != "127.0.0.1:18080" || id != "u1" {
				return errors.New("wrong listener")
			}
			_, err := os.Stat(health)
			return err
		},
		HealthTimeout: 3 * time.Second, Settle: 300 * time.Millisecond, StopGrace: time.Second, ProbeEvery: 50 * time.Millisecond}
	return f
}

func (f *handoffFixture) assertRolledBack(t *testing.T, out Outcome, code string) {
	t.Helper()
	if !out.Reopen || out.Err != nil {
		t.Fatalf("outcome %+v, want reopen", out)
	}
	if got, _ := os.ReadFile(f.exe); string(got) != oldScript {
		t.Fatalf("executable after rollback: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(f.data, "db")); string(got) != "before" {
		t.Fatalf("database after rollback: %q", got)
	}
	if _, err := os.Stat(filepath.Join(f.data, "db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a WAL the new version created survived the rollback")
	}
	j, _, _ := ReadJournal(f.data)
	if j.State != JournalRolledBack || j.ReasonCode != code || j.AuditRecorded || !strings.Contains(j.Reason, "v0.1.0") {
		t.Fatalf("journal %+v", j)
	}
	if _, err := os.Stat(filepath.Join(Dir(f.data), rollbackDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the pre-swap copy was left behind after the rollback")
	}
}

func TestHandoffRollsBackANewVersionThatCrashes(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho changed > \"$DATA_DIR/db\"\necho x > \"$DATA_DIR/db-wal\"\nexit 3\n")
	f.assertRolledBack(t, f.h.Run(context.Background()), "exited")
}

// A rollback that can't finish is not terminal: the journal stays on trial
// with the pre-swap copy kept, so the next start can still finish it.
func TestAFailedRollbackStaysRecoverable(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho changed > \"$DATA_DIR/db\"\necho broken > \"$0.previous\"\nexit 3\n")
	out := f.h.Run(context.Background())
	if out.Err == nil || out.Reopen {
		t.Fatalf("outcome %+v, want an error", out)
	}
	j, _, _ := ReadJournal(f.data)
	if j.State != JournalTrial || j.ReasonCode != "rollback_failed" {
		t.Fatalf("journal %+v", j)
	}
	if _, err := os.Stat(filepath.Join(Dir(f.data), rollbackDirName)); err != nil {
		t.Fatal("the pre-swap copy was deleted although the rollback didn't finish")
	}
	// The owner puts the old executable back by hand; the next start finishes the rollback.
	os.WriteFile(f.exe+PreviousSuffix, []byte(oldScript), 0o755)
	rec, err := RecoverInterrupted(f.data, "v0.1.0", f.h.Files, f.h.Discard, nil)
	if err != nil || !rec.Recovered || rec.Journal.State != JournalRolledBack {
		t.Fatalf("%+v %v", rec, err)
	}
	if got, _ := os.ReadFile(filepath.Join(f.data, "db")); string(got) != "before" {
		t.Fatalf("database after recovery: %q", got)
	}
}

func TestHandoffRollsBackANewVersionThatNeverBecomesHealthy(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho changed > \"$DATA_DIR/db\"\necho 'ready v0.2.0 127.0.0.1:18080' >&3\nexec sleep 30\n")
	start := time.Now()
	f.assertRolledBack(t, f.h.Run(context.Background()), "health_timeout")
	if time.Since(start) > 8*time.Second {
		t.Fatalf("rollback took %s", time.Since(start))
	}
}

// Another program answering on the configured port is not the new version.
func TestHandoffDoesNotCountAHealthAnswerFromAnotherListener(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho 'ready v0.2.0 127.0.0.1:9' >&3\ntouch \"$HEALTH_FILE\"\nexec sleep 30\n")
	f.assertRolledBack(t, f.h.Run(context.Background()), "health_timeout")
}

func TestHandoffRollsBackAnExecutableReportingAnotherVersion(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho 'ready v0.1.0 127.0.0.1:18080' >&3\ntouch \"$HEALTH_FILE\"\nexec sleep 30\n")
	f.assertRolledBack(t, f.h.Run(context.Background()), "wrong_version")
}

// A version that is healthy but then exits before it is accepted is not kept.
func TestHandoffRollsBackANewVersionThatExitsDuringTheSettleTime(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho 'ready v0.2.0 127.0.0.1:18080' >&3\ntouch \"$HEALTH_FILE\"\nsleep 0.1\nexit 0\n")
	f.assertRolledBack(t, f.h.Run(context.Background()), "exited")
}

func TestHandoffKeepsAHealthyNewVersionAndThePreviousExecutable(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\necho 'ready v0.2.0 127.0.0.1:18080' >&3\ntouch \"$HEALTH_FILE\"\n"+
		"read line <&4\necho \"$line\" > \"$DATA_DIR/accepted\"\nexit 7\n")
	out := f.h.Run(context.Background())
	if out.Reopen || out.Err != nil || out.ExitCode != 7 {
		t.Fatalf("outcome %+v; want the new version's own exit status", out)
	}
	if got, _ := os.ReadFile(filepath.Join(f.data, "accepted")); string(got) != "accept\n" {
		t.Fatalf("the new version was not told it was accepted: %q", got)
	}
	if got, _ := os.ReadFile(f.exe + PreviousSuffix); string(got) != oldScript {
		t.Fatalf("previous executable %q", got)
	}
	if got, _ := os.ReadFile(f.exe); !strings.Contains(string(got), "ready v0.2.0") {
		t.Fatalf("new executable not in place: %q", got)
	}
	// The new version records the outcome after acceptance, not the parent.
	j, _, _ := ReadJournal(f.data)
	if j.State != JournalCompleted || j.AuditRecorded {
		t.Fatalf("journal %+v", j)
	}
}

func TestHandoffRefusesAStagedExecutableThatChanged(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\nexit 0\n")
	j, _, _ := ReadJournal(f.data)
	os.WriteFile(j.Staged, []byte("tampered"), 0o755)
	out := f.h.Run(context.Background())
	if !out.Reopen {
		t.Fatalf("outcome %+v", out)
	}
	if got, _ := os.ReadFile(f.exe); string(got) != oldScript {
		t.Fatal("swapped a changed staged executable")
	}
	j, _, _ = ReadJournal(f.data)
	if j.State != JournalFailed || j.ReasonCode != "staged_changed" {
		t.Fatalf("journal %+v", j)
	}
}

func TestHandoffRefusesWhenTheRunningExecutableWasReplaced(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\nexit 0\n")
	os.Remove(f.exe)
	os.WriteFile(f.exe, []byte("someone else's"), 0o755)
	out := f.h.Run(context.Background())
	j, _, _ := ReadJournal(f.data)
	if !out.Reopen || j.State != JournalFailed || j.ReasonCode != "executable_changed" {
		t.Fatalf("%+v %+v", out, j)
	}
	if _, err := os.Stat(f.exe + PreviousSuffix); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("kept an unknown executable as the previous version")
	}
}

// After a rollback, previous is a hard link to the executable. The next swap
// must still put the new file in place and leave no temporary link behind.
func TestSwapInAfterARollbackLeavesOnlyTheTwoFiles(t *testing.T) {
	dir := t.TempDir()
	exe, previous, staged := filepath.Join(dir, "oonfeewrtd"), filepath.Join(dir, "oonfeewrtd.previous"), filepath.Join(dir, ".staged")
	os.WriteFile(exe, []byte("old"), 0o755)
	if err := os.Link(exe, previous); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(staged, []byte("new"), 0o755)
	if replaced, err := swapIn(exe, previous, staged); err != nil || !replaced {
		t.Fatalf("replaced=%v err=%v", replaced, err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "new" {
		t.Fatalf("executable %q", got)
	}
	if got, _ := os.ReadFile(previous); string(got) != "old" {
		t.Fatalf("previous %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("left behind: %v", names)
	}
}

// The rename succeeded but could not be made durable: that is a rollback, not
// "the old executable is unchanged".
func TestHandoffRollsBackWhenTheSwapCannotBeMadeDurable(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\nexit 0\n")
	syncSwappedDir = func(string) error { return errors.New("injected") }
	defer func() { syncSwappedDir = syncDir }()
	f.assertRolledBack(t, f.h.Run(context.Background()), "swap_failed")
}

// A crash (power loss, SIGKILL of the old controller) after the swap leaves
// the journal in "trial" with the new executable in place. The next start,
// whichever executable it is, puts the old executable and database back
// before opening anything, and asks to exec the old one.
func TestRecoverInterruptedPutsTheOldVersionBackAfterACrashMidTrial(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\nnew\n")
	f.h.defaults()
	j, _, _ := ReadJournal(f.data)
	snapshot, err := f.h.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	j.Snapshot, j.State = snapshot, JournalTrial
	j.FromSHA256, _ = fileSHA256(j.Executable)
	if _, err := swapIn(j.Executable, j.Previous, j.Staged); err != nil {
		t.Fatal(err)
	}
	WriteJournal(f.data, j)
	os.WriteFile(filepath.Join(f.data, "db"), []byte("migrated by the new version"), 0o600)
	os.WriteFile(filepath.Join(f.data, "db-wal"), []byte("w"), 0o600)

	out, err := RecoverInterrupted(f.data, "v0.2.0", f.h.Files, f.h.Discard, nil)
	if err != nil || !out.Recovered || !out.Reexec {
		t.Fatalf("%+v %v", out, err)
	}
	f.assertRolledBack(t, Outcome{Reopen: true}, "interrupted")
	if again, err := RecoverInterrupted(f.data, "v0.1.0", f.h.Files, f.h.Discard, nil); err != nil || again.Recovered {
		t.Fatalf("recovered twice: %+v %v", again, err)
	}
}

// A crash after "swapping" was recorded but before the rename: the old
// executable is still in place, so the old version just carries on.
func TestRecoverInterruptedBeforeTheRenameNeedsNoExec(t *testing.T) {
	f := newHandoffFixture(t, "#!/bin/sh\nnew\n")
	f.h.defaults()
	j, _, _ := ReadJournal(f.data)
	snapshot, _ := f.h.snapshot()
	j.Snapshot, j.State = snapshot, JournalSwapping
	j.FromSHA256, _ = fileSHA256(j.Executable)
	// A .previous left by an earlier update must not be put back.
	os.WriteFile(j.Previous, []byte("an even older version"), 0o755)
	WriteJournal(f.data, j)
	out, err := RecoverInterrupted(f.data, "v0.1.0", f.h.Files, f.h.Discard, nil)
	if err != nil || !out.Recovered || out.Reexec {
		t.Fatalf("%+v %v", out, err)
	}
	if got, _ := os.ReadFile(f.exe); string(got) != oldScript {
		t.Fatalf("executable %q", got)
	}
	if _, err := os.Stat(j.Staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staged executable left behind")
	}
}

func TestTrialLearnsAcceptanceAndParentLoss(t *testing.T) {
	for _, tc := range []struct {
		send         string
		wantAccepted bool
	}{{"accept\n", true}, {"", false}, {"something else\n", false}} {
		r, w, _ := os.Pipe()
		tr := &Trial{ID: "x", life: r}
		accepted, gone := make(chan struct{}, 1), make(chan struct{})
		tr.Watch(func() { accepted <- struct{}{} }, func() { close(gone) })
		io.WriteString(w, tc.send)
		w.Close()
		select {
		case <-gone:
		case <-time.After(2 * time.Second):
			t.Fatalf("%q: losing the parent did not stop the trial", tc.send)
		}
		if got := len(accepted) == 1; got != tc.wantAccepted {
			t.Fatalf("%q: accepted=%v", tc.send, got)
		}
	}
}

func TestReconcileAtStartup(t *testing.T) {
	data := t.TempDir()
	dir := t.TempDir()
	staged := filepath.Join(dir, stagedPrefix+"x")
	os.WriteFile(staged, []byte("n"), 0o755)
	// The old controller stopped after staging, before the swap began.
	WriteJournal(data, Journal{ID: "u2", State: JournalStaged, Executable: filepath.Join(dir, "oonfeewrtd"), Staged: staged, StartedAt: time.Now()})
	out, err := ReconcileAtStartup(data, "v0.1.0", "", time.Now())
	if err != nil || out.Event != "controller.update.interrupted" || out.Journal.State != JournalInterrupted {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staged executable left behind")
	}
	MarkAudited(data, "u2")
	if out, _ := ReconcileAtStartup(data, "v0.1.0", "", time.Now()); out.Event != "" {
		t.Fatalf("recorded twice: %+v", out)
	}
	// A new version on trial records nothing: a rollback would discard it.
	WriteJournal(data, Journal{ID: "u3", State: JournalTrial, StartedAt: time.Now()})
	if out, _ := ReconcileAtStartup(data, "v0.2.0", "u3", time.Now()); out.Event != "" {
		t.Fatalf("%+v", out)
	}
	// Outside the trial, a pending trial or swap blocks opening and is left as it is.
	for _, state := range []JournalState{JournalTrial, JournalSwapping} {
		WriteJournal(data, Journal{ID: "u3", State: state, Staged: staged, StartedAt: time.Now()})
		os.WriteFile(staged, []byte("n"), 0o755)
		if _, err := ReconcileAtStartup(data, "v0.1.0", "", time.Now()); !errors.Is(err, ErrRollbackPending) {
			t.Fatalf("%s: %v", state, err)
		}
		if j, _, _ := ReadJournal(data); j.State != state {
			t.Fatalf("%s relabelled %s", state, j.State)
		}
		if _, err := os.Stat(staged); err != nil {
			t.Fatalf("%s: staged executable removed", state)
		}
	}
	// Once accepted it records the completion.
	WriteJournal(data, Journal{ID: "u3", State: JournalCompleted, StartedAt: time.Now()})
	if out, _ := ReconcileAtStartup(data, "v0.2.0", "", time.Now()); out.Event != "controller.update.completed" {
		t.Fatalf("%+v", out)
	}
}

func TestPruneBackupsKeepsTheCurrentBackupWhateverItsAge(t *testing.T) {
	data := t.TempDir()
	dir := BackupsDir(data)
	os.MkdirAll(dir, 0o700)
	base := time.Now()
	var paths []string
	for i := range 5 {
		p := filepath.Join(dir, fmt.Sprintf("before-update-%d.oowrtbak", i))
		os.WriteFile(p, []byte("b"), 0o600)
		os.Chtimes(p, base, base.Add(time.Duration(i)*time.Hour))
		paths = append(paths, p)
	}
	current := paths[0] // the oldest mtime, e.g. after a clock change
	PruneBackups(data, current)
	var left []string
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			left = append(left, filepath.Base(p))
		}
	}
	if want := []string{"before-update-0.oowrtbak", "before-update-3.oowrtbak", "before-update-4.oowrtbak"}; !slices.Equal(left, want) {
		t.Fatalf("left %v, want %v", left, want)
	}
}
