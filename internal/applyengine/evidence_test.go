package applyengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func TestConfirmNeedsALostReplyThenNoData(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []string
		want    bool
	}{
		{"no data first", []string{`{"result":[5]}`}, false},
		{"lost then no data", []string{"lost", `{"result":[5]}`}, true},
		{"only lost replies", []string{"lost"}, false},
		{"status then no data", []string{`{"result":[7]}`, `{"result":[5]}`}, false},
		{"denied then no data", []string{`{"error":{"code":-32002}}`, `{"result":[5]}`}, false},
		{"protocol then no data", []string{`{"error":{"code":-32603}}`, `{"result":[5]}`}, false},
		{"bad JSON then no data", []string{`broken`, `{"result":[5]}`}, false},
		{"HTTP then no data", []string{"http", `{"result":[5]}`}, false},
		{"lost then refused", []string{"lost", `{"result":[6]}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := tc.replies[min(int(n.Add(1))-1, len(tc.replies)-1)]
				switch reply {
				case "lost":
					panic(http.ErrAbortHandler)
				case "http":
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					fmt.Fprint(w, reply)
				}
			}))
			defer srv.Close()
			c := ubus.New(ubus.Options{Host: strings.TrimPrefix(srv.URL, "http://")})
			defer c.Close()
			end := c.BeginConfirmWindow()
			defer end()
			now := time.Now()
			e := New()
			e.ConfirmInterval = time.Millisecond
			e.Now = func() time.Time { return now.Add(time.Duration(n.Load()) * time.Second) }
			got, err := e.confirmPoll(context.Background(), c, now.Add(3*time.Second))
			if err == nil || got != tc.want {
				t.Fatalf("evidence = %v, %v; want %v with an error", got, err, tc.want)
			}
		})
	}
}

// The endpoint models only login sharing and committed reads. A shared login
// deliberately exposes the applying session's overlay, as rpcd does.
func verificationClient(t *testing.T, shared bool, values map[string]any) *ubus.Client {
	t.Helper()
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Params) != 4 {
			t.Error("invalid test request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var method string
		_ = json.Unmarshal(req.Params[2], &method)
		var data any
		if method == "login" {
			login := logins.Add(1)
			token := "applying"
			if !shared && login > 1 {
				token = "verifying"
			}
			data = map[string]any{"ubus_rpc_session": token}
		} else {
			var args struct {
				Option string `json:"option"`
			}
			_ = json.Unmarshal(req.Params[3], &args)
			data = map[string]any{"value": values[args.Option]}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{0, data}})
	}))
	t.Cleanup(srv.Close)
	c := ubus.New(ubus.Options{Host: strings.TrimPrefix(srv.URL, "http://")})
	if err := c.Login(context.Background(), "root", "good"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestSettlementRequiresEveryProbeAndAnIndependentSession(t *testing.T) {
	p := Plan{Ops: []Op{{Kind: OpSet, Config: "wireless", Section: "probe", Values: map[string]string{
		"a": "after", "b": "after", "c": "after",
	}}}}
	before := preApply{}
	for at := range planned(p) {
		before[at] = strconv.Quote("before")
	}
	for _, tc := range []struct {
		name    string
		values  map[string]any
		shared  bool
		every   bool
		differs string
		outcome Outcome
	}{
		{"every", map[string]any{"a": "after", "b": "after", "c": "after"}, false, true, "", Applied},
		{"none", map[string]any{"a": "before", "b": "before", "c": "before"}, false, false, "", Reverted},
		{"mixed", map[string]any{"a": "after", "b": "before", "c": "before"}, false, false, "wireless.probe.b, wireless.probe.c", Unknown},
		// Nothing shows a revert when no option is back to what it was.
		{"neither", map[string]any{"a": "edited", "b": "edited", "c": "edited"}, false, false, "wireless.probe.a, wireless.probe.b, wireless.probe.c", Unknown},
		{"reverted, then edited", map[string]any{"a": "edited", "b": "before", "c": "before"}, false, false, "", Reverted},
		{"shared", map[string]any{"a": "after", "b": "after", "c": "after"}, true, true, "", Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := verificationClient(t, tc.shared, tc.values)
			for i := 0; i < 12; i++ {
				state, checked, err := planStillApplied(context.Background(), c, p, before)
				if err != nil || !checked || state.every != tc.every || (state.differs != "") != (tc.differs != "") ||
					!strings.HasSuffix(state.differs, tc.differs) || strings.Contains(state.differs, "edited") {
					t.Fatalf("state = %+v, %v, %v", state, checked, err)
				}
			}
			e := New()
			e.RevertGrace = 0
			checks := 0
			res := e.awaitRevert(context.Background(), c, p, time.Now().Add(-time.Second), 0, "confirm reply lost", before,
				func(*ubus.Client) error { checks++; return nil })
			if res.Outcome != tc.outcome || res.Stranded != (tc.outcome == Unknown) {
				t.Fatalf("settled = %+v", res)
			}
			if (checks > 0) != (tc.outcome == Applied) {
				t.Fatalf("health rechecks = %d", checks)
			}
		})
	}
}

// A change that stayed is permanent. The message keeps why it was not
// confirmed or not healthy, and says how to undo it.
func TestKeptChangeUsesPermanentGuidance(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reason  string
		recheck func(cancel func()) error
		want    string
	}{
		{"unhealthy", "confirm reply lost", func(func()) error { return errors.New("no DHCP offer on guest") }, "it is not healthy: no DHCP offer on guest"},
		{"context ended", "confirm reply lost", func(cancel func()) error { cancel(); return context.Canceled }, "could not be checked again in time"},
		{"initial health failed", "health check failed: no DHCP offer on guest", nil, "was not shown to be confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := verificationClient(t, false, map[string]any{"marker": "after"})
			p := Plan{Ops: []Op{{Kind: OpSet, Config: "wireless", Section: "probe", Values: map[string]string{"marker": "after"}}}}
			e := New()
			e.RevertGrace = 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var recheck func(*ubus.Client) error
			if tc.recheck != nil {
				recheck = func(*ubus.Client) error { return tc.recheck(cancel) }
			}
			res := e.awaitRevert(ctx, c, p, time.Now().Add(-time.Second), 0, tc.reason,
				preApply{probe{"wireless", "probe", "marker"}: strconv.Quote("before")}, recheck)
			if res.Outcome != Unknown || !res.Stranded {
				t.Fatalf("settled = %+v", res)
			}
			for _, want := range []string{tc.reason, "STILL PRESENT", "will not revert by itself", "applying the previous model", tc.want} {
				if !strings.Contains(res.Reason, want) {
					t.Errorf("reason %q does not say %q", res.Reason, want)
				}
			}
		})
	}
}

func TestPlannedProbesFollowSectionOperationOrder(t *testing.T) {
	at := probe{"wireless", "probe", "marker"}
	gone := probe{"wireless", "probe", ""}
	set := Op{Kind: OpSet, Config: at.config, Section: at.section, Values: map[string]string{at.option: "after"}}
	del := Op{Kind: OpDelete, Config: at.config, Section: at.section}
	add := Op{Kind: OpAdd, Config: at.config, Name: at.section, Type: "probe", Values: set.Values}
	for _, tc := range []struct {
		name string
		ops  []Op
		want map[probe]string
	}{
		{"delete add", []Op{del, add}, map[probe]string{at: strconv.Quote("after")}},
		{"delete set", []Op{del, set}, map[probe]string{at: strconv.Quote("after")}},
		{"set delete", []Op{set, del}, map[probe]string{gone: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := planned(Plan{Ops: tc.ops}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("probes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestListProbesKeepTheirUCIType(t *testing.T) {
	c := verificationClient(t, false, map[string]any{"scalar": "item", "list": []string{"item"}})
	scalar, err := look(context.Background(), c, probe{"wireless", "probe", "scalar"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := look(context.Background(), c, probe{"wireless", "probe", "list"})
	if err != nil {
		t.Fatal(err)
	}
	p := planned(Plan{Ops: []Op{{Kind: OpSet, Config: "wireless", Section: "probe", Lists: map[string][]string{"list": {"item"}, "empty": {}}}}})
	if scalar == list || p[probe{"wireless", "probe", "list"}] != list || p[probe{"wireless", "probe", "empty"}] != "" {
		t.Fatalf("list and scalar probes were conflated: %v", p)
	}
}

func TestAnOptionSetToNothingIsExpectedToBeGone(t *testing.T) {
	p := planned(Plan{Ops: []Op{{Kind: OpSet, Config: "wireless", Section: "probe", Values: map[string]string{"empty": ""}}}})
	if got := p[probe{"wireless", "probe", "empty"}]; got != "" {
		t.Fatalf("probe wants %q; uci removes an option set to nothing", got)
	}
}
