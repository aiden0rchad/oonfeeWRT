package updates

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A release publishes, beside its archives and SHA256SUMS, a manifest naming
// every archive with its size and SHA-256, and an Ed25519 signature over the
// manifest's exact bytes. The SHA-256 list proves integrity; the signature,
// checked against the key pinned in this executable at build time, proves
// origin. The controller installs nothing without both.
const (
	ManifestName       = "oonfeewrt-release.json"
	SignatureName      = ManifestName + ".sig"
	ManifestFormat     = "oonfeewrt-release-manifest"
	ManifestVersion    = 1
	SignatureContext   = "oonfeewrt release manifest v1"
	MaxManifestBytes   = 64 << 10
	MaxSignatureBytes  = 1 << 10
	MaxArchiveBytes    = 256 << 20
	maxManifestEntries = 32
)

// Manifest is the signed list of release archives.
type Manifest struct {
	Format        string     `json:"format"`
	FormatVersion int        `json:"format_version"`
	Tag           string     `json:"tag"`
	Artifacts     []Artifact `json:"artifacts"`
}

// Artifact is one release archive.
type Artifact struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Verification failures carry a stable code for the API, the UI and the audit
// log. None of them includes text from the release server.
var (
	ErrSignatureInvalid = errors.New("the release manifest's signature does not verify against the pinned signing key")
	ErrManifestInvalid  = errors.New("the release manifest is malformed")
)

// ParsePublicKey reads a pinned key: the 32-byte Ed25519 public key in
// standard base64.
func ParsePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("the pinned release-signing key is not a base64 Ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}

// KeyFingerprint names a public key for people: the first 16 bytes of its
// SHA-256, in groups of four hex digits.
func KeyFingerprint(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	encoded := hex.EncodeToString(sum[:16])
	groups := make([]string, 0, len(encoded)/4)
	for i := 0; i < len(encoded); i += 4 {
		groups = append(groups, encoded[i:i+4])
	}
	return strings.Join(groups, ":")
}

// SignManifest returns the signature file for manifest bytes. Release tooling
// and tests use it; the controller never holds a private key.
func SignManifest(key ed25519.PrivateKey, manifest []byte) ([]byte, error) {
	signature, err := key.Sign(nil, manifest, &ed25519.Options{Context: SignatureContext})
	if err != nil {
		return nil, err
	}
	return []byte(base64.StdEncoding.EncodeToString(signature) + "\n"), nil
}

// VerifyManifest checks the signature first, and only then parses the
// manifest, so unsigned bytes are never interpreted.
func VerifyManifest(key ed25519.PublicKey, manifest, signatureFile []byte) (Manifest, error) {
	if len(key) != ed25519.PublicKeySize {
		return Manifest{}, ErrSignatureInvalid
	}
	text := strings.TrimSuffix(string(signatureFile), "\n")
	signature, err := base64.StdEncoding.Strict().DecodeString(text)
	if err != nil || len(signature) != ed25519.SignatureSize || len(manifest) == 0 || len(manifest) > MaxManifestBytes {
		return Manifest{}, ErrSignatureInvalid
	}
	if err := ed25519.VerifyWithOptions(key, manifest, signature, &ed25519.Options{Context: SignatureContext}); err != nil {
		return Manifest{}, ErrSignatureInvalid
	}
	var out Manifest
	decoder := json.NewDecoder(bytes.NewReader(manifest))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil || decoder.More() {
		return Manifest{}, ErrManifestInvalid
	}
	if out.Format != ManifestFormat || out.FormatVersion != ManifestVersion {
		return Manifest{}, ErrManifestInvalid
	}
	v, ok := parseReleaseTag(out.Tag)
	if !ok || len(out.Artifacts) == 0 || len(out.Artifacts) > maxManifestEntries {
		return Manifest{}, ErrManifestInvalid
	}
	seen := map[string]bool{}
	for _, a := range out.Artifacts {
		if a.Name != ArchiveName(v.String(), a.OS, a.Arch) || seen[a.Name] ||
			a.Size <= 0 || a.Size > MaxArchiveBytes || len(a.SHA256) != 64 || !validLowerHexString(a.SHA256) {
			return Manifest{}, ErrManifestInvalid
		}
		seen[a.Name] = true
	}
	return out, nil
}

// ArchiveName is the release archive name tools/release-build.sh produces.
func ArchiveName(version, goos, goarch string) string {
	return fmt.Sprintf("oonfeewrt_%s_%s_%s.tar.gz", version, goos, goarch)
}

// Artifact returns this platform's archive from a verified manifest.
func (m Manifest) Artifact(goos, goarch string) (Artifact, bool) {
	for _, a := range m.Artifacts {
		if a.OS == goos && a.Arch == goarch {
			return a, true
		}
	}
	return Artifact{}, false
}

// IsNewerRelease reports whether tag is a stable release strictly newer than
// the running version. Anything unparseable is not newer.
func IsNewerRelease(tag, current string) bool {
	target, ok := parseReleaseTag(tag)
	if !ok {
		return false
	}
	running, _, ok := parseCurrent(current)
	return ok && target.compare(running) > 0
}

func validLowerHexString(value string) bool {
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
