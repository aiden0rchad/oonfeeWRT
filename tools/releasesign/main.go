// Command releasesign makes and signs the release manifest that "Update now"
// requires (D34). The private key never belongs in this repository: keep it
// offline, and pin its public key in release builds with
// -ldflags "-X main.releaseSigningKey=<public key>".
//
//	releasesign keygen -out <private-key-file>      prints the public key to pin
//	releasesign manifest -tag v0.1.9 -dir dist       writes dist/oonfeewrt-release.json
//	releasesign sign -key <private-key-file> -dir dist   writes dist/oonfeewrt-release.json.sig
//	releasesign pubkey -key <private-key-file>       prints the public key again
//
// It uses only the standard library and makes no network call.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "releasesign:", err)
		os.Exit(2)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: releasesign keygen|pubkey|manifest|sign [flags]")
	}
	flags := flag.NewFlagSet("releasesign "+args[0], flag.ContinueOnError)
	keyPath := flags.String("key", "", "private key file")
	outPath := flags.String("out", "", "private key file to create (keygen)")
	tag := flags.String("tag", "", "release tag, e.g. v0.1.9 (manifest)")
	dir := flags.String("dir", "", "release output directory holding the archives")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "keygen":
		if *outPath == "" {
			return errors.New("keygen needs -out")
		}
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(*outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed()))
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, base64.StdEncoding.EncodeToString(pub))
		return err
	case "pubkey":
		priv, err := readKey(*keyPath)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)))
		return err
	case "manifest":
		return writeManifest(*tag, *dir)
	case "sign":
		priv, err := readKey(*keyPath)
		if err != nil {
			return err
		}
		manifest, err := os.ReadFile(filepath.Join(*dir, updates.ManifestName))
		if err != nil {
			return err
		}
		signature, err := updates.SignManifest(priv, manifest)
		if err != nil {
			return err
		}
		checked, err := updates.VerifyManifest(priv.Public().(ed25519.PublicKey), manifest, signature)
		if err != nil {
			return fmt.Errorf("the manifest does not verify after signing: %w", err)
		}
		// Sign only what is on this machine: every listed archive must be
		// here with the listed size and SHA-256.
		for _, a := range checked.Artifacts {
			data, err := os.ReadFile(filepath.Join(*dir, a.Name))
			if err != nil {
				return fmt.Errorf("%s is listed but not here: %w", a.Name, err)
			}
			sum := sha256.Sum256(data)
			if int64(len(data)) != a.Size || hex.EncodeToString(sum[:]) != a.SHA256 {
				return fmt.Errorf("%s does not match the manifest; nothing was signed", a.Name)
			}
		}
		return os.WriteFile(filepath.Join(*dir, updates.SignatureName), signature, 0o644)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func readKey(path string) (ed25519.PrivateKey, error) {
	if path == "" {
		return nil, errors.New("needs -key")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the key file is not a base64 Ed25519 seed")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// writeManifest lists every oonfeewrt_<version>_<os>_<arch>.tar.gz in dir.
func writeManifest(tag, dir string) error {
	if !strings.HasPrefix(tag, "v") || dir == "" {
		return errors.New("manifest needs -tag vX.Y.Z and -dir")
	}
	version := strings.TrimPrefix(tag, "v")
	prefix := "oonfeewrt_" + version + "_"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	manifest := updates.Manifest{Format: updates.ManifestFormat, FormatVersion: updates.ManifestVersion, Tag: tag}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		goos, goarch, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".tar.gz"), "_")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		manifest.Artifacts = append(manifest.Artifacts, updates.Artifact{Name: name, OS: goos, Arch: goarch,
			Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
	}
	if len(manifest.Artifacts) == 0 {
		return fmt.Errorf("no %s*.tar.gz archives in %s", prefix, dir)
	}
	sort.Slice(manifest.Artifacts, func(i, j int) bool { return manifest.Artifacts[i].Name < manifest.Artifacts[j].Name })
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, updates.ManifestName), append(raw, '\n'), 0o644)
}
