package speedtest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/netguard"
)

// The providers an owner can choose (Phase 23, D33). Each is reached with the
// standard library over plain HTTP(S) and fits the HTTP runner:
//
//   - Cloudflare, the default, at fixed endpoints (Phase 4).
//   - LibreSpeed, on a server the owner runs: LibreSpeed is software anyone
//     can host (LGPL-3.0), and its backend documents garbage.php and empty.php
//     as the test endpoints a client calls. The servers librespeed.org lists
//     are volunteers' machines with no published terms for third-party
//     clients, so only the owner's own server is offered.
//
// M-Lab NDT7 (WebSocket, which the standard library has no client for, and
// terms that require the client's developer to publish a GDPR privacy policy
// while every test's public IP is published indefinitely) and Ookla (its own
// client) are left out; the Phase 23 report gives the reasons.
const (
	ProviderCloudflare = "cloudflare"
	ProviderLibreSpeed = "librespeed"
)

// The names recorded with each test and shown to the reader. History rows
// from before Phase 23 already say "Cloudflare".
const (
	ProviderCloudflareName = "Cloudflare"
	ProviderLibreSpeedName = "LibreSpeed"
	// CloudflareEndpoint is the fixed origin every Cloudflare test runs
	// against and is recorded with.
	CloudflareEndpoint = "https://speed.cloudflare.com"
)

// MaxServerURLBytes bounds an owner-entered server address.
const MaxServerURLBytes = 256

// The paths of LibreSpeed's backend under the server address: the layout of
// the PHP backend's "backend/" folder, which speedtest-go serves too.
const (
	libreSpeedDownloadPath = "backend/garbage.php"
	libreSpeedUploadPath   = "backend/empty.php"
)

// ProviderSetting is the owner's choice. ServerURL is set only for a provider
// on the owner's own server, and then in NormalizeServerURL's form.
type ProviderSetting struct {
	Provider  string
	ServerURL string
}

var (
	ErrUnknownProvider = errors.New("speedtest: unknown provider")
	ErrServerURL       = errors.New("speedtest: the server address must be an http:// or https:// address with a host, " +
		"no user name or password, query or fragment, and a plain path")
	ErrServerHost = errors.New("speedtest: the server must be on this network or the internet, not a loopback (localhost), " +
		"link-local, cloud-metadata, shared, documentation or other reserved address; enter an internationalised name in its xn-- form")
)

// ValidateProviderSetting reports whether s can be saved: a known provider,
// and a server address exactly when the provider needs one, already in its
// normal form.
func ValidateProviderSetting(s ProviderSetting) error {
	switch s.Provider {
	case ProviderCloudflare:
		if s.ServerURL != "" {
			return errors.New("speedtest: Cloudflare takes no server address")
		}
		return nil
	case ProviderLibreSpeed:
		normal, err := NormalizeServerURL(s.ServerURL)
		if err != nil {
			return err
		}
		if normal != s.ServerURL {
			return ErrServerURL
		}
		return nil
	default:
		return ErrUnknownProvider
	}
}

// NormalizeServerURL checks an owner-entered LibreSpeed server address and
// returns it as scheme://host[:port]/path/ with a lower-case scheme and host,
// an IP address in its canonical form, and one trailing slash. The address is
// the base the backend paths are appended to, so anything that would change
// where a request goes beyond that (credentials, a query, a fragment, dot
// segments, escapes, an IPv6 zone) is refused rather than rewritten. A host
// netguard would refuse to dial is refused here too, so the owner hears it
// when saving rather than when running.
func NormalizeServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxServerURLBytes || strings.ContainsAny(raw, "%#\\") {
		return "", ErrServerURL
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] >= 0x7f {
			return "", ErrServerURL
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawPath != "" {
		return "", ErrServerURL
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return "", ErrServerURL
	}
	host, err := serverHost(strings.ToLower(u.Hostname()))
	if err != nil {
		return "", err
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || port[0] == '0' || n < 1 || n > 65535 {
			return "", ErrServerURL
		}
		host += ":" + port
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		return "", ErrServerURL
	}
	if !strings.HasSuffix(path, "/") {
		path += "/"
	}
	segments := []string{}
	if path != "/" {
		segments = strings.Split(path[1:len(path)-1], "/")
	}
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			return "", ErrServerURL
		}
		for _, c := range segment {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~", c)) {
				return "", ErrServerURL
			}
		}
	}
	normal := scheme + "://" + host + path
	if len(normal) > MaxServerURLBytes {
		return "", ErrServerURL
	}
	return normal, nil
}

// serverHost is a lower-case host in the form it is saved: an address
// netguard allows, IPv6 in brackets, or a DNS name that is not localhost.
func serverHost(host string) (string, error) {
	if address, err := netip.ParseAddr(host); err == nil {
		if !netguard.Allowed(address) {
			return "", ErrServerHost
		}
		if address = address.Unmap(); address.Is6() {
			return "[" + address.String() + "]", nil
		}
		return address.String(), nil
	}
	if !netguard.ValidHostname(host) {
		return "", ErrServerHost
	}
	// Always loopback (RFC 6761).
	if name := strings.TrimSuffix(host, "."); name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return "", ErrServerHost
	}
	return host, nil
}

// Network is how a test reaches the owner's own server. Zero fields are the
// system resolver and a plain dialer; tests replace them to reach a fake.
type Network struct {
	Lookup netguard.Lookup
	Dial   netguard.DialFunc
}

// client is the HTTP client of a test against the owner's server: every
// connection goes through netguard to an address it allows, and never
// through an environment proxy, which would carry the test somewhere the
// disclosure does not name.
func (n Network) client(timeout time.Duration) *http.Client {
	lookup, dial := n.Lookup, n.Dial
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	if dial == nil {
		dial = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	return &http.Client{Timeout: timeout, Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			return netguard.Dial(ctx, address, lookup, dial)
		},
		TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 16 << 10,
	}}
}

// HTTPConfigFor is the runner configuration of a saved setting, with the
// same byte, latency and time bounds for every provider, so the disclosed
// data use does not change with the choice. A test against the owner's own
// server connects over network.
func HTTPConfigFor(s ProviderSetting, network Network) (HTTPConfig, error) {
	if err := ValidateProviderSetting(s); err != nil {
		return HTTPConfig{}, err
	}
	cfg := DefaultHTTPConfig()
	if s.Provider == ProviderLibreSpeed {
		cfg.Provider, cfg.Protocol = ProviderLibreSpeedName, ProtocolLibreSpeed
		cfg.DownloadURL = s.ServerURL + libreSpeedDownloadPath
		cfg.UploadURL = s.ServerURL + libreSpeedUploadPath
		cfg.Client = network.client(cfg.MaxDuration)
	}
	return cfg, nil
}

// ComparesWithPlan reports whether a result from provider at endpoint
// measured the internet connection, so that it can be compared with the plan
// bought from the internet provider. Only Cloudflare's, at its fixed origin,
// does: a LibreSpeed result measured the path to the owner's own server,
// which may never leave the local network, and a provider this controller
// does not know, or a Cloudflare row with another endpoint (a restored or
// hand-edited row), is not taken as an internet measurement.
func ComparesWithPlan(provider, endpoint string) bool {
	return provider == ProviderCloudflareName && endpoint == CloudflareEndpoint
}
