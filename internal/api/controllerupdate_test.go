package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/portablebackup"
	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

type updateFixture struct {
	h         *harness
	exe       string
	data      string
	handoffs  atomic.Int32
	installer *updates.Installer
}

// newUpdateFixture is an owner session on a binary install whose release
// source is a local fake server publishing v0.2.0 signed by signer.
func newUpdateFixture(t *testing.T, pinned ed25519.PublicKey, signer ed25519.PrivateKey) *updateFixture {
	t.Helper()
	archive := testReleaseArchive(t, "0.2.0", []byte("#!/bin/sh\nexit 0\n"))
	sum := sha256.Sum256(archive)
	name := updates.ArchiveName("0.2.0", runtime.GOOS, runtime.GOARCH)
	manifest, _ := json.Marshal(updates.Manifest{Format: updates.ManifestFormat, FormatVersion: updates.ManifestVersion,
		Tag: "v0.2.0", Artifacts: []updates.Artifact{{Name: name, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}}})
	signature, err := updates.SignManifest(signer, manifest)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"/releases/download/v0.2.0/" + updates.ManifestName:  manifest,
		"/releases/download/v0.2.0/" + updates.SignatureName: signature,
		"/releases/download/v0.2.0/" + name:                  archive,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(server.Close)
	source, err := updates.ParseSourceOverride(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	h := newHarness(t)
	f := &updateFixture{h: h}
	dir := t.TempDir()
	f.exe = filepath.Join(dir, "oonfeewrtd")
	os.WriteFile(f.exe, []byte("old controller"), 0o755)
	f.data = filepath.Join(t.TempDir(), "data")
	os.MkdirAll(f.data, 0o700)
	f.installer = &updates.Installer{Source: source, Key: pinned, InstallKind: "binary", CurrentVersion: "v0.1.0",
		Executable: f.exe, DataDir: f.data, PassphraseFile: "/run/pass", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	h.srv.ControllerVersion = "v0.1.0"
	h.srv.ControllerInstallKind = "binary"
	h.srv.UpdateChecker = &stubUpdateChecker{status: updates.Status{State: updates.StateAvailable,
		CurrentVersion: "v0.1.0", LatestVersion: "0.2.0", LatestTag: "v0.2.0", UpdateAvailable: true}}
	h.srv.UpdateInstaller = f.installer
	h.srv.RequestUpdateHandoff = func() bool { f.handoffs.Add(1); return true }
	h.mux = h.srv.Routes()
	t.Cleanup(func() { h.srv.CloseJobs(10 * time.Second) })
	h.setup()
	return f
}

func testReleaseArchive(t *testing.T, version string, binary []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	prefix := strings.TrimSuffix(updates.ArchiveName(version, runtime.GOOS, runtime.GOARCH), ".tar.gz")
	tw.WriteHeader(&tar.Header{Name: prefix + "/oonfeewrtd", Mode: 0o755, Size: int64(len(binary)), Typeflag: tar.TypeReg})
	tw.Write(binary)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func testKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func (f *updateFixture) status() updatesResponse {
	f.h.t.Helper()
	w := f.h.do(http.MethodGet, "/api/v1/updates", nil)
	if w.Code != http.StatusOK {
		f.h.t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out updatesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.h.t.Fatal(err)
	}
	return out
}

func (f *updateFixture) start() *httptest.ResponseRecorder {
	f.h.t.Helper()
	plan := f.status().Install
	if plan == nil || !plan.Ready {
		f.h.t.Fatalf("not ready: %+v", plan)
	}
	return loopbackBackupDo(f.h, http.MethodPost, "/api/v1/updates/install", map[string]any{
		"plan_id": plan.PlanID, "tag": plan.TargetTag, "acknowledge_restart": true,
		"export_passphrase": testExportPassphrase, "confirm_export_passphrase": testExportPassphrase,
	})
}

func (f *updateFixture) waitJob(states ...string) controllerUpdateJob {
	f.h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if job := f.status().Install.Job; job != nil {
			for _, s := range states {
				if job.State == s {
					return *job
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.h.t.Fatalf("update job did not reach %v", states)
	return controllerUpdateJob{}
}

func (f *updateFixture) assertNothingChanged(t *testing.T) {
	t.Helper()
	if got, _ := os.ReadFile(f.exe); string(got) != "old controller" {
		t.Fatalf("executable changed: %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(f.exe))
	if len(entries) != 1 {
		t.Fatalf("executable folder holds %d entries; a staged file was left", len(entries))
	}
	if _, ok, _ := updates.ReadJournal(f.data); ok {
		t.Fatal("a journal was written for an update that never reached the handoff")
	}
	if f.handoffs.Load() != 0 {
		t.Fatal("handoff requested")
	}
}

func TestUpdateNowIsOfferedOnlyToTheOwnerOfABinaryInstall(t *testing.T) {
	pub, priv := testKeyPair(t)
	f := newUpdateFixture(t, pub, priv)
	if plan := f.status().Install; plan == nil || !plan.Ready || plan.TargetTag != "v0.2.0" || plan.KeyFingerprint == "" || !plan.SourceOverridden {
		t.Fatalf("owner of a binary install: %+v", plan)
	}
	owner, _ := f.h.db.AdminByName(context.Background(), "admin")
	token, session, _ := f.h.srv.sessions.create(owner.ID, owner.Username, store.RoleAdmin, "192.0.2.10", time.Now())
	ownerCookies, ownerCSRF := f.h.cookies, f.h.csrf
	f.h.cookies, f.h.csrf = []*http.Cookie{{Name: sessionCookie, Value: token}}, session.csrf
	if plan := f.status().Install; plan != nil {
		t.Fatalf("an admin sees the install plan: %+v", plan)
	}
	if w := loopbackBackupDo(f.h, http.MethodPost, "/api/v1/updates/install", map[string]any{}); w.Code != http.StatusForbidden {
		t.Fatalf("admin install status=%d", w.Code)
	}
	f.h.cookies, f.h.csrf = ownerCookies, ownerCSRF

	for _, kind := range []string{"container", "unknown", ""} {
		f.h.srv.ControllerInstallKind = kind
		if plan := f.status().Install; plan != nil {
			t.Fatalf("%q install sees the install plan", kind)
		}
		if w := f.start2(); w.Code != http.StatusConflict {
			t.Fatalf("%q install: start status=%d", kind, w.Code)
		}
	}
	f.h.srv.ControllerInstallKind = "binary"
	f.installer.Key = nil
	plan := f.status().Install
	if plan == nil || plan.Ready || plan.ReasonCode != "no_signing_key" || plan.Reason == "" || plan.PlanID != "" {
		t.Fatalf("no pinned key: %+v", plan)
	}
}

// start2 posts a plausible plan without first requiring readiness.
func (f *updateFixture) start2() *httptest.ResponseRecorder {
	return loopbackBackupDo(f.h, http.MethodPost, "/api/v1/updates/install", map[string]any{
		"plan_id": f.installer.PlanID("v0.2.0"), "tag": "v0.2.0", "acknowledge_restart": true,
		"export_passphrase": testExportPassphrase, "confirm_export_passphrase": testExportPassphrase,
	})
}

func TestUpdateSignedByAnotherKeyStopsBeforeAnyBackup(t *testing.T) {
	pub, _ := testKeyPair(t)
	_, other := testKeyPair(t)
	f := newUpdateFixture(t, pub, other)
	if w := f.start(); w.Code != http.StatusAccepted {
		t.Fatalf("start status=%d body=%s", w.Code, w.Body.String())
	}
	job := f.waitJob("failed")
	if job.ErrorCode != "signature_invalid" || job.Error == "" {
		t.Fatalf("job %+v", job)
	}
	f.assertNothingChanged(t)
	if entries, _ := os.ReadDir(updates.BackupsDir(f.data)); len(entries) != 0 {
		t.Fatal("a backup was taken for an unverified release")
	}
	if f.h.auditCount("controller.update.failed") != 1 {
		t.Fatal("failure not audited")
	}
}

func TestUpdateRefusesToContinueWhenThePortableBackupFails(t *testing.T) {
	pub, priv := testKeyPair(t)
	f := newUpdateFixture(t, pub, priv)
	f.h.srv.backupCreate = func(context.Context, string, string, *secrets.Keeper, []byte, portablebackup.Metadata) (portablebackup.Result, error) {
		return portablebackup.Result{}, errors.New("disk full")
	}
	if w := f.start(); w.Code != http.StatusAccepted {
		t.Fatalf("start status=%d body=%s", w.Code, w.Body.String())
	}
	if job := f.waitJob("failed"); job.ErrorCode != "backup_failed" {
		t.Fatalf("job %+v", job)
	}
	f.assertNothingChanged(t)
}

func TestUpdateHandsOffOnlyAfterVerifyingAndBackingUp(t *testing.T) {
	pub, priv := testKeyPair(t)
	f := newUpdateFixture(t, pub, priv)
	if w := f.start(); w.Code != http.StatusAccepted {
		t.Fatalf("start status=%d body=%s", w.Code, w.Body.String())
	}
	f.waitJob("restarting")
	deadline := time.Now().Add(5 * time.Second)
	for f.handoffs.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f.handoffs.Load() != 1 {
		t.Fatalf("handoffs=%d", f.handoffs.Load())
	}
	j, ok, err := updates.ReadJournal(f.data)
	if err != nil || !ok || j.State != updates.JournalStaged || j.ToTag != "v0.2.0" || j.FromVersion != "v0.1.0" {
		t.Fatalf("journal %+v %v", j, err)
	}
	if info, err := os.Stat(j.BackupFile); err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("pre-update backup: %v", err)
	}
	if got, _ := os.ReadFile(j.Staged); string(got) != "#!/bin/sh\nexit 0\n" || filepath.Dir(j.Staged) != filepath.Dir(f.exe) {
		t.Fatalf("staged %s", j.Staged)
	}
	if got, _ := os.ReadFile(f.exe); string(got) != "old controller" {
		t.Fatal("the API swapped the executable itself; only the stopped controller may")
	}
	// A second update is refused while this one is in flight.
	if w := f.start2(); w.Code != http.StatusConflict {
		t.Fatalf("second start status=%d", w.Code)
	}
}

func TestUpdatePlanBindsTheReviewedRelease(t *testing.T) {
	pub, priv := testKeyPair(t)
	f := newUpdateFixture(t, pub, priv)
	w := loopbackBackupDo(f.h, http.MethodPost, "/api/v1/updates/install", map[string]any{
		"plan_id": f.installer.PlanID("v0.1.5"), "tag": "v0.1.5", "acknowledge_restart": true,
		"export_passphrase": testExportPassphrase, "confirm_export_passphrase": testExportPassphrase,
	})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "update_plan_changed") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	f.assertNothingChanged(t)
}
