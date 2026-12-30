package updates

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// DefaultSourceBase is where official releases are published. The release
// check reads <base>'s API mirror (api.github.com) and downloads come from
// <base>/releases/download/<tag>/.
const DefaultSourceBase = "https://github.com/aiden0rchad/oonfeeWRT"

// Source names where the controller reads release metadata and downloads
// release files. The zero value is the official GitHub repository.
//
// Override is for testing against a local fake release server only. The
// pinned signing key is what proves origin, so an override cannot make the
// controller install anything the pinned key did not sign; it only changes
// where the bytes are fetched from, and the Updates screen names it.
type Source struct {
	Override string
}

// ParseSourceOverride validates a test release source: http(s), no user
// information, query or fragment, and plain HTTP only to a loopback address.
func ParseSourceOverride(raw string) (Source, error) {
	if raw == "" {
		return Source{}, nil
	}
	invalid := errors.New("release source override must be an http(s) URL without credentials, query or fragment; plain http is allowed only to a loopback address")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		len(raw) > 256 || strings.ContainsAny(raw, " \t\r\n") {
		return Source{}, invalid
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return Source{}, invalid
		}
	default:
		return Source{}, invalid
	}
	return Source{Override: strings.TrimRight(u.String(), "/")}, nil
}

// Overridden reports whether a test source replaces the official releases.
func (s Source) Overridden() bool { return s.Override != "" }

// Base is the human-readable release location shown on the Updates screen.
func (s Source) Base() string {
	if s.Override != "" {
		return s.Override
	}
	return DefaultSourceBase
}

func (s Source) latestEndpoint() string {
	if s.Override != "" {
		return s.Override + "/repos/aiden0rchad/oonfeeWRT/releases/latest"
	}
	return Endpoint
}

func (s Source) releaseOrigin() string {
	if s.Override != "" {
		return s.Override + "/releases/tag/"
	}
	return ReleaseOrigin
}

// DownloadURL is the address of one file attached to a release.
func (s Source) DownloadURL(tag, name string) string {
	return s.Base() + "/releases/download/" + url.PathEscape(tag) + "/" + url.PathEscape(name)
}
