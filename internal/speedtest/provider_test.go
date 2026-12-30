package speedtest

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeNetwork resolves names from hosts and connects every dial to the fake
// server, recording the checked address it was asked for, so a test reaches
// a local fake through the same guard a real server is reached through.
func fakeNetwork(server *httptest.Server, hosts map[string]string, dialed *[]string) Network {
	return Network{
		Lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
			ip, ok := hosts[host]
			if !ok {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			*dialed = append(*dialed, address)
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
}

// fakeLibreSpeed answers as LibreSpeed's backend documents garbage.php and
// empty.php: ckSize chunks of 1 MiB (4 when absent, at most 1024), and an
// empty answer to any request to empty.php after reading its body. It
// records every request it is sent.
type fakeLibreSpeed struct {
	mu       sync.Mutex
	requests []string
	uploaded int64
}

func (f *fakeLibreSpeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if r.Method == http.MethodPost {
		f.uploaded += n
	}
	f.mu.Unlock()
	switch r.URL.Path {
	case "/speedtest/backend/garbage.php":
		chunks := int64(4)
		if v, err := strconv.ParseInt(r.URL.Query().Get("ckSize"), 10, 64); err == nil && v > 0 {
			chunks = min(v, 1024)
		}
		_, _ = io.CopyN(w, zeroReader{}, chunks*libreSpeedChunk)
	case "/speedtest/backend/empty.php":
	default:
		http.NotFound(w, r)
	}
}

// A LibreSpeed server at a path runs the same bounded test as Cloudflare:
// the latency probes are GETs of empty.php, the download asks garbage.php
// for exactly the disclosed bytes as whole chunks, and the upload posts them
// to empty.php, all under the server's own path, which is the endpoint the
// test is recorded against. The connection goes to the address the name
// resolved to and was checked, and none is left open once the test is over,
// even to a server that keeps connections alive.
func TestLibreSpeedRunsTheDisclosedTestAgainstTheOwnersServer(t *testing.T) {
	fake := &fakeLibreSpeed{}
	server := httptest.NewUnstartedServer(fake)
	var open atomic.Int64
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}
	server.Start()
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	base := "http://librespeed.lan:" + port + "/speedtest/"
	var dialed []string
	cfg, err := HTTPConfigFor(ProviderSetting{Provider: ProviderLibreSpeed, ServerURL: base},
		fakeNetwork(server, map[string]string{"librespeed.lan": "10.20.30.40"}, &dialed))
	if err != nil {
		t.Fatal(err)
	}
	runner, err := NewHTTPRunner(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := runner.Descriptor()
	if d.Provider != ProviderLibreSpeedName || d.Endpoint != base ||
		d.DownloadEndpoint != base+"backend/garbage.php" || d.UploadEndpoint != base+"backend/empty.php" ||
		d.EstimatedBytes != 15<<20 {
		t.Fatalf("descriptor=%+v", d)
	}
	cloudflare, err := NewHTTPRunner(DefaultHTTPConfig())
	if err != nil {
		t.Fatal(err)
	}
	if d.PlanID() == cloudflare.Descriptor().PlanID() || d.EstimatedBytes != cloudflare.Descriptor().EstimatedBytes {
		t.Fatal("the LibreSpeed plan must differ from Cloudflare's only in where it runs")
	}
	result, err := runner.Run(context.Background(), func(Progress) {})
	if err != nil {
		t.Fatal(err)
	}
	if result.BytesDownloaded != 10<<20 || result.BytesUploaded != 5<<20 || result.DownloadMbps == nil || result.UploadMbps == nil {
		t.Fatalf("result=%+v", result)
	}
	if len(dialed) == 0 || dialed[0] != "10.20.30.40:"+port {
		t.Fatalf("dialed=%q", dialed)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	want := []string{}
	for range defaultLatencyRuns {
		want = append(want, "GET /speedtest/backend/empty.php")
	}
	want = append(want, "GET /speedtest/backend/garbage.php?ckSize=10", "POST /speedtest/backend/empty.php")
	if strings.Join(fake.requests, "\n") != strings.Join(want, "\n") || fake.uploaded != 5<<20 {
		t.Fatalf("requests=%q uploaded=%d", fake.requests, fake.uploaded)
	}
	for deadline := time.Now().Add(2 * time.Second); open.Load() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d connections to the server still open after the test", open.Load())
		}
	}
}

// Two installations on one host are two endpoints, so their results are
// never one series.
func TestLibreSpeedEndpointKeepsTheInstallationPath(t *testing.T) {
	endpoints := map[string]bool{}
	for _, base := range []string{"http://10.0.0.5/office/", "http://10.0.0.5/lab/"} {
		cfg, err := HTTPConfigFor(ProviderSetting{Provider: ProviderLibreSpeed, ServerURL: base}, Network{})
		if err != nil {
			t.Fatal(err)
		}
		runner, err := NewHTTPRunner(cfg)
		if err != nil {
			t.Fatal(err)
		}
		endpoints[runner.Descriptor().Endpoint] = true
	}
	if len(endpoints) != 2 || !endpoints["http://10.0.0.5/office/"] {
		t.Fatalf("endpoints=%v", endpoints)
	}
}

// A name that resolves to the controller host, link-local or cloud metadata
// is refused when the test connects, before any request is sent, even though
// the name itself was accepted when saved.
func TestLibreSpeedRefusesANameThatResolvesToARestrictedAddress(t *testing.T) {
	fake := &fakeLibreSpeed{}
	server := httptest.NewServer(fake)
	defer server.Close()
	for _, ip := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "100.64.0.1"} {
		var dialed []string
		cfg, err := HTTPConfigFor(ProviderSetting{Provider: ProviderLibreSpeed, ServerURL: "http://librespeed.lan/"},
			fakeNetwork(server, map[string]string{"librespeed.lan": ip}, &dialed))
		if err != nil {
			t.Fatal(err)
		}
		runner, err := NewHTTPRunner(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runner.Run(context.Background(), func(Progress) {}); err == nil || len(dialed) != 0 {
			t.Fatalf("%s: err=%v dialed=%q", ip, err, dialed)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 0 {
		t.Fatalf("requests=%q", fake.requests)
	}
}

func TestLibreSpeedDownloadMustBeWholeChunks(t *testing.T) {
	cfg, err := HTTPConfigFor(ProviderSetting{Provider: ProviderLibreSpeed, ServerURL: "https://speed.example/"}, Network{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DownloadBytes = libreSpeedChunk + 1
	if _, err := NewHTTPRunner(cfg); err == nil {
		t.Fatal("accepted a download garbage.php cannot be asked for")
	}
}

// The address the owner types is the base of every test request, so it is
// accepted only as scheme, host, optional port and a plain path, and saved
// in one normal form; anything that could move a request elsewhere, or that
// would be rewritten silently, is refused, and so is a host the test would
// not be allowed to connect to.
func TestNormalizeServerURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Speed.Example":              "https://speed.example/",
		" HTTP://speed.example:8080/st ":     "http://speed.example:8080/st/",
		"https://speed.example/a/b-c_d.e~f/": "https://speed.example/a/b-c_d.e~f/",
		"http://[FD12:0::1]:81/":             "http://[fd12::1]:81/",
		"http://192.168.1.7":                 "http://192.168.1.7/",
		"http://[::ffff:10.0.0.7]/x":         "http://10.0.0.7/x/",
		"https://xn--bcher-kva.example/":     "https://xn--bcher-kva.example/",
		"http://speedtest.lan.:8989/":        "http://speedtest.lan.:8989/",
	} {
		if got, err := NormalizeServerURL(raw); err != nil || got != want {
			t.Errorf("NormalizeServerURL(%q)=%q,%v want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"", "speed.example", "ftp://speed.example/", "https://user:pw@speed.example/", "https://user@speed.example/",
		"https://speed.example/?x=1", "https://speed.example/?", "https://speed.example/#x", "https://speed.example/#",
		"https:///path", "https://speed.example:0/", "https://speed.example:65536/", "https://speed.example:/",
		"https://speed.example:08080/", "https://speed.example/a/../b", "https://speed.example/./a", "https://speed.example//a",
		"https://speed.example/a%2Fb", "https://speed.example/a b", "https://speed.example/%61", "javascript:alert(1)",
		"https:speed.example", "https://speed.example/" + strings.Repeat("a", MaxServerURLBytes),
		// Hosts: escapes, zones, non-ASCII, and addresses netguard refuses.
		"http://speed%2eexample/", "http://[fe80::1%25en0]/", "https://bücher.example/", "http://speed_example/",
		"http://localhost/", "http://speed.localhost/", "http://127.0.0.1/", "http://[::1]/", "http://169.254.169.254/",
		"http://100.64.0.1/", "http://192.0.2.7/", "http://[2001:db8::1]/", "http://0.0.0.0/", "http://[fd12::1/",
		"http://speed.example\\@10.0.0.1/",
	} {
		if got, err := NormalizeServerURL(raw); err == nil {
			t.Errorf("NormalizeServerURL(%q) accepted as %q", raw, got)
		}
	}
}

func TestValidateProviderSetting(t *testing.T) {
	for _, ok := range []ProviderSetting{
		{Provider: ProviderCloudflare},
		{Provider: ProviderLibreSpeed, ServerURL: "https://speed.example/"},
	} {
		if err := ValidateProviderSetting(ok); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for _, bad := range []ProviderSetting{
		{Provider: ""}, {Provider: "ookla"}, {Provider: "Cloudflare"},
		{Provider: ProviderCloudflare, ServerURL: "https://speed.example/"},
		{Provider: ProviderLibreSpeed},
		{Provider: ProviderLibreSpeed, ServerURL: "https://Speed.example"},
	} {
		if err := ValidateProviderSetting(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}
