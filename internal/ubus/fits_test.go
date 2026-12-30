package ubus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// FitsOneRequest is what keeps an optional read (the WireGuard reads) from
// adding a request to a poll: whenever it says yes, Batch must send exactly
// one request, and it must not say no far below the real chunk limit.
func TestFitsOneRequestAgreesWithBatchAtTheChunkBoundary(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var batch []struct {
			ID int `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":[0,{"ubus_rpc_session":"0123456789abcdef0123456789abcdef","timeout":300}]}`)
			return
		}
		posts.Add(1)
		out := make([]string, len(batch))
		for i, req := range batch {
			out[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":[0,{}]}`, req.ID)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(out, ",")+"]")
	}))
	defer server.Close()
	client := clientForServer(t, server)
	if err := client.Login(context.Background(), "root", "password"); err != nil {
		t.Fatal(err)
	}
	// Push the request IDs past the short ones so the real send is wide too.
	client.mu.Lock()
	client.nextID = 1 << 40
	client.mu.Unlock()

	small := Invocation{Object: "file", Method: "exec", Args: map[string]any{"command": "/usr/bin/wg", "params": []string{"show", "interfaces"}}}
	sawFit, sawSplit, slack := false, false, 0
	for pad := maxBatchBytes - 1200; pad < maxBatchBytes; pad += 7 {
		calls := []Invocation{{Object: "uci", Method: "get", Args: map[string]any{"__pad": strings.Repeat("x", pad)}}, small, small, small}
		fits := client.FitsOneRequest(calls)
		posts.Store(0)
		if _, err := client.Batch(context.Background(), calls); err != nil {
			t.Fatal(err)
		}
		switch n := posts.Load(); {
		case fits && n != 1:
			t.Fatalf("pad %d: FitsOneRequest said one request, Batch sent %d", pad, n)
		case fits:
			sawFit = true
		case n > 1:
			sawSplit = true
		default:
			slack++ // one request, but FitsOneRequest said no: its worst-case margin
		}
	}
	if !sawFit || !sawSplit {
		t.Fatalf("boundary not crossed: fit=%v split=%v", sawFit, sawSplit)
	}
	// The margin is the ID width (19 digits against these 13) on four calls,
	// 24 bytes, so at most four 7-byte steps may land in it.
	if slack > 4 {
		t.Fatalf("FitsOneRequest refused %d sizes Batch sent as one request", slack)
	}
}
