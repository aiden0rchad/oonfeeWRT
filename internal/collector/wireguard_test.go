package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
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

// decodeReads decodes the first three answers, with empty endpoints,
// allowed-ips and public-key answers and the interface list answered the
// same again last (no interface came or went).
func decodeReads(t *testing.T, outs [3]json.RawMessage) *WireGuardRead {
	t.Helper()
	empty := execEnvelope("", "", 0)
	return decodeAll(t, [wgReads]json.RawMessage{outs[0], outs[1], outs[2], empty, empty, empty, outs[0]})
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

// The endpoints and allowed-ips fixtures give each peer its route, in both
// releases' formats; a failed or inconsistent route read leaves the peers
// read standing and says why the routes are missing.
func TestWireGuardRoutesFromBothReleasesAndTheirFailures(t *testing.T) {
	ifaces := execEnvelope(wgFixture(t, "interfaces.txt"), "", 0)
	handshakes := execEnvelope(wgFixture(t, "latest-handshakes.txt"), "", 0)
	transfer := execEnvelope(wgFixture(t, "transfer.txt"), "", 0)
	allowed := execEnvelope(wgFixture(t, "allowed-ips.txt"), "", 0)
	empty := execEnvelope("", "", 0)
	read := func(endpoints, allowed json.RawMessage) *WireGuardRead {
		return decodeAll(t, [wgReads]json.RawMessage{ifaces, handshakes, transfer, endpoints, allowed, empty, ifaces})
	}
	peer := func(iface, key string) WireGuardPeerID { return WireGuardPeerID{Interface: iface, PublicKey: key} }
	for _, name := range []string{"endpoints.txt", "endpoints-v1.0.20210914.txt"} {
		r := read(execEnvelope(wgFixture(t, name), "", 0), allowed)
		if r.State != WireGuardPeers || r.Routes.Reason != "" || len(r.Routes.Peers) != 4 {
			t.Fatalf("%s: read = %+v", name, r)
		}
		first := r.Routes.Peers[peer("wg0", "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA=")]
		if first.Endpoint != netip.MustParseAddrPort("198.51.100.23:51820") ||
			!slices.Equal(first.AllowedIPs, []netip.Prefix{netip.MustParsePrefix("10.66.0.2/32"), netip.MustParsePrefix("192.168.20.0/24")}) {
			t.Errorf("%s: first peer = %+v", name, first)
		}
		if v6 := r.Routes.Peers[peer("wg0", "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc=")]; v6.Endpoint != netip.MustParseAddrPort("[2001:db8::17]:43122") {
			t.Errorf("%s: IPv6 endpoint = %+v", name, v6)
		}
		if none := r.Routes.Peers[peer("wg0", "XuwNxBmqgze/cl8Cb9qceMHLHGQu6v+dbhES83eD6UI=")]; none.Endpoint.IsValid() || none.EndpointUnreadable || len(none.AllowedIPs) != 0 {
			t.Errorf("%s: (none) peer = %+v", name, none)
		}
	}
	endpoints := execEnvelope(wgFixture(t, "endpoints.txt"), "", 0)
	oneLess := execEnvelope(strings.Join(strings.SplitAfter(wgFixture(t, "endpoints.txt"), "\n")[1:], ""), "", 0)
	for name, tc := range map[string]struct {
		endpoints, allowed json.RawMessage
		reason             string
	}{
		"refused":    {json.RawMessage(`null`), allowed, ""},
		"peer gone":  {oneLess, allowed, wireGuardRoutesChurnReason},
		"not wg":     {execEnvelope("wg0\tnot-a-key\t1.2.3.4:5\n", "", 0), allowed, wireGuardRoutesParseReason},
		"bad prefix": {endpoints, execEnvelope(strings.Replace(wgFixture(t, "allowed-ips.txt"), "10.66.0.2/32", "10.66.0.2/33", 1), "", 0), wireGuardRoutesParseReason},
		"stderr":     {endpoints, execEnvelope("", wgFixture(t, "stderr-unable.txt"), 0), "could not read"},
		"exit":       {execEnvelope("", "", 1), allowed, "exited 1"},
	} {
		var r *WireGuardRead
		if name == "refused" {
			var s Snapshot
			s.wireGuard.asked = true
			for i, raw := range []json.RawMessage{ifaces, handshakes, transfer, nil, allowed, empty, ifaces} {
				if raw != nil {
					_ = decodeWireGuard(i)(raw, &s)
				}
			}
			s.wireGuardFailed(wireGuardCall(wgEndpoints), ubus.StatusPermissionDenied, CausePermission)
			r = parseWireGuardReads(1, &s.wireGuard)
			tc.reason = WireGuardRoutesAccessReason
		} else {
			r = read(tc.endpoints, tc.allowed)
		}
		if r.State != WireGuardPeers || len(r.Routes.Peers) != 0 || !strings.Contains(r.Routes.Reason, tc.reason) {
			t.Errorf("%s: read = %+v, want the peers with no routes because %q", name, r, tc.reason)
		}
	}
}

// Line boundaries hold: v1.0.20210914's endpoints with interfaces that
// have no peer (a bare `iface\t` running into the next line, or ending the
// answer), the same key on two interfaces, and a missing value, which
// must never take the next line's interface name as its value.
func TestWireGuardPerPeerKeepsLines(t *testing.T) {
	const k1, k2 = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA=", "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="
	names := map[string]bool{"wg0": true, "wg1": true, "wg2": true, "wg3": true}
	got, err := wireGuardPerPeer("wg0\twg1\t"+k1+"\t198.51.100.23:51820\n"+k2+"\t(none)\nwg2\t"+k1+"\t192.0.2.1:1\nwg3\t", names, true)
	want := map[WireGuardPeerID]string{
		{"wg1", k1}: "198.51.100.23:51820", {"wg1", k2}: "(none)", {"wg2", k1}: "192.0.2.1:1",
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("legacy endpoints = %v, %v; want %v", got, err, want)
	}
	for name, tc := range map[string]struct {
		out    string
		legacy bool
	}{
		"missing value":           {"wg0\t" + k1 + "\t\nwg1\t" + k2 + "\t10.0.0.1/32\n", false},
		"value on the next line":  {"wg0\t" + k1 + "\nwg1\t" + k2 + "\t10.0.0.1/32\n", true},
		"no interface (strict)":   {k1 + "\t10.0.0.1/32\n", false},
		"two names (strict)":      {"wg0\twg1\t" + k1 + "\t10.0.0.1/32\n", false},
		"bare interface (strict)": {"wg0\t", false},
		"bare interface mid-way":  {"wg0\t\nwg1\t" + k2 + "\t192.0.2.1:1\n", true},
		"listed twice":            {"wg0\t" + k1 + "\t10.0.0.1/32\nwg0\t" + k1 + "\t10.0.0.2/32\n", false},
	} {
		if got, err := wireGuardPerPeer(tc.out, names, tc.legacy); err == nil {
			t.Errorf("%s: %v, want an error", name, got)
		}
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
	if r := decodeAll(t, [wgReads]json.RawMessage{execEnvelope("wg0\n", "", 0), empty, empty, empty, empty, empty, empty}); r.State != WireGuardUnavailable || r.Reason != wireGuardChurnReason {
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

// The poll sends exactly the command lines the ACL grants, in its one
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
		"/usr/bin/wg show all endpoints",
		"/usr/bin/wg show all allowed-ips",
		"/usr/bin/wg show all public-key",
		"/usr/bin/wg show interfaces",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("command lines = %q, want exactly %q", calls, want)
	}
	if len(first.WireGuard.Routes.Peers) != 4 || first.WireGuard.Routes.Reason != "" {
		t.Fatalf("routes = %+v, want the four peers' endpoints and allowed IPs", first.WireGuard.Routes)
	}
	if first.WireGuard.Keys.Reason != "" || !maps.Equal(first.WireGuard.Keys.ByInterface, map[string]string{
		"wg0": "HQownKeyWg0AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "wg1": "HQownKeyWg1AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}) {
		t.Fatalf("keys = %+v, want each interface's own public key", first.WireGuard.Keys)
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
		t.Fatalf("roomy batch: %d calls, want the pad plus the seven reads between two boot ID reads", len(got))
	}

	// The boundaries: a batch where the Phase 33 and route reads fit and
	// the key read would not (only the keys are left out), and one where
	// only the Phase 33 reads fit (routes and keys are left out).
	foundKeys, foundRoutes := false, false
	for n := 48<<10 - 2000; n < 48<<10 && !(foundKeys && foundRoutes); n += 4 {
		*now = now.Add(WireGuardInterval)
		snap = Snapshot{}
		got := p.takeWireGuard(client, &snap, pad(n))
		sent := map[int]bool{}
		for _, spec := range got {
			if spec.wireGuard != 0 {
				sent[spec.wireGuard-1] = true
			}
		}
		switch {
		case len(got) == 1+wgReads+1 && !sent[wgPublicKeys]:
			foundKeys = true
			if snap.wireGuard.reason != "" || snap.wireGuard.routeReason != "" || snap.wireGuard.keyReason != wireGuardKeysBatchFullReason {
				t.Errorf("key boundary = %+v, want the peers and routes read and only the keys left out", snap.wireGuard)
			}
		case len(got) == 1+wgReads-1:
			foundRoutes = true
			if sent[wgEndpoints] || sent[wgAllowedIPs] || sent[wgPublicKeys] {
				t.Errorf("route or key read sent in a batch it does not fit: %v", sent)
			}
			if snap.wireGuard.reason != "" || snap.wireGuard.routeReason != wireGuardRoutesBatchFullReason ||
				snap.wireGuard.keyReason != wireGuardKeysBatchFullReason {
				t.Errorf("route boundary = %+v, want the peers read and the routes and keys left out", snap.wireGuard)
			}
		}
	}
	if !foundKeys || !foundRoutes {
		t.Fatalf("boundaries found: keys %v, routes %v", foundKeys, foundRoutes)
	}
}

// The public-key read (src_show.c:295-298, the same at both pinned tags):
// one `iface\tkey` line per listed interface, "(none)" for one without a
// private key. Anything that does not name exactly the listed interfaces,
// a refusal, a failure or stderr leaves the peers and routes standing and
// no key used.
func TestWireGuardOwnKeysReadApartFromThePeers(t *testing.T) {
	const k0, k1 = "HQownKeyWg0AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "HQownKeyWg1AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	ifaces := execEnvelope("wg0 wg1\n", "", 0)
	empty := execEnvelope("", "", 0)
	read := func(keys json.RawMessage) *WireGuardRead {
		return decodeAll(t, [wgReads]json.RawMessage{ifaces, empty, empty, empty, empty, keys, ifaces})
	}
	if r := read(execEnvelope("wg0\t"+k0+"\nwg1\t(none)\n", "", 0)); r.State != WireGuardNoPeers || r.Keys.Reason != "" ||
		!maps.Equal(r.Keys.ByInterface, map[string]string{"wg0": k0}) {
		t.Fatalf("keys = %+v, want wg0's key and none for wg1", r.Keys)
	}
	for name, tc := range map[string]struct {
		out    json.RawMessage
		reason string
	}{
		"interface missing":  {execEnvelope("wg0\t"+k0+"\n", "", 0), wireGuardKeysChurnReason},
		"unlisted interface": {execEnvelope("wg0\t"+k0+"\nwg1\t"+k1+"\nwg2\t"+k1+"\n", "", 0), wireGuardKeysChurnReason},
		"listed twice":       {execEnvelope("wg0\t"+k0+"\nwg0\t"+k0+"\nwg1\t"+k1+"\n", "", 0), wireGuardKeysChurnReason},
		"not a key":          {execEnvelope("wg0\t(hidden)\nwg1\t"+k1+"\n", "", 0), wireGuardKeysParseReason},
		"no interface name":  {execEnvelope(k0+"\n"+k1+"\n", "", 0), wireGuardKeysParseReason},
		"unterminated":       {execEnvelope("wg0\t"+k0+"\nwg1\t"+k1, "", 0), wireGuardKeysParseReason},
		"stderr":             {execEnvelope("wg0\t"+k0+"\n", "Unable to access interface wg1: x\n", 0), "may be incomplete"},
		"exit":               {execEnvelope("", "", 1), "exited 1"},
	} {
		if r := read(tc.out); r.State != WireGuardNoPeers || len(r.Keys.ByInterface) != 0 || !strings.Contains(r.Keys.Reason, tc.reason) {
			t.Errorf("%s: read = %+v, want no_peers with no key because %q", name, r, tc.reason)
		}
	}
	var s Snapshot
	s.wireGuard.asked = true
	for i, raw := range []json.RawMessage{ifaces, empty, empty, empty, empty, nil, ifaces} {
		if raw != nil {
			_ = decodeWireGuard(i)(raw, &s)
		}
	}
	s.wireGuardFailed(wireGuardCall(wgPublicKeys), ubus.StatusPermissionDenied, CausePermission)
	if r := parseWireGuardReads(1, &s.wireGuard); r.State != WireGuardNoPeers || r.Routes.Reason != "" ||
		r.Keys.Reason != WireGuardKeysAccessReason || r.Keys.Cause != CausePermission {
		t.Errorf("refused key read = %+v, want the routes standing and the keys' access reason", r)
	}
	// A peer added between the handshake and transfer reads: no peer is used, but the own keys, checked against the
	// interface lists that agree, still stand to veto a match by the same key.
	churn := decodeAll(t, [wgReads]json.RawMessage{ifaces, execEnvelope("wg0\tXMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA=\t0\n", "", 0),
		empty, empty, empty, execEnvelope("wg0\t"+k0+"\nwg1\t"+k1+"\n", "", 0), ifaces})
	if churn.State != WireGuardUnavailable || churn.Reason != wireGuardChurnReason || len(churn.Interfaces) != 0 ||
		!maps.Equal(churn.Keys.ByInterface, map[string]string{"wg0": k0, "wg1": k1}) {
		t.Errorf("peer churn = %+v, want unavailable with both own keys kept", churn)
	}
	// A failed transfer read leaves the peers unavailable, but the own keys, checked against both interface lists,
	// still stand as a veto; interface lists that name an interface twice or a name no kernel gives keep none.
	var failed Snapshot
	failed.wireGuard.asked = true
	for i, raw := range []json.RawMessage{ifaces, empty, nil, empty, empty, execEnvelope("wg0\t"+k0+"\nwg1\t"+k1+"\n", "", 0), ifaces} {
		if raw != nil {
			_ = decodeWireGuard(i)(raw, &failed)
		}
	}
	failed.wireGuardFailed(wireGuardCall(wgTransfer), ubus.StatusUnknownError, CauseDevice)
	if r := parseWireGuardReads(1, &failed.wireGuard); r.State != WireGuardUnavailable ||
		!maps.Equal(r.Keys.ByInterface, map[string]string{"wg0": k0, "wg1": k1}) {
		t.Errorf("failed transfer = %+v, want unavailable with both own keys kept", r)
	}
	for name, list := range map[string]string{"listed twice": "wg0 wg0 wg1\n", "slash": "wg0 w/g1\n", "too long": "wg0 wireguard-interface\n"} {
		r := decodeAll(t, [wgReads]json.RawMessage{execEnvelope(list, "", 0), empty, empty, empty, empty,
			execEnvelope("wg0\t"+k0+"\nwg1\t"+k1+"\n", "", 0), execEnvelope(list, "", 0)})
		if len(r.Keys.ByInterface) != 0 || r.Keys.Reason != wireGuardKeysParseReason {
			t.Errorf("%s: keys = %+v, want none because the list is malformed", name, r.Keys)
		}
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

// A router still on the Phase 33 ACL: the peers read stands, the two tunnel
// reads are refused, the routes say a refresh adds them, and the refusal is
// a degradation the refresh notice already covers.
func TestWireGuardPhase33ACLKeepsPeersAndExplainsRoutes(t *testing.T) {
	setWireGuard(t, map[string]any{"defaults": true, "mode": "phase33"})
	_, _, poll := wireGuardPoller(t)
	s := poll()
	if s.WireGuard == nil || s.WireGuard.State != WireGuardPeers || len(s.WireGuard.Interfaces) != 2 {
		t.Fatalf("read = %+v, want the peers", s.WireGuard)
	}
	if s.WireGuard.Routes.Reason != WireGuardRoutesAccessReason || s.WireGuard.Routes.Cause != CausePermission || len(s.WireGuard.Routes.Peers) != 0 {
		t.Fatalf("routes = %+v, want the access reason", s.WireGuard.Routes)
	}
	degraded := false
	for _, d := range s.Degraded {
		degraded = degraded || d.Object == "file" && d.Method == "exec" && strings.Contains(d.Target, "wg")
	}
	if !degraded {
		t.Errorf("degraded = %+v, want the refused reads counted", s.Degraded)
	}
}

// A router still on the Phase 34 ACL: the peers and routes stand, the key
// read is refused and says a refresh adds it.
func TestWireGuardPhase34ACLKeepsRoutesAndExplainsKeys(t *testing.T) {
	setWireGuard(t, map[string]any{"defaults": true, "mode": "phase34"})
	_, _, poll := wireGuardPoller(t)
	s := poll()
	if s.WireGuard == nil || s.WireGuard.State != WireGuardPeers || len(s.WireGuard.Routes.Peers) != 4 {
		t.Fatalf("read = %+v, want the peers and their routes", s.WireGuard)
	}
	if k := s.WireGuard.Keys; k.Reason != WireGuardKeysAccessReason || k.Cause != CausePermission || len(k.ByInterface) != 0 {
		t.Fatalf("keys = %+v, want the access reason", k)
	}
}
