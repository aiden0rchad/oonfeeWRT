package ubus

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Only a request the device may have served counts as a lost reply.
func TestReplyLostNeedsADeliveredRequest(t *testing.T) {
	served := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer served.Close()
	answered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer answered.Close()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	closed.Close()
	for _, tc := range []struct {
		name, host string
		want       bool
	}{
		{"connection dropped after the request", strings.TrimPrefix(served.URL, "http://"), true},
		{"answered with an HTTP status", strings.TrimPrefix(answered.URL, "http://"), false},
		{"connection refused", refused, false},
		{"no answer to the connection", "192.0.2.1:9", false}, // TEST-NET-1: a timeout or no route
	} {
		c := New(Options{Host: tc.host, Timeout: 300 * time.Millisecond})
		err := c.Call(context.Background(), "uci", "confirm", struct{}{}, nil)
		if err == nil || ReplyLost(err) != tc.want {
			t.Errorf("%s: ReplyLost(%v) = %v, want %v", tc.name, err, ReplyLost(err), tc.want)
		}
		c.Close()
	}
}
