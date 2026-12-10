package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The real collector, the real ubus client and the real store, against a
// local stand-in for a router's /ubus endpoint (httptest, loopback only): how
// each way a poll can end is recorded. No router is contacted.

// fakeRouter answers logins and hands every batch to batch, which writes the
// whole response itself.
func fakeRouter(t *testing.T, batch func(w http.ResponseWriter, r *http.Request, ids []int)) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(strings.TrimSpace(string(body)), "[") {
			var login struct {
				ID int `json:"id"`
			}
			_ = json.Unmarshal(body, &login)
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": login.ID,
				"result": []any{0, map[string]any{"ubus_rpc_session": "fake-token", "timeout": 300}}})
			return
		}
		var reqs []struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal(body, &reqs); err != nil {
			t.Errorf("decode batch: %v", err)
			return
		}
		ids := make([]int, len(reqs))
		for i, req := range reqs {
			ids[i] = req.ID
		}
		batch(w, r, ids)
	}))
	t.Cleanup(s.Close)
	return strings.TrimPrefix(s.URL, "http://")
}

// replyEach answers every call in the batch with result.
func replyEach(w http.ResponseWriter, ids []int, result any) {
	out := make([]map[string]any, len(ids))
	for i, id := range ids {
		out[i] = map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func routerTarget(host string) collector.Target {
	return collector.Target{DeviceID: 1, MAC: "02:00:5e:00:00:01", Name: "fake", ConnectionKey: host,
		Connect: func(ctx context.Context) (*ubus.Client, error) {
			c := ubus.New(ubus.Options{Host: host})
			if err := c.Login(ctx, "controller", "secret"); err != nil {
				return nil, err
			}
			return c, nil
		}}
}

// runUntil polls the router until done reports true or within passes, then
// stops the controller and returns the outcomes it recorded.
func runUntil(t *testing.T, target collector.Target, within time.Duration, done <-chan struct{}) (polls, answered int) {
	t.Helper()
	s := testStore()
	c := harnessCollector(s)
	c.Add(target)
	c.Start(context.Background())
	select {
	case <-done:
	case <-time.After(within):
	}
	c.Stop()
	return pollOutcomes(s)
}

// A batch the router returned is an answer even when it refused or garbled
// every call inside it: the router is up, whatever it let the controller read.
func TestARouterThatReturnsTheBatchAnswersEvenWhenEveryCallFails(t *testing.T) {
	t.Parallel()
	for name, result := range map[string]any{
		"every call denied":    []any{6},
		"every call malformed": "not a ubus frame",
	} {
		t.Run(name, func(t *testing.T) {
			host := fakeRouter(t, func(w http.ResponseWriter, _ *http.Request, ids []int) { replyEach(w, ids, result) })
			polls, answered := runUntil(t, routerTarget(host), 300*time.Millisecond, nil)
			if polls == 0 || answered != polls {
				t.Fatalf("%d polls, %d answered; want every poll answered", polls, answered)
			}
		})
	}
}

// A connection the router resets mid-batch, and a router that holds the batch
// past the poll's own deadline, are polls it did not answer.
func TestAResetOrAPollPastItsDeadlineIsUnanswered(t *testing.T) {
	t.Parallel()
	t.Run("reset mid-batch", func(t *testing.T) {
		t.Parallel()
		host := fakeRouter(t, func(w http.ResponseWriter, _ *http.Request, _ []int) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 4096\r\n\r\n[{\"jsonrpc\""))
				conn.Close()
			}
		})
		polls, answered := runUntil(t, routerTarget(host), 300*time.Millisecond, nil)
		if polls == 0 || answered != 0 {
			t.Fatalf("%d polls, %d answered; want unanswered polls", polls, answered)
		}
	})
	t.Run("past the poll deadline", func(t *testing.T) {
		t.Parallel()
		expired := make(chan struct{}, 1)
		host := fakeRouter(t, func(_ http.ResponseWriter, r *http.Request, _ []int) {
			<-r.Context().Done()
			select {
			case expired <- struct{}{}:
			default:
			}
		})
		// The poll deadline is at least five seconds; the controller then
		// stops while the next poll hangs, which records nothing more.
		polls, answered := runUntil(t, routerTarget(host), 10*time.Second, expired)
		if polls != 1 || answered != 0 {
			t.Fatalf("%d polls, %d answered; want the one expired poll, unanswered", polls, answered)
		}
	})
}

// The controller stopping while the router is still sending (before the
// response headers, or halfway through the body) records no poll.
func TestStoppingTheControllerMidResponseRecordsNoOutage(t *testing.T) {
	t.Parallel()
	for name, partial := range map[string]bool{"before the headers": false, "mid-body": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entered := make(chan struct{}, 1)
			host := fakeRouter(t, func(w http.ResponseWriter, r *http.Request, _ []int) {
				if partial {
					w.Header().Set("Content-Length", "4096")
					_, _ = w.Write([]byte(`[{"jsonrpc":`))
					w.(http.Flusher).Flush()
				}
				select {
				case entered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			})
			if polls, _ := runUntil(t, routerTarget(host), 5*time.Second, entered); polls != 0 {
				t.Fatalf("a poll cut short by shutdown was recorded (%d polls)", polls)
			}
		})
	}
}

// A refusal that completed just before the controller began shutting down
// (here, while the login failure was still being explained) is a poll the
// router did not answer: the shutdown came after it and does not erase it.
func TestARefusalCompletedBeforeShutdownIsStillUnanswered(t *testing.T) {
	t.Parallel()
	refused := make(chan struct{}, 1)
	target := collector.Target{DeviceID: 1, MAC: "02:00:5e:00:00:01", Name: "refusing",
		Connect: func(ctx context.Context) (*ubus.Client, error) {
			err := errors.New("ubus: login: access denied")
			select {
			case refused <- struct{}{}:
			default:
			}
			<-ctx.Done() // still diagnosing when the shutdown arrives
			return nil, err
		}}
	polls, answered := runUntil(t, target, 5*time.Second, refused)
	if polls != 1 || answered != 0 {
		t.Fatalf("%d polls, %d answered; want the refusal, unanswered", polls, answered)
	}
}
