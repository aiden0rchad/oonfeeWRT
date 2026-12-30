package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// The current map carries each WireGuard peer beside the tree: a link to the
// host the router's own neighbour table confirms at the peer's LAN endpoint, an unresolved leaf for
// the rest, and each router's WireGuard state. The tree, its gaps and the
// history are untouched: tunnels are not placement evidence.
func TestTopologyCurrentMapCarriesTunnelsBesideTheTree(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	h.srv.Now = func() time.Time { return now }
	gw := topologyDevice(t, h, "AA:BB:CC:00:00:01", "Gateway", now)
	ap := topologyDevice(t, h, "AA:BB:CC:00:00:02", "Hall AP", now)
	// The inventory still holds another client at the endpoint from an
	// earlier sighting: the router's own neighbour table decides.
	if err := h.db.UpsertClients(context.Background(), []store.SeenClient{{
		DeviceID: gw.ID, MAC: "aa:bb:cc:00:00:99", Name: "Old laptop", IPv4: "192.168.1.50", Scope: store.ScopeLocal,
	}}, now.Add(-5*time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	readAt := now.Add(-time.Minute).Unix()
	sameClock := int64(0)
	lan := topology.TunnelAddress{Interface: "lan", Device: "br-lan", Prefix: netip.MustParsePrefix("192.168.1.1/24")}
	nas := topology.TunnelClient{Node: "client:aa:bb:cc:00:00:44", Name: "NAS", Address: netip.MustParseAddr("192.168.1.50"),
		Device: "br-lan", Family: 4, State: "REACHABLE"}
	h.srv.WireGuardTunnels = func(context.Context) (*WireGuardTunnels, error) {
		return &WireGuardTunnels{
			Devices: []topology.TunnelDevice{
				{DeviceID: gw.ID, Node: topology.DeviceNodeFor(gw.MAC), Name: "Gateway", Read: true, ReadAt: readAt, ClockOffset: &sameClock,
					Interfaces: []string{"wg0"}, Addresses: []topology.TunnelAddress{lan}, Neighbors: []topology.TunnelClient{nas},
					Peers: []topology.TunnelPeer{
						{Interface: "wg0", PublicKey: "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA=",
							Endpoint: netip.MustParseAddrPort("192.168.1.50:51820"), LatestHandshake: readAt - 30},
						{Interface: "wg0", PublicKey: "XuwNxBmqgze/cl8Cb9qceMHLHGQu6v+dbhES83eD6UI="},
					}},
				{DeviceID: ap.ID, Node: topology.DeviceNodeFor(ap.MAC), Name: "Hall AP"},
			},
			States: []WireGuardTunnelState{
				{DeviceID: ap.ID, State: "unavailable", Reason: "The router has no /usr/bin/wg."},
				{DeviceID: gw.ID, State: "peers", ReadAt: &readAt},
			},
		}, nil
	}

	w := h.do(http.MethodGet, "/api/v1/topology", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	var got topologyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Edges) != 0 {
		t.Fatalf("tunnels leaked into the tree: %+v", got.Edges)
	}
	if len(got.Tunnels) != 2 {
		t.Fatalf("tunnels = %+v, want two", got.Tunnels)
	}
	for _, tunnel := range got.Tunnels {
		if tunnel.Medium != "tunnel" || tunnel.Confidence != "ambiguous" || tunnel.Resolved || tunnel.ParentPort != "wg0" || len(tunnel.Evidence) == 0 ||
			!strings.HasPrefix(tunnel.ChildID, topology.TunnelEndPrefix) || tunnel.Reason == "" {
			t.Errorf("tunnel = %+v, want an unresolved leaf with its reason", tunnel)
		}
	}
	// The LAN host at the endpoint comes from the router's own neighbour table, never the inventory, and is
	// evidence on the leaf, not its far end.
	if r := got.Tunnels[0].Reason + got.Tunnels[1].Reason; !strings.Contains(r, "held by NAS") || strings.Contains(r, "Old laptop") {
		t.Errorf("reasons = %q, want the NAS from the neighbour table", r)
	}
	if len(got.WireGuard) != 2 || got.WireGuard[0].DeviceID != gw.ID || got.WireGuard[1].State != "unavailable" {
		t.Errorf("wireguard states = %+v", got.WireGuard)
	}

	// A past instant shows what routers reported then, never today's tunnels.
	past := h.do(http.MethodGet, "/api/v1/topology?at="+strconv.FormatInt(now.Add(-time.Hour).UnixMilli(), 10), nil)
	if past.Code != http.StatusOK || strings.Contains(past.Body.String(), `"tunnels"`) || strings.Contains(past.Body.String(), `"wireguard"`) {
		t.Errorf("?at= = %d %s, want no tunnels", past.Code, past.Body.String())
	}
}
