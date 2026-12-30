package api

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForeignBearerKeepsSessionAndCSRF(t *testing.T) {
	h := newHarness(t)
	h.setup()
	request := func(method, path, csrf string, cookie, secure bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(`{"name":"Proxy lab"}`))
		r.Host = testSetupHost
		r.RemoteAddr = "192.0.2.10:1234"
		if secure {
			r.TLS = &tls.ConnectionState{}
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer eyJ.foreign.jwt")
		r.Header.Set(csrfHeader, csrf)
		if cookie {
			for _, c := range h.cookies {
				r.AddCookie(c)
			}
		}
		w := httptest.NewRecorder()
		h.mux.ServeHTTP(w, r)
		return w
	}
	// More than the invalid-token limit: proxy headers must not feed it.
	for range 12 {
		for _, secure := range []bool{false, true} {
			if w := request(http.MethodGet, "/api/v1/devices", "", true, secure); w.Code != http.StatusOK {
				t.Fatalf("session read (TLS %v): %d %s", secure, w.Code, w.Body.String())
			}
		}
	}
	if w := request(http.MethodPost, "/api/v1/site/name", "", true, false); w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: %d %s", w.Code, w.Body.String())
	}
	if w := request(http.MethodPost, "/api/v1/site/name", h.csrf, true, false); w.Code != http.StatusOK {
		t.Fatalf("session write: %d %s", w.Code, w.Body.String())
	}
	assertCodedError(t, request(http.MethodGet, "/api/v1/devices", "", false, true), http.StatusUnauthorized, "invalid_token")
	h.setMCPAccess(true)
	// /mcp answers a refused token as JSON-RPC; the REST API keeps its coded body.
	assertMCPTokenError(t, request(http.MethodPost, "/mcp", h.csrf, true, true), http.StatusUnauthorized, mcpErrForbidden)
}
