package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// bearer sends a request authenticated only by an API token: no cookie, no
// CSRF header, over TLS.
func (h *harness) bearer(method, path, secret string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	var payload *bytes.Reader
	if body != nil {
		blob, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		payload = bytes.NewReader(blob)
	} else {
		payload = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, payload)
	req.Host = testSetupHost
	req.RemoteAddr = "192.0.2.20:4000"
	req.TLS = &tls.ConnectionState{}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	return w
}

// secure is h.do over TLS, which token creation requires.
func (h *harness) secure(method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	return backupDo(h, method, path, body, "192.0.2.10:12345", true)
}

func (h *harness) createToken(body map[string]any) (int64, string) {
	h.t.Helper()
	w := h.secure(http.MethodPost, "/api/v1/tokens", body)
	if w.Code != http.StatusCreated {
		h.t.Fatalf("create token: %d %s", w.Code, w.Body.String())
	}
	v := h.json(w)
	secret, _ := v["secret"].(string)
	token, _ := v["token"].(map[string]any)
	id, _ := token["id"].(float64)
	if secret == "" || id == 0 {
		h.t.Fatalf("create token response: %s", w.Body.String())
	}
	return int64(id), secret
}

func (h *harness) auditCount(event string) int {
	h.t.Helper()
	var n int
	if err := h.db.SQL().QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM events WHERE category='audit' AND event=?`, event).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestAPITokenDefaultsToViewerAndSecretIsShownOnce(t *testing.T) {
	h := newHarness(t)
	h.setup()
	w := h.secure(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "grafana"})
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	created := h.json(w)
	secret := created["secret"].(string)
	token := created["token"].(map[string]any)
	if token["role"] != "viewer" {
		t.Fatalf("default role=%v want viewer", token["role"])
	}

	list := h.do(http.MethodGet, "/api/v1/tokens", nil)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), secret) ||
		strings.Contains(list.Body.String(), "secret") {
		t.Fatalf("list exposes the secret: %d %s", list.Code, list.Body.String())
	}
	var stored []byte
	if err := h.db.SQL().QueryRow(`SELECT secret_hash FROM api_tokens`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(secret)) || len(stored) != 32 {
		t.Fatalf("stored value is not a digest: %x", stored)
	}

	if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
		t.Fatalf("viewer token read: %d %s", w.Code, w.Body.String())
	}
	assertCodedError(t, h.bearer(http.MethodPost, "/api/v1/site/name", secret,
		map[string]string{"name": "x"}), http.StatusForbidden, "insufficient_role")
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/tokens", secret, nil),
		http.StatusForbidden, "insufficient_role")
}

func TestAPITokenCeilingCannotBeOwner(t *testing.T) {
	h := newHarness(t)
	h.setup()
	assertCodedError(t, h.secure(http.MethodPost, "/api/v1/tokens",
		map[string]any{"name": "x", "role": "owner"}), http.StatusBadRequest, "invalid_role")
}

// A long-lived secret never crosses a network in the clear: plain HTTP from a
// remote address can neither mint a token nor present one, and the refusal is
// not an invalid-token answer that would let it be guessed. A live token
// that was sent in the clear is audited so its owner can revoke it, once per
// interval however often the script retries.
func TestAPITokenRequiresSecureTransport(t *testing.T) {
	h := newHarness(t)
	h.setup()
	assertCodedError(t, h.do(http.MethodPost, "/api/v1/tokens", map[string]any{"name": "x"}),
		http.StatusUpgradeRequired, "secure_transport_required")
	_, secret := h.createToken(map[string]any{"name": "x"})
	h.srv.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32")}
	for _, c := range []struct {
		name, remote string
		headers      map[string]string
		ok           bool
	}{
		{"remote plain HTTP", "192.0.2.20:4000", nil, false},
		{"remote claiming https", "192.0.2.20:4000", map[string]string{"X-Forwarded-Proto": "https"}, false},
		{"direct loopback", "127.0.0.1:4000", nil, true},
		{"loopback proxy, https", "127.0.0.1:4000", map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"loopback proxy, http", "127.0.0.1:4000", map[string]string{"X-Forwarded-Proto": "http"}, false},
		{"loopback proxy, no scheme", "127.0.0.1:4000", map[string]string{"X-Forwarded-For": "192.0.2.20"}, false},
		{"trusted proxy, https", "198.51.100.7:4000", map[string]string{"X-Forwarded-Proto": "https"}, true},
		{"trusted proxy, http", "198.51.100.7:4000", map[string]string{"X-Forwarded-Proto": "http"}, false},
		{"trusted proxy, no headers", "198.51.100.7:4000", nil, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
		req.Host = testSetupHost
		req.RemoteAddr = c.remote
		req.Header.Set("Authorization", "Bearer "+secret)
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		if c.ok {
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", c.name, w.Code, w.Body.String())
			}
			continue
		}
		if w.Code != http.StatusUpgradeRequired {
			t.Fatalf("%s: %d %s, want 426", c.name, w.Code, w.Body.String())
		}
	}
	plain := func(secret string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
		req.Host = testSetupHost
		req.RemoteAddr = "192.0.2.20:4000"
		req.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		assertCodedError(t, w, http.StatusUpgradeRequired, "secure_transport_required")
	}
	if n := h.auditCount("auth.api_token_insecure_transport"); n != 1 {
		t.Fatalf("insecure-transport audit rows=%d want 1", n)
	}
	var detail string
	if err := h.db.SQL().QueryRow(`SELECT detail_json FROM events
WHERE event='auth.api_token_insecure_transport'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, `"addr":"192.0.2.20"`) || !strings.Contains(detail, `"token_name":"x"`) ||
		strings.Contains(detail, secret) {
		t.Fatalf("insecure-transport audit detail=%s", detail)
	}
	plain(apiTokenPrefix + strings.Repeat("Z", apiTokenSecretLength-len(apiTokenPrefix)))
	if n := h.auditCount("auth.api_token_insecure_transport"); n != 1 {
		t.Fatalf("an unknown token sent in the clear was audited: rows=%d", n)
	}
	later := time.Now().Add(apiTokenInsecureAuditInterval + time.Minute)
	h.srv.Now = func() time.Time { return later }
	plain(secret)
	if n := h.auditCount("auth.api_token_insecure_transport"); n != 2 {
		t.Fatalf("insecure-transport audit rows after the interval=%d want 2", n)
	}
}

// Behind a proxy every token request comes from the proxy's address, so the
// client address a trusted proxy reports is recorded beside it; one any other
// peer reports is not.
func TestAPITokenAuditRecordsProxyReportedClient(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "proxied", "role": "admin"})
	h.srv.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32")}
	send := func(remote string, tlsDirect bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/site/name", strings.NewReader(`{"name":"Lab"}`))
		req.Host = testSetupHost
		req.RemoteAddr = remote
		if tlsDirect {
			req.TLS = &tls.ConnectionState{}
		} else {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Add("X-Forwarded-For", "203.0.113.9, 192.0.2.77")
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", remote, w.Code, w.Body.String())
		}
	}
	field := func(event, key string) []string {
		t.Helper()
		rows, err := h.db.SQL().Query(`SELECT COALESCE(json_extract(detail_json,'$.'||?),'')
FROM events WHERE event=? ORDER BY id`, key, event)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	send("198.51.100.7:4000", false)
	send("192.0.2.20:4000", true)
	if got := field("auth.api_token_first_used", "forwarded_for"); len(got) != 1 || got[0] != "192.0.2.77" {
		t.Fatalf("first-use forwarded_for=%q", got)
	}
	if got := field("auth.api_token_request", "addr"); len(got) != 2 ||
		got[0] != "198.51.100.7" || got[1] != "192.0.2.20" {
		t.Fatalf("request addr=%q", got)
	}
	if got := field("auth.api_token_request", "forwarded_for"); len(got) != 2 ||
		got[0] != "192.0.2.77" || got[1] != "" {
		t.Fatalf("request forwarded_for=%q", got)
	}
}

func TestAPITokenNeverReachesStepUpOrSessionRoutes(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "ci", "role": "admin"})
	for _, route := range h.srv.reauthenticatedRoutes() {
		method, path, _ := strings.Cut(route.pattern, " ")
		path = strings.NewReplacer("{id}", "1", "{session_id}", "x").Replace(path)
		w := h.bearer(method, path, secret, map[string]any{})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s by token: %d %s", route.pattern, w.Code, w.Body.String())
		}
	}
	for pattern := range sessionOnlyRoutes {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.ReplaceAll(path, "{session_id}", "x")
		assertCodedError(t, h.bearer(method, path, secret, map[string]any{}),
			http.StatusForbidden, "session_required")
	}

	// Even a principal at owner rank is refused by the step-up gate when it
	// came from a token: a token can never be reauthenticated.
	hit := false
	handler := h.srv.requireRecentReauth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hit = true
	}))
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), sessionCtxKey,
		&session{role: store.RoleOwner, tokenID: 1, reauthenticatedAt: time.Now()}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if hit || w.Code != http.StatusForbidden {
		t.Fatalf("token principal passed step-up: hit=%v status=%d", hit, w.Code)
	}
}

func TestAPITokenSkipsCSRFButCookieSessionsKeepIt(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "ops", "role": "admin"})
	if w := h.bearer(http.MethodPost, "/api/v1/site/name", secret,
		map[string]string{"name": "Lab"}); w.Code != http.StatusOK {
		t.Fatalf("token write without CSRF: %d %s", w.Code, w.Body.String())
	}
	if n := h.auditCount("auth.api_token_request"); n != 1 {
		t.Fatalf("token write audit rows=%d want 1", n)
	}

	csrf := h.csrf
	h.csrf = ""
	if w := h.do(http.MethodPost, "/api/v1/site/name", map[string]string{"name": "x"}); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), csrfHeader) {
		t.Fatalf("cookie write without CSRF: %d %s", w.Code, w.Body.String())
	}
	// Another Authorization scheme is not a token: the cookie path, and its
	// CSRF check, still apply.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/site/name", strings.NewReader(`{"name":"x"}`))
	req.Host = testSetupHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Basic YTpi")
	for _, c := range h.cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), csrfHeader) {
		t.Fatalf("basic auth bypassed CSRF: %d %s", w.Code, w.Body.String())
	}
	// A bad bearer never falls back to the cookie that came with it.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	req.Host = testSetupHost
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("Authorization", "Bearer oft_wrong")
	for _, c := range h.cookies {
		req.AddCookie(c)
	}
	req.Header.Set(csrfHeader, csrf)
	w = httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	assertCodedError(t, w, http.StatusUnauthorized, "invalid_token")
}

func TestAPITokenRevokedOrExpiredFailsAtOnce(t *testing.T) {
	h := newHarness(t)
	h.setup()
	id, secret := h.createToken(map[string]any{"name": "a", "expires_in_days": 1})
	if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
		t.Fatalf("fresh token: %d", w.Code)
	}
	real := h.srv.Now
	h.srv.Now = func() time.Time { return time.Now().Add(24*time.Hour + time.Minute) }
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", secret, nil),
		http.StatusUnauthorized, "invalid_token")
	h.srv.Now = real

	if w := h.do(http.MethodDelete, "/api/v1/tokens/"+strconvFormat(id), nil); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", secret, nil),
		http.StatusUnauthorized, "invalid_token")
	if n := h.auditCount("auth.api_token_revoked"); n != 1 {
		t.Fatalf("revoke audit rows=%d", n)
	}
}

// A write queued behind another site change is rechecked once it holds the
// site lock: a token revoked while it waited writes nothing.
func TestAPITokenRevokedWhileQueuedWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.setup()
	id, secret := h.createToken(map[string]any{"name": "queued", "role": "admin"})
	before, err := h.db.Site(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.srv.siteMu.Lock()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- h.bearer(http.MethodPost, "/api/v1/site/name", secret, map[string]string{"name": "Queued"})
	}()
	waitTokenAttached(t, h)
	// Revoke in the store only, as an account change in another process
	// would, so the in-memory cancellation cannot be what refuses it.
	if _, err := h.db.SQL().Exec(`DELETE FROM api_tokens WHERE id=?`, id); err != nil {
		h.srv.siteMu.Unlock()
		t.Fatal(err)
	}
	h.srv.siteMu.Unlock()
	select {
	case w := <-done:
		assertCodedError(t, w, http.StatusUnauthorized, "invalid_token")
	case <-time.After(2 * time.Second):
		t.Fatal("queued token write did not finish")
	}
	after, err := h.db.Site(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != before.Name {
		t.Fatalf("revoked token renamed the site from %q to %q", before.Name, after.Name)
	}
}

func TestAPITokenRevocationCancelsInFlightRequest(t *testing.T) {
	h := newHarness(t)
	h.setup()
	id, secret := h.createToken(map[string]any{"name": "slow"})
	started, finished := make(chan struct{}), make(chan error, 1)
	handler := h.srv.requireAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		finished <- r.Context().Err()
	}))
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
		req.TLS = &tls.ConnectionState{}
		req.Header.Set("Authorization", "Bearer "+secret)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-started
	if w := h.do(http.MethodDelete, "/api/v1/tokens/"+strconvFormat(id), nil); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	select {
	case err := <-finished:
		if err != context.Canceled {
			t.Fatalf("in-flight context error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("revocation did not cancel the in-flight request")
	}
}

func TestAPITokenAccountChangesRevokeTokens(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "pw"})
	w := h.do(http.MethodPost, "/api/v1/session/password", map[string]string{
		"current_password": testPassword, "new_password": testPassword + "-new",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("password change: %d %s", w.Code, w.Body.String())
	}
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", secret, nil),
		http.StatusUnauthorized, "invalid_token")
	var reason string
	if err := h.db.SQL().QueryRow(`SELECT json_extract(detail_json,'$.reason') FROM events
WHERE event='auth.api_token_revoked'`).Scan(&reason); err != nil || reason != "password_changed" {
		t.Fatalf("revocation reason=%q err=%v", reason, err)
	}
}

func TestAPITokenFirstUseAuditedOnce(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "first"})
	for range 3 {
		if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
			t.Fatalf("read: %d", w.Code)
		}
	}
	if n := h.auditCount("auth.api_token_first_used"); n != 1 {
		t.Fatalf("first-use audit rows=%d want 1", n)
	}
	if n := h.auditCount("auth.api_token_created"); n != 1 {
		t.Fatalf("create audit rows=%d want 1", n)
	}
}

func TestAPITokenRateLimits(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	_, secret := h.createToken(map[string]any{"name": "busy"})
	for i := range apiTokenBurst {
		if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil)
	assertCodedError(t, w, http.StatusTooManyRequests, "rate_limited")
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("rate limit without Retry-After")
	}
	now = now.Add(time.Second)
	if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
		t.Fatalf("after refill: %d", w.Code)
	}

	// Invalid tokens lock the address out, but not a live token: many
	// clients may share one proxy address. A token is known from issuance,
	// so this holds for its first request too.
	_, fresh := h.createToken(map[string]any{"name": "fresh"})
	for range 10 {
		h.bearer(http.MethodGet, "/api/v1/devices", "oft_guess", nil)
	}
	now = now.Add(time.Second)
	for name, s := range map[string]string{"used": secret, "fresh": fresh} {
		if w := h.bearer(http.MethodGet, "/api/v1/devices", s, nil); w.Code != http.StatusOK {
			t.Fatalf("%s token locked out by guesses: %d %s", name, w.Code, w.Body.String())
		}
	}

	// After a restart the limiter is empty; startup loads the live tokens
	// from the store, so the lockout still does not reach them.
	h.srv.tokenKnown = newKnownTokens()
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", fresh, nil),
		http.StatusTooManyRequests, "too_many_attempts")
	if err := h.srv.LoadAPITokens(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := h.bearer(http.MethodGet, "/api/v1/devices", fresh, nil); w.Code != http.StatusOK {
		t.Fatalf("loaded token locked out: %d %s", w.Code, w.Body.String())
	}
}

// Unrecognised tokens are looked up a few at a time, so guesses cannot all
// reach SQLite before the address throttle counts them.
func TestAPITokenUnknownLookupsAreBounded(t *testing.T) {
	h := newHarness(t)
	h.setup()
	_, secret := h.createToken(map[string]any{"name": "live"})
	guess := apiTokenPrefix + strings.Repeat("A", apiTokenSecretLength-len(apiTokenPrefix))
	for range apiTokenLookupSlots {
		h.srv.tokenLookups <- struct{}{}
	}
	w := h.bearer(http.MethodGet, "/api/v1/devices", guess, nil)
	assertCodedError(t, w, http.StatusTooManyRequests, "too_many_attempts")
	if n := h.srv.tokenFailures.fails["192.0.2.20"]; n != nil {
		t.Fatalf("a refused lookup counted as a failure: %+v", n)
	}
	if w := h.bearer(http.MethodGet, "/api/v1/devices", secret, nil); w.Code != http.StatusOK {
		t.Fatalf("live token waited behind unknown lookups: %d %s", w.Code, w.Body.String())
	}
	for range apiTokenLookupSlots {
		<-h.srv.tokenLookups
	}
	assertCodedError(t, h.bearer(http.MethodGet, "/api/v1/devices", guess, nil),
		http.StatusUnauthorized, "invalid_token")
}

// waitTokenAttached returns once a token request has authenticated and been
// registered for cancellation, which is after its admission lookup.
func waitTokenAttached(t *testing.T, h *harness) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.srv.sessions.mu.Lock()
		n := len(h.srv.sessions.tokens)
		h.srv.sessions.mu.Unlock()
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("token request was not admitted")
		}
		time.Sleep(time.Millisecond)
	}
}

// A fleet apply detaches from its request, so revocation cannot cancel it.
// It rechecks the token before each device's write: a token revoked or
// expired during preflight writes nothing, and one revoked after the first
// device was written stops the apply before the next.
func TestAPITokenFleetApplyRecheckedBeforeEachDevice(t *testing.T) {
	for _, c := range []struct {
		name        string
		writeFirst  bool
		invalidate  func(h *harness, id int64)
		wantStatus  int
		wantWritten int32
	}{
		{"revoked during preflight", false, func(h *harness, id int64) {
			if _, err := h.db.SQL().Exec(`DELETE FROM api_tokens WHERE id=?`, id); err != nil {
				h.t.Fatal(err)
			}
		}, http.StatusUnauthorized, 0},
		{"expired during preflight", false, func(h *harness, _ int64) {
			h.srv.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
		}, http.StatusUnauthorized, 0},
		{"revoked after the first write", true, func(h *harness, id int64) {
			if w := h.do(http.MethodDelete, "/api/v1/tokens/"+strconvFormat(id), nil); w.Code != http.StatusOK {
				h.t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
			}
		}, http.StatusOK, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.setup()
			id, secret := h.createToken(map[string]any{"name": "apply", "role": "admin", "expires_in_days": 1})
			preflight, proceed := make(chan struct{}), make(chan struct{})
			var written atomic.Int32
			h.srv.Provision = applyOperationProvisioner{apply: func(ctx context.Context,
				_ ApplyRequest) (*ApplyResult, error) {
				if c.writeFirst {
					if err := CheckRouterWrite(ctx); err != nil {
						return nil, err
					}
					written.Add(1)
				}
				close(preflight)
				<-proceed
				// The next device's write.
				if err := CheckRouterWrite(ctx); err != nil {
					if written.Load() == 0 {
						return nil, err
					}
					return &ApplyResult{Devices: []DeviceApply{}, Aborted: true, AbortedAfter: "first"}, nil
				}
				written.Add(1)
				return &ApplyResult{Devices: []DeviceApply{}}, nil
			}}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				done <- h.bearer(http.MethodPost, "/api/v1/site/apply", secret,
					applyOperationBody(testApplyOperationID, "pv-current"))
			}()
			select {
			case <-preflight:
			case w := <-done:
				t.Fatalf("apply did not reach preflight: %d %s", w.Code, w.Body.String())
			}
			c.invalidate(h, id)
			close(proceed)
			w := <-done
			if w.Code != c.wantStatus {
				t.Fatalf("status %d want %d: %s", w.Code, c.wantStatus, w.Body.String())
			}
			if got := written.Load(); got != c.wantWritten {
				t.Fatalf("written=%d want %d", got, c.wantWritten)
			}
			if c.wantWritten > 0 {
				return
			}
			if got := h.json(w)["write_state"]; got != "none" {
				t.Fatalf("write_state=%v want none", got)
			}
			var state, writeState string
			if err := h.db.SQL().QueryRow(`SELECT state, write_state FROM apply_operations WHERE operation_id=?`,
				testApplyOperationID).Scan(&state, &writeState); err != nil {
				t.Fatal(err)
			}
			if state != "failed" || writeState != "none" {
				t.Fatalf("durable operation state=%s write_state=%s", state, writeState)
			}
		})
	}
}

// A manual neighbour push reads every AP before it writes; a token revoked
// during the reads writes nothing.
func TestAPITokenNeighbourPushRecheckedBeforeWriting(t *testing.T) {
	h := newHarness(t)
	h.setup()
	id, secret := h.createToken(map[string]any{"name": "kv", "role": "admin"})
	reading, proceed := make(chan struct{}), make(chan struct{})
	var written atomic.Bool
	h.srv.Neighbours = func(ctx context.Context) (*NeighbourResult, error) {
		close(reading)
		<-proceed
		if err := CheckRouterWrite(ctx); err != nil {
			return nil, err
		}
		written.Store(true)
		return &NeighbourResult{}, nil
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.bearer(http.MethodPost, "/api/v1/roaming/neighbours", secret, nil) }()
	<-reading
	// In the store only, so the request's cancellation is not what stops it.
	if _, err := h.db.SQL().Exec(`DELETE FROM api_tokens WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	close(proceed)
	assertCodedError(t, <-done, http.StatusUnauthorized, "invalid_token")
	if written.Load() {
		t.Fatal("revoked token pushed neighbour lists")
	}
}
