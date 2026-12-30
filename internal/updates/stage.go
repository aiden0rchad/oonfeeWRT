package updates

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MaxBinaryBytes bounds the extracted controller executable.
	MaxBinaryBytes = 512 << 20
	// maxUnpackedBytes bounds everything decompressed from one archive,
	// including the members before the executable.
	maxUnpackedBytes = MaxBinaryBytes + 64<<20
	// DownloadTimeout bounds the whole download of one update.
	DownloadTimeout     = 15 * time.Minute
	stagedPrefix        = ".oonfeewrtd-update-"
	maxRedirects        = 5
	executableInArchive = "oonfeewrtd"
)

// releaseHosts are where official release files may be served from: GitHub
// redirects each download to its asset hosts.
var releaseHosts = map[string]bool{
	"github.com":                           true,
	"objects.githubusercontent.com":        true,
	"release-assets.githubusercontent.com": true,
}

// InstallError is a refusal or failure with a stable code and a plain
// sentence for the owner. It never carries text from the release server.
type InstallError struct {
	Code    string
	Message string
}

func (e *InstallError) Error() string { return e.Message }

func installErr(code, message string) error { return &InstallError{Code: code, Message: message} }

// Stage is one verified update ready to swap in.
type Stage struct {
	Tag          string
	Archive      Artifact
	BinaryPath   string // inside the executable's directory, so a rename is atomic
	BinarySHA256 string
}

// Progress reports download progress.
type Progress struct {
	Phase string // "manifest", "archive", "verifying"
	Done  int64
	Total int64
}

// Stager downloads and verifies one release.
type Stager struct {
	Source     Source
	Key        ed25519.PublicKey
	Client     *http.Client
	Executable string
	WorkDir    string // private directory for the archive while it downloads
	GOOS       string
	GOARCH     string
}

// NewDownloadClient follows a bounded number of redirects, and only to where
// release files are served from: GitHub's release hosts over HTTPS for the
// official source, the same host for a test source (plain HTTP only to a
// literal loopback address). Content is verified anyway; this keeps the
// controller from connecting anywhere else before it is.
func NewDownloadClient(source Source) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("updates: too many redirects")
			}
			if !redirectAllowed(source, req.URL) {
				return errors.New("updates: redirect away from the release source")
			}
			return nil
		},
	}
}

func redirectAllowed(source Source, u *url.URL) bool {
	if u.User != nil {
		return false
	}
	if !source.Overridden() {
		return u.Scheme == "https" && releaseHosts[strings.ToLower(u.Hostname())]
	}
	base, err := url.Parse(source.Override)
	if err != nil || !strings.EqualFold(u.Host, base.Host) {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		ip := net.ParseIP(u.Hostname())
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// Run downloads the manifest and its signature, verifies the signature before
// anything else is read, checks that the manifest is for exactly the tag the
// owner confirmed and that it is newer than the running version, downloads
// this platform's archive while hashing it, checks size and SHA-256, and
// extracts the controller executable beside the running one. On any failure
// nothing is left behind.
func (s *Stager) Run(ctx context.Context, tag, current string, progress func(Progress)) (_ *Stage, retErr error) {
	if len(s.Key) != ed25519.PublicKeySize {
		return nil, installErr("no_signing_key", "This build has no pinned release-signing key, so the controller can't prove where an update comes from.")
	}
	if !IsNewerRelease(tag, current) {
		return nil, installErr("not_newer", fmt.Sprintf("%s is not newer than the running version %s; the controller never installs an older or equal release.", tag, current))
	}
	ctx, cancel := context.WithTimeout(ctx, DownloadTimeout)
	defer cancel()
	report := func(p Progress) {
		if progress != nil {
			progress(p)
		}
	}
	report(Progress{Phase: "manifest"})
	manifestBytes, err := s.fetchSmall(ctx, tag, ManifestName, MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	signature, err := s.fetchSmall(ctx, tag, SignatureName, MaxSignatureBytes)
	if err != nil {
		return nil, err
	}
	manifest, err := VerifyManifest(s.Key, manifestBytes, signature)
	if errors.Is(err, ErrSignatureInvalid) {
		return nil, installErr("signature_invalid", "The release manifest isn't signed by the pinned release-signing key, so the update was refused.")
	}
	if err != nil {
		return nil, installErr("manifest_invalid", "The signed release manifest is malformed, so the update was refused.")
	}
	if manifest.Tag != tag {
		return nil, installErr("tag_mismatch", fmt.Sprintf("The signed manifest is for %s, not %s. An older signed release can't be passed off as a newer one, so the update was refused.", manifest.Tag, tag))
	}
	artifact, ok := manifest.Artifact(s.GOOS, s.GOARCH)
	if !ok {
		return nil, installErr("no_artifact", fmt.Sprintf("Release %s has no archive for %s/%s.", tag, s.GOOS, s.GOARCH))
	}

	if err := os.MkdirAll(s.WorkDir, 0o700); err != nil {
		return nil, installErr("staging_failed", "The controller couldn't create its private update folder.")
	}
	archive, err := os.CreateTemp(s.WorkDir, "archive-*.tar.gz")
	if err != nil {
		return nil, installErr("staging_failed", "The controller couldn't create its private update folder.")
	}
	defer func() {
		archive.Close()
		os.Remove(archive.Name())
	}()
	sum, err := s.download(ctx, tag, artifact, archive, report)
	if err != nil {
		return nil, err
	}
	report(Progress{Phase: "verifying", Done: artifact.Size, Total: artifact.Size})
	if sum != artifact.SHA256 {
		return nil, installErr("checksum_mismatch", "The downloaded archive's SHA-256 doesn't match the signed list, so it was discarded.")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return nil, installErr("staging_failed", "The controller couldn't read back the downloaded archive.")
	}
	binaryPath, binarySum, err := s.extract(ctx, archive, strings.TrimSuffix(artifact.Name, ".tar.gz"))
	if err != nil {
		return nil, err
	}
	return &Stage{Tag: tag, Archive: artifact, BinaryPath: binaryPath, BinarySHA256: binarySum}, nil
}

func (s *Stager) get(ctx context.Context, tag, name string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Source.DownloadURL(tag, name), nil)
	if err != nil {
		return nil, installErr("download_failed", "The controller couldn't build the release download request.")
	}
	req.Header.Set("User-Agent", "oonfeeWRT controller update")
	resp, err := s.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, installErr("download_interrupted", "The download was cancelled or timed out before it finished.")
		}
		return nil, installErr("download_failed", "The release server couldn't be reached.")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if name == SignatureName && resp.StatusCode == http.StatusNotFound {
			return nil, installErr("not_signed_yet", "This release has not been signed yet, so it cannot be installed from here until its signature is available.")
		}
		return nil, installErr("download_failed", fmt.Sprintf("The release server answered HTTP %d for %s.", resp.StatusCode, name))
	}
	return resp, nil
}

func (s *Stager) fetchSmall(ctx context.Context, tag, name string, limit int64) ([]byte, error) {
	resp, err := s.get(ctx, tag, name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, installErr("download_interrupted", fmt.Sprintf("The download of %s was interrupted.", name))
	}
	if int64(len(body)) > limit {
		return nil, installErr("manifest_invalid", fmt.Sprintf("%s is larger than any genuine one, so it was refused.", name))
	}
	return body, nil
}

func (s *Stager) download(ctx context.Context, tag string, artifact Artifact, out *os.File,
	report func(Progress)) (string, error) {
	resp, err := s.get(ctx, tag, artifact.Name)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.ContentLength >= 0 && resp.ContentLength != artifact.Size {
		return "", installErr("size_mismatch", "The release server offered an archive of a different size from the signed list, so it was refused.")
	}
	hash := sha256.New()
	buffer := make([]byte, 256<<10)
	var done int64
	report(Progress{Phase: "archive", Total: artifact.Size})
	for {
		n, readErr := resp.Body.Read(buffer)
		if n > 0 {
			if done+int64(n) > artifact.Size {
				return "", installErr("size_mismatch", "The archive is larger than the signed list says, so it was discarded.")
			}
			if _, err := out.Write(buffer[:n]); err != nil {
				return "", installErr("staging_failed", "The controller couldn't write the download to disk.")
			}
			hash.Write(buffer[:n])
			done += int64(n)
			report(Progress{Phase: "archive", Done: done, Total: artifact.Size})
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", installErr("download_interrupted", "The download was interrupted before the archive was complete, so it was discarded.")
		}
	}
	if done != artifact.Size {
		return "", installErr("download_interrupted", "The download ended before the archive was complete, so it was discarded.")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// extract writes only <prefix>/oonfeewrtd, a regular file, to a new file in
// the executable's directory with the running executable's permissions. It
// stops at maxUnpackedBytes of decompressed data and when ctx ends.
func (s *Stager) extract(ctx context.Context, archive io.Reader, prefix string) (string, string, error) {
	invalid := installErr("archive_invalid", "The verified archive doesn't contain a usable controller executable.")
	info, err := os.Stat(s.Executable)
	if err != nil {
		return "", "", installErr("staging_failed", "The controller couldn't inspect its own executable.")
	}
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return "", "", invalid
	}
	defer gz.Close()
	reader := tar.NewReader(&boundedReader{ctx: ctx, r: gz, left: maxUnpackedBytes})
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return "", "", invalid
		}
		if err != nil {
			return "", "", invalid
		}
		if header.Name != prefix+"/"+executableInArchive {
			continue
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > MaxBinaryBytes {
			return "", "", invalid
		}
		staged, err := os.CreateTemp(filepath.Dir(s.Executable), stagedPrefix+"*")
		if err != nil {
			return "", "", installErr("not_writable", "The controller can't write into its executable's folder.")
		}
		keep := false
		defer func() {
			if !keep {
				staged.Close()
				os.Remove(staged.Name())
			}
		}()
		hash := sha256.New()
		if n, err := io.Copy(io.MultiWriter(staged, hash), io.LimitReader(reader, header.Size)); err != nil || n != header.Size {
			if ctx.Err() != nil {
				return "", "", installErr("download_interrupted", "The update was cancelled while the archive was being unpacked.")
			}
			return "", "", invalid
		}
		if err := staged.Chmod(info.Mode().Perm() &^ 0o022); err != nil {
			return "", "", installErr("staging_failed", "The controller couldn't set the new executable's permissions.")
		}
		if err := staged.Sync(); err != nil || staged.Close() != nil {
			return "", "", installErr("staging_failed", "The controller couldn't write the new executable to disk.")
		}
		keep = true
		return staged.Name(), hex.EncodeToString(hash.Sum(nil)), nil
	}
}

// RemoveStaged deletes a staged executable left by an update that stopped.
func RemoveStaged(path, executable string) {
	if path == "" || filepath.Dir(path) != filepath.Dir(executable) ||
		!strings.HasPrefix(filepath.Base(path), stagedPrefix) {
		return
	}
	_ = os.Remove(path)
}

// boundedReader stops after left bytes and when ctx ends.
type boundedReader struct {
	ctx  context.Context
	r    io.Reader
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.left <= 0 {
		return 0, errors.New("updates: archive unpacks to more than any genuine release")
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}
