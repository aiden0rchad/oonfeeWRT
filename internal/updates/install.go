package updates

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Installer describes what this controller can do about installing an update
// itself. It holds no state; the API's job runner uses it.
type Installer struct {
	Source         Source
	Key            ed25519.PublicKey // nil when no key is pinned
	KeyProblem     string            // set when a pinned value is not a usable key
	InstallKind    string
	CurrentVersion string
	Executable     string // resolved, symlinks followed
	DataDir        string
	PassphraseFile string
	GOOS, GOARCH   string
}

// NewInstaller resolves the running executable and the pinned key.
func NewInstaller(source Source, pinnedKey, installKind, currentVersion, dataDir, passphraseFile string) *Installer {
	in := &Installer{Source: source, InstallKind: installKind, CurrentVersion: currentVersion,
		DataDir: dataDir, PassphraseFile: passphraseFile, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	if pinnedKey != "" {
		if key, err := ParsePublicKey(pinnedKey); err != nil {
			in.KeyProblem = err.Error()
		} else {
			in.Key = key
		}
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			in.Executable = resolved
		}
	}
	return in
}

// Readiness says whether "Update now" is offered, and if not, why, in one
// plain sentence.
type Readiness struct {
	Ready  bool
	Code   string
	Reason string
}

func notReady(code, reason string) Readiness { return Readiness{Code: code, Reason: reason} }

// Check decides whether the button is on. The checks are ordered so the
// first reason shown is the one the owner would have to fix first.
func (in *Installer) Check(status Status) Readiness {
	if in.InstallKind != "binary" {
		return notReady("not_binary", "Only a standalone binary installation can update itself from here; follow the instructions instead.")
	}
	if in.KeyProblem != "" {
		return notReady("bad_signing_key", "The release-signing key pinned in this build isn't a valid key, so it can't verify updates.")
	}
	if len(in.Key) != ed25519.PublicKeySize {
		return notReady("no_signing_key", "This build has no trusted release-signing key, so it can't verify updates.")
	}
	if in.GOOS != "linux" && in.GOOS != "darwin" {
		return notReady("unsupported_platform", "Updating from here works on Linux and macOS hosts only.")
	}
	if in.PassphraseFile == "" {
		return notReady("interactive_passphrase", "Updating from here is off: this controller was started with a typed passphrase, so it can't restart itself unattended. Start it with -passphrase-file to use this.")
	}
	if in.Executable == "" {
		return notReady("executable_unknown", "Updating from here is off: the controller can't tell where its own executable is.")
	}
	if info, err := os.Stat(in.Executable); err != nil || !info.Mode().IsRegular() {
		return notReady("executable_unknown", "Updating from here is off: the controller's executable isn't a regular file it can replace.")
	}
	if !dirWritable(filepath.Dir(in.Executable)) {
		return notReady("not_writable", fmt.Sprintf("Updating from here is off: the controller can't write to %s, the folder its executable is in. Update by hand, or give the controller's user write access to that folder.", filepath.Dir(in.Executable)))
	}
	if status.State == StateUnavailable || status.State == StateUnknown {
		return notReady("check_failed", "The controller couldn't confirm the latest release, so there is nothing to install yet. Use Check now to try again.")
	}
	if status.State != StateAvailable || !status.UpdateAvailable || status.LatestTag == "" {
		return notReady("no_update", "There is no newer release to install.")
	}
	if !IsNewerRelease(status.LatestTag, in.CurrentVersion) {
		return notReady("not_newer", fmt.Sprintf("%s is not newer than the running version %s.", status.LatestTag, in.CurrentVersion))
	}
	return Readiness{Ready: true}
}

func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".oonfeewrtd-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	return os.Remove(name) == nil
}

// KeyFingerprint is the pinned key's fingerprint, or empty.
func (in *Installer) KeyFingerprint() string {
	if len(in.Key) != ed25519.PublicKeySize {
		return ""
	}
	return KeyFingerprint(in.Key)
}

// Previous is where the old executable is kept after a swap.
func (in *Installer) Previous() string { return in.Executable + PreviousSuffix }

// PlanID binds a confirmation to exactly what the owner reviewed.
func (in *Installer) PlanID(tag string) string {
	sum := sha256.Sum256([]byte("oonfeewrt-controller-update-v1\x00" + in.CurrentVersion + "\x00" + tag + "\x00" +
		in.Source.Base() + "\x00" + in.KeyFingerprint() + "\x00" + in.Executable + "\x00" + in.GOOS + "/" + in.GOARCH))
	return "sha256:" + hex.EncodeToString(sum[:16])
}
