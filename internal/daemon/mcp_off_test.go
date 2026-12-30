package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// While assistant access is off, /mcp answers exactly as an address the
// controller does not serve: same status, headers and body, credential or
// not, and without the API's instance header.
func TestMCPOffLooksLikeAnUnservedAddress(t *testing.T) {
	d, err := Open(context.Background(), testConfig(t, "pass"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	handler := d.http.Handler

	serve := func(method, path string, bearer bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		if bearer {
			req.Header.Set("Authorization", "Bearer oonfee_at_not-a-real-token")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		want := serve(method, "/not-served-here", false)
		for _, bearer := range []bool{false, true} {
			got := serve(method, "/mcp", bearer)
			if got.Code != want.Code || got.Body.String() != want.Body.String() {
				t.Fatalf("%s /mcp (bearer %v) = %d %q, unserved address = %d %q",
					method, bearer, got.Code, got.Body.String(), want.Code, want.Body.String())
			}
			if got.Header().Get("X-OonfeeWRT-Instance") != "" {
				t.Fatalf("%s /mcp carries the API instance header while off", method)
			}
			for name := range want.Header() {
				if got.Header().Get(name) != want.Header().Get(name) {
					t.Fatalf("%s /mcp header %s = %q, unserved address %q",
						method, name, got.Header().Get(name), want.Header().Get(name))
				}
			}
			for name := range got.Header() {
				if want.Header().Get(name) == "" {
					t.Fatalf("%s /mcp sends header %s that an unserved address does not", method, name)
				}
			}
		}
	}
}
