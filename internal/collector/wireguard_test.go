package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func setWireGuard(t *testing.T, args map[string]any) []string {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer admin.Close()
	var out struct {
		Calls []string `json:"calls"`
	}
	if err := admin.Call(ctx, "__test", "set_wireguard", args, &out); err != nil {
		t.Fatalf("set_wireguard %v: %v", args, err)
	}
	return out.Calls
}

// wireGuardPoller polls the mock with a clock the test moves.
func wireGuardPoller(t *testing.T) (*poller, *time.Time, func() Snapshot) {
	t.Helper()
	t.Cleanup(func() { setWireGuard(t, map[string]any{"defaults": true, "mode": "missing"}) })
	p, poll := cpuPoller(t)
	now := time.Now()
	p.c.opts.Now = func() time.Time { return now }
	p.c.pollers[1] = p
	return p, &now, poll
}

func execEnvelope(stdout, stderr string, code int) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"code": code, "stdout": stdout, "stderr": stderr})
	return raw
}

func wgFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/wireguard/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// decodeReads decodes the first three answers, with the interface list
// answered the same again last (no interface came or went).
func decodeReads(t *testing.T, outs [3]json.RawMessage) *WireGuardRead {
	t.Helper()
	return decodeAll(t, [wgReads]json.RawMessage{outs[0], outs[1], outs[2], outs[0]})
}

func decodeAll(t *testing.T, outs [wgReads]json.RawMessage) *WireGuardRead {
	t.Helper()
	var s Snapshot
	s.wireGuard.asked = true
	for read, raw := range outs {
		_ = decodeWireGuard(read)(raw, &s)
	}
	return parseWireGuardReads(1, &s.wireGuard)
}

// The fixtures (src_show.c's formats) decode into interfaces and peers:
// public keys, handshake times (0 = never) and byte counters only.
func TestWireGuardFixturesDecodeToPeersWithNeverKeptApart(t *testing.T) {
	r := decodeReads(t, [3]json.RawMessage{
		execEnvelope(wgFixture(t, "interfaces.txt"), "", 0),
		execEnvelope(wgFixture(t, "latest-handshakes.txt"), "", 0),
		execEnvelope(wgFixture(t, "transfer.txt"), "", 0),
	})
	if r.State != WireGuardPeers || len(r.Interfaces) != 2 || len(r.Interfaces[0].Peers) != 3 || len(r.Interfaces[1].Peers) != 1 {
		t.Fatalf("read = %+v", r)
	}
	never := 0
	for _, peer := range r.Interfaces[0].Peers {
		if peer.HandshakeState == "never" {
			never++
			if peer.LastHandshake != nil {
				t.Errorf("a never-handshaken peer has a time: %+v", peer)
			}
		}
		if peer.RXBytes == nil || peer.TXBytes == nil {
			t.Errorf("peer without counters: %+v", peer)
		}
	}
	if never != 1 {
		t.Errorf("never = %d, want 1", never)
	}
}

// No interface, an interface without a peer, and a read that failed are
// three different states; an empty stdout beside a stderr line (an
// interface wg skipped) or a non-zero exit is never "no peers".
func TestWireGuardAbsentNoPeersAndUnavailableAreDistinct(t *testing.T) {
	empty := execEnvelope("", "", 0)
	if r := decodeReads(t, [3]json.RawMessage{empty, empty, empty}); r.State != WireGuardAbsent {
		t.Errorf("no interface = %+v, want absent", r)
	}
	// rpcd leaves an empty stream out of the reply (SOURCES.md §1.6): the
	// real "no interface" answer has no stdout field at all.
	bare := json.RawMessage(`{"code":0}`)
	if r := decodeReads(t, [3]json.RawMessage{bare, bare, bare}); r.State != WireGuardAbsent {
		t.Errorf("rpcd's bare reply = %+v, want absent", r)
	}
	if r := decodeReads(t, [3]json.RawMessage{execEnvelope(wgFixture(t, "interfaces-nopeers.txt"), "", 0), empty, empty}); r.State != WireGuardNoPeers {
		t.Errorf("interface without peers = %+v, want no_peers", r)
	}
	// An interface removed while the reads ran: listed first, so its empty
	// handshake and transfer reads would look like "no peers", and gone from
	// the list read last. Unavailable, never no_peers.
	if r := decodeAll(t, [wgReads]json.RawMessage{execEnvelope("wg0\n", "", 0), empty, empty, empty}); r.State != WireGuardUnavailable || r.Reason != wireGuardChurnReason {
		t.Errorf("interface gone mid-read = %+v, want unavailable", r)
	}
	for name, outs := range map[string][3]json.RawMessage{
		"stderr":    {execEnvelope("wg0 wg1\n", "", 0), execEnvelope("", wgFixture(t, "stderr-unable.txt"), 0), empty},
		"exit":      {execEnvelope("", "Unable to list interfaces: Protocol not supported\n", 1), empty, empty},
		"garbage":   {execEnvelope("wg0\n", "", 0), execEnvelope("interface: wg0\n", "", 0), empty},
		"envelope":  {json.RawMessage(`{"stdout":"wg0\n"}`), empty, empty},
		"no answer": {execEnvelope("wg0\n", "", 0), empty, nil},
		// A peer added between the handshake and transfer reads: in one
		// list, not the other. Not evidence for any peer.
		"churn": {execEnvelope("wg0\n", "", 0), execEnvelope("wg0\tXMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA=\t0\n", "", 0), empty},
	} {
		if name == "no answer" {
			var s Snapshot
			s.wireGuard.asked = true
			_ = decodeWireGuard(wgInterfaces)(outs[0], &s)
			_ = decodeWireGuard(wgHandshakes)(outs[1], &s)
			if r := parseWireGuardReads(1, &s.wireGuard); r.State != WireGuardUnavailable || len(r.Interfaces) != 0 {
				t.Errorf("%s = %+v, want unavailable", name, r)
			}
			continue
		}
		if r := decodeReads(t, outs); r.State != WireGuardUnavailable || r.Reason == "" || len(r.Interfaces) != 0 {
			t.Errorf("%s = %+v, want unavailable with a reason and no peers", name, r)
		}
	}
}

// The poll sends exactly the three command lines the ACL grants, in its one
// batch, every WireGuardInterval and not on the polls between.
func TestWireGuardReadRidesTheBatchOnTheSlowInterval(t *testing.T) {
	setWireGuard(t, map[string]any{"defaults": true, "mode": "peers"})
	_, now, poll := wireGuardPoller(t)
	first := poll()
	if first.WireGuard == nil || first.WireGuard.State != WireGuardPeers || first.WireGuard.BootID == "" {
		t.Fatalf("first poll = %+v, want peers with the boot ID read around them", first.WireGuard)
	}
	for _, d := range first.Degraded {
		if d.Target == WireGuardCommand {
			t.Errorf("wg read degraded: %+v", d)
		}
	}
	calls := setWireGuard(t, map[string]any{})
	want := []string{
		"/usr/bin/wg show interfaces",
		"/usr/bin/wg show all latest-handshakes",
		"/usr/bin/wg show all transfer",
		"/usr/bin/wg show interfaces",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("command lines = %q, want exactly %q", calls, want)
	}
	*now = now.Add(WireGuardInterval - time.Second)
	if s := poll(); s.WireGuard != nil || s.wireGuard.asked {
		t.Fatalf("poll inside the interval asked WireGuard: %+v", s.WireGuard)
	}
	*now = now.Add(time.Second)
	if s := poll(); s.WireGuard == nil {
		t.Fatal("poll after the interval did not read WireGuard")
	}
}

// The reads never cost a second request: a batch already near the chunk
// limit leaves them out, and the read says so instead of looking absent.
func TestWireGuardReadsLeftOutOfANearlyFullBatch(t *testing.T) {
	p, now, _ := wireGuardPoller(t)
	client := ubus.New(ubus.Options{Host: mockAddr})
	defer client.Close()
	pad := func(n int) []call {
		return []call{{inv: ubus.Invocation{Object: "uci", Method: "get", Args: map[string]any{"__pad": strings.Repeat("x", n)}}}}
	}
	var snap Snapshot
	if got := p.takeWireGuard(client, &snap, pad(48<<10-200)); len(got) != 1 || !snap.wireGuard.asked {
		t.Fatalf("near-full batch: %d calls, asked=%v; want the reads left out but the attempt recorded", len(got), snap.wireGuard.asked)
	}
	p.settleWireGuard(&snap)
	if r := snap.WireGuard; r == nil || r.State != WireGuardUnavailable || r.Reason != wireGuardBatchFullReason {
		t.Fatalf("left-out read = %+v, want unavailable with its reason", r)
	}
	*now = now.Add(WireGuardInterval)
	snap = Snapshot{}
	if got := p.takeWireGuard(client, &snap, pad(1000)); len(got) != 1+wgReads+2 {
		t.Fatalf("roomy batch: %d calls, want the pad plus the four reads between two boot ID reads", len(got))
	}
}

// A router without wg answers NOT_FOUND before rpcd checks the ACL: that is
// unavailable (not "no WireGuard") and a finding, not a degradation. A
// refused read is unavailable with the refresh as its remedy and counts as a
// degradation; accepting the refresh reads again at once.
func TestWireGuardMissingOrDeniedIsUnavailableWithItsReason(t *testing.T) {
	for _, tc := range []struct {
		mode, reason string
		degraded     bool
	}{
		{"missing", "has no /usr/bin/wg", false},
		{"denied", "refreshing controller access", true},
		{"exit", "the wg command exited 1", false},
		{"stderr", "could not read, so the answer may be incomplete", false},
		{"garbage", "could not be read", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			// The router's stderr is never used: a key-shaped sentinel in it
			// must not reach the reason, a degradation or anything else.
			const sentinel = "PRIVATE+KEY+SENTINEL/aGVsbG8gd29ybGQgaGVsbG8gd29ybGQ="
			setWireGuard(t, map[string]any{"defaults": true, "mode": tc.mode, "stderr_text": sentinel})
			p, _, poll := wireGuardPoller(t)
			s := poll()
			if s.WireGuard == nil || s.WireGuard.State != WireGuardUnavailable || !strings.Contains(s.WireGuard.Reason, tc.reason) {
				t.Fatalf("read = %+v, want unavailable because %q", s.WireGuard, tc.reason)
			}
			if dump := fmt.Sprintf("%+v %+v %+v", s, *s.WireGuard, s.Degraded); strings.Contains(dump, "SENTINEL") || strings.Contains(dump, "Unable to") {
				t.Fatalf("router stderr reached the snapshot: %s", dump)
			}
			if s.wireGuard != (wireGuardPoll{}) {
				t.Fatalf("raw wg output kept in the emitted snapshot: %+v", s.wireGuard)
			}
			degraded := false
			for _, d := range s.Degraded {
				degraded = degraded || d.Object == "file" && d.Method == "exec" && strings.Contains(d.Target, "wg")
			}
			if degraded != tc.degraded {
				t.Errorf("degraded = %v (%+v), want %v", degraded, s.Degraded, tc.degraded)
			}
			if tc.mode == "denied" {
				setWireGuard(t, map[string]any{"mode": "peers"})
				p.c.RefreshAccess(1)
				if s := poll(); s.WireGuard == nil || s.WireGuard.State != WireGuardPeers {
					t.Fatalf("after an access refresh = %+v, want the peers read at once", s.WireGuard)
				}
			}
		})
	}
}
