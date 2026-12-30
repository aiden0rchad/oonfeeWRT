package deploy

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUpgradeScriptParses(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if out, err := exec.Command(sh, "-n", "upgrade.sh").CombinedOutput(); err != nil {
		t.Fatalf("sh -n upgrade.sh: %v\n%s", err, out)
	}
	if dash, err := exec.LookPath("dash"); err == nil {
		if out, err := exec.Command(dash, "-n", "upgrade.sh").CombinedOutput(); err != nil {
			t.Fatalf("dash -n upgrade.sh: %v\n%s", err, out)
		}
	}
}

// The script and tools/release-build.sh must name archives the same way.
func TestUpgradeScriptAssetNameMatchesReleaseBuild(t *testing.T) {
	script, err := os.ReadFile("upgrade.sh")
	if err != nil {
		t.Fatal(err)
	}
	build, err := os.ReadFile("../tools/release-build.sh")
	if err != nil {
		t.Fatal(err)
	}
	const pattern = `oonfeewrt_${version#v}_${os}_${arch}`
	if !strings.Contains(string(build), `name="`+pattern+`"`) {
		t.Fatalf("tools/release-build.sh no longer names archives %q", pattern)
	}
	if !strings.Contains(string(script), "asset="+pattern) {
		t.Fatalf("deploy/upgrade.sh does not name archives %q", pattern)
	}
	if !strings.Contains(string(script), `"$asset/oonfeewrtd"`) {
		t.Fatal("deploy/upgrade.sh does not extract <archive-name>/oonfeewrtd")
	}
	if !strings.Contains(string(build), `"$stage/oonfeewrtd"`) {
		t.Fatal("tools/release-build.sh no longer builds oonfeewrtd into the archive")
	}
	if !strings.Contains(string(script), "set -eu") {
		t.Fatal("deploy/upgrade.sh must use set -eu")
	}
}

func writeFakeRelease(t *testing.T, root, version, content string, corrupt bool) {
	t.Helper()
	osName := runtime.GOOS
	arch := runtime.GOARCH
	if osName != "linux" && osName != "darwin" || arch != "amd64" && arch != "arm64" {
		t.Skipf("script does not support %s/%s", osName, arch)
	}
	asset := fmt.Sprintf("oonfeewrt_%s_%s_%s", strings.TrimPrefix(version, "v"), osName, arch)
	dir := filepath.Join(root, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, asset+".tar.gz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, h := range []struct {
		name, body string
		dir        bool
	}{{asset, "", true}, {asset + "/oonfeewrtd", content, false}, {asset + "/README", "x", false}} {
		hdr := &tar.Header{Name: h.name, Mode: 0o644, Size: int64(len(h.body))}
		if h.dir {
			hdr.Typeflag, hdr.Mode = tar.TypeDir, 0o755
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(h.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(archive)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if corrupt {
		sum = strings.Repeat("0", 64)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sum+"  "+asset+".tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runUpgrade(t *testing.T, mirror, bin string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"upgrade.sh", "-b", bin}, args...)...)
	cmd.Env = append(os.Environ(), "OONFEE_UPGRADE_BASE_URL=file://"+mirror)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestUpgradeScriptSwapsAndIsIdempotent(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	mirror := t.TempDir()
	writeFakeRelease(t, mirror, "v9.9.9", "new-binary", false)
	installDir := t.TempDir()
	bin := filepath.Join(installDir, "oonfeewrtd")
	if err := os.WriteFile(bin, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runUpgrade(t, mirror, bin, "-v", "9.9.9")
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	for _, want := range []string{"oonfeewrtd.previous", "restart", "pre-upgrade"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if read(bin) != "new-binary" || read(bin+".previous") != "old-binary" {
		t.Fatalf("binary=%q previous=%q", read(bin), read(bin+".previous"))
	}
	if info, _ := os.Stat(bin); info.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v, want 0755", info.Mode().Perm())
	}
	// Running again changes nothing and keeps the real previous binary.
	if out, err := runUpgrade(t, mirror, bin, "-v", "v9.9.9"); err != nil || !strings.Contains(out, "already") {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if read(bin+".previous") != "old-binary" {
		t.Fatal("second run replaced oonfeewrtd.previous")
	}
	entries, _ := os.ReadDir(installDir)
	if len(entries) != 2 {
		t.Fatalf("install dir has %d entries, want the binary and .previous only", len(entries))
	}
}

func TestUpgradeScriptRefusesChecksumMismatch(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "tar"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	mirror := t.TempDir()
	writeFakeRelease(t, mirror, "v9.9.9", "new-binary", true)
	installDir := t.TempDir()
	bin := filepath.Join(installDir, "oonfeewrtd")
	if err := os.WriteFile(bin, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runUpgrade(t, mirror, bin, "-v", "v9.9.9")
	if err == nil || !strings.Contains(out, "checksum mismatch") {
		t.Fatalf("want a checksum refusal, got %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(bin); string(b) != "old-binary" {
		t.Fatalf("binary changed to %q", b)
	}
	if entries, _ := os.ReadDir(installDir); len(entries) != 1 {
		t.Fatalf("install dir has %d entries, want 1", len(entries))
	}
}
