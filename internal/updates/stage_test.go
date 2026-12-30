package updates

import (
	"context"
	"errors"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

func TestStagerDistinguishesMissingSignature(t *testing.T) {
	for _, name := range []string{ManifestName, SignatureName, ArchiveName("0.1.9", runtime.GOOS, runtime.GOARCH)} {
		t.Run(name, func(t *testing.T) {
			pub, priv := newKey(t)
			release := &fakeRelease{}
			release.publish(t, priv, "v0.1.9", "v0.1.9", releaseArchive(t, "0.1.9", []byte("new")), "")
			delete(release.files, "v0.1.9/"+name)
			server := httptest.NewServer(release)
			defer server.Close()
			stager, dir := stagerFor(t, server, pub)
			_, err := stager.get(context.Background(), "v0.1.9", name)
			var install *InstallError
			want := "download_failed"
			if name == SignatureName {
				want = "not_signed_yet"
			}
			if !errors.As(err, &install) || install.Code != want {
				t.Fatalf("missing %s: %v, want %s", name, err, want)
			}
			if name == SignatureName {
				_, err = stager.Run(context.Background(), "v0.1.9", "v0.1.8", nil)
				if !errors.As(err, &install) || install.Code != want || !strings.Contains(install.Message, "has not been signed yet") {
					t.Fatalf("unsigned release: %v", err)
				}
			}
			assertNothingStaged(t, dir)
		})
	}
}
