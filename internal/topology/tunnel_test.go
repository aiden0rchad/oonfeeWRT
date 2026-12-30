package topology

import (
	"net/netip"
	"strings"
	"testing"
)

const (
	keyA = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="
	keyB = "RVadpX9Le/Ry16hk70eBRRyuY4P+6fsK5AxZqhzkdbc="
	keyC = "XuwNxBmqgze/cl8Cb9qceMHLHGQu6v+dbhES83eD6UI="
	keyD = "kL0C3pPx3VYHOT+GWsw5dGMcGJgjSVCmR2YZaCMs8Hg="

	readAt = 1_764_200_000
)

func tunnelRouter(id int64, mac, name, wan, wg string, peers ...TunnelPeer) TunnelDevice {
	zero := int64(0)
	d := TunnelDevice{DeviceID: id, Node: DeviceNodeFor(mac), Name: name, Read: true, ReadAt: readAt, ClockOffset: &zero,
		Interfaces: []string{"wg0"}, Peers: peers,
		Addresses: []TunnelAddress{
			{Interface: "wan", Device: "eth1", Prefix: netip.MustParsePrefix(wan), Upstream: true},
			{Interface: "lan", Device: "br-lan", Prefix: netip.MustParsePrefix("192.168.1.1/24")},
		}}
	if wg != "" {
		d.Addresses = append(d.Addresses, TunnelAddress{Interface: "wg0", Device: "wg0", Prefix: netip.MustParsePrefix(wg)})
	}
	return d
}

func tunnelPeer(key, endpoint string, allowed ...string) TunnelPeer {
	p := TunnelPeer{Interface: "wg0", PublicKey: key, LatestHandshake: readAt - 100}
	if endpoint != "" {
		p.Endpoint = netip.MustParseAddrPort(endpoint)
	}
	for _, a := range allowed {
		p.AllowedIPs = append(p.AllowedIPs, netip.MustParsePrefix(a))
	}
	return p
}

// sitePair is Office and Branch with a working site-to-site tunnel: both
// own keys read and every clue present, so Office's peer resolves to Branch.
func sitePair() (TunnelDevice, TunnelDevice) {
	a := tunnelRouter(1, "00:11:22:00:00:01", "Office", "198.51.100.10/24", "10.66.0.1/24",
		tunnelPeer(keyB, "198.51.100.20:51820", "10.66.0.2/32", "192.168.2.0/24"))
	b := tunnelRouter(2, "00:11:22:00:00:02", "Branch", "198.51.100.20/24", "10.66.0.2/24",
		tunnelPeer(keyA, "198.51.100.10:51820", "10.66.0.1/32", "192.168.1.0/24"))
	b.Addresses[1].Prefix = netip.MustParsePrefix("192.168.2.1/24")
	a.KeysRead, a.OwnKeys = true, map[string]string{"wg0": keyA}
	b.KeysRead, b.OwnKeys = true, map[string]string{"wg0": keyB}
	return a, b
}

func onlyTunnel(t *testing.T, input TunnelInput, deviceID int64) TunnelLink {
	t.Helper()
	var found []TunnelLink
	for _, link := range InferTunnels(input) {
		if *link.Edge.ParentDeviceID == deviceID {
			found = append(found, link)
		}
	}
	if len(found) != 1 {
		t.Fatalf("device %d: %d tunnels, want 1: %+v", deviceID, len(found), found)
	}
	return found[0]
}

func peerTunnel(t *testing.T, input TunnelInput, deviceID int64, key string) TunnelLink {
	t.Helper()
	for _, link := range InferTunnels(input) {
		if *link.Edge.ParentDeviceID == deviceID && link.Edge.Evidence[0].Detail["public_key"] == key {
			return link
		}
	}
	t.Fatalf("device %d has no tunnel for %s", deviceID, key)
	return TunnelLink{}
}

func evidenceKinds(link TunnelLink) map[string]bool {
	kinds := map[string]bool{}
	for _, e := range link.Edge.Evidence {
		kinds[e.Kind] = true
	}
	return kinds
}

// The tunnel's own edge says what it is: a tunnel, inferred or ambiguous,
// never the physical "measured", with evidence only from WireGuard state or,
// for a client, the router's neighbour table.
func checkTunnelEdge(t *testing.T, link TunnelLink) {
	t.Helper()
	if link.Edge.Medium != MediumTunnel || link.Edge.Confidence == "measured" || link.Edge.Confidence == "" {
		t.Errorf("edge = %+v, want medium tunnel and never measured", link.Edge)
	}
	if link.Resolved == (link.Edge.Confidence != "inferred") {
		t.Errorf("resolved %v with confidence %q", link.Resolved, link.Edge.Confidence)
	}
	for _, e := range link.Edge.Evidence {
		neighbors := e.Source == SourceNeighbors(4) || e.Source == SourceNeighbors(6)
		if e.Source != SourceWireGuard && !(neighbors && e.Kind == EvidenceTunnelClient) {
			t.Errorf("evidence %+v is neither WireGuard state nor, for a client clue, the neighbour table", e)
		}
	}
}

func unresolvedBecause(t *testing.T, name string, link TunnelLink, reason string) {
	t.Helper()
	checkTunnelEdge(t, link)
	if link.Resolved || !strings.HasPrefix(link.Edge.ChildNode, TunnelEndPrefix) || !strings.Contains(link.Reason, reason) {
		t.Errorf("%s = %+v, want an unresolved leaf because %q", name, link, reason)
	}
}

// Two adopted routers with a site-to-site tunnel resolve both ways by key,
// with the endpoint, allowed IP and reverse peer as evidence when they hold.
// Without the far router's key, nothing else names it.
func TestTunnelBetweenTwoAdoptedRoutersIsBoundByKey(t *testing.T) {
	a, b := sitePair()
	input := TunnelInput{At: readAt, Devices: []TunnelDevice{a, b}}
	link := onlyTunnel(t, input, 1)
	checkTunnelEdge(t, link)
	if !link.Resolved || link.Edge.ChildNode != b.Node || link.Edge.ParentPort != "wg0" {
		t.Fatalf("Office's tunnel = %+v, want resolved to Branch on wg0", link)
	}
	kinds := evidenceKinds(link)
	for _, want := range []string{EvidenceWireGuardPeer, EvidenceTunnelKey, EvidenceTunnelEndpoint, EvidenceTunnelAllowedIP, EvidenceTunnelReverse} {
		if !kinds[want] {
			t.Errorf("evidence kinds = %v, missing %s", kinds, want)
		}
	}
	if back := onlyTunnel(t, input, 2); !back.Resolved || back.Edge.ChildNode != a.Node {
		t.Errorf("Branch's tunnel = %+v, want resolved to Office", back)
	}

	// The key alone binds: the other clues only add evidence.
	for name, tc := range map[string]struct {
		change  func(a, b *TunnelDevice)
		missing string
	}{
		"no endpoint":          {func(a, b *TunnelDevice) { a.Peers[0].Endpoint = netip.AddrPort{} }, EvidenceTunnelEndpoint},
		"allowed IP elsewhere": {func(a, b *TunnelDevice) { a.Peers[0].AllowedIPs = a.Peers[0].AllowedIPs[1:] }, EvidenceTunnelAllowedIP},
		"mapped allowed IP": {func(a, b *TunnelDevice) {
			a.Peers[0].AllowedIPs = []netip.Prefix{netip.MustParsePrefix("::ffff:10.66.0.2/128")}
		}, EvidenceTunnelAllowedIP},
		"branch lists another key":   {func(a, b *TunnelDevice) { b.Peers[0].PublicKey = keyD }, EvidenceTunnelReverse},
		"office's own key not read":  {func(a, b *TunnelDevice) { a.KeysRead, a.OwnKeys = false, nil }, EvidenceTunnelReverse},
		"branch's routes not read":   {func(a, b *TunnelDevice) { b.Read, b.Peers = false, nil }, EvidenceTunnelReverse},
		"endpoint behind a NAT box":  {func(a, b *TunnelDevice) { a.Peers[0].Endpoint = netip.MustParseAddrPort("203.0.113.9:40000") }, EvidenceTunnelEndpoint},
		"office handshake long gone": {func(a, b *TunnelDevice) { a.Peers[0].LatestHandshake = 0 }, ""},
	} {
		a, b := sitePair()
		tc.change(&a, &b)
		link := onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{a, b}}, 1)
		checkTunnelEdge(t, link)
		if !link.Resolved || link.Edge.ChildNode != b.Node || !evidenceKinds(link)[EvidenceTunnelKey] {
			t.Errorf("%s = %+v, want resolved to Branch by key", name, link)
		}
		if tc.missing != "" && evidenceKinds(link)[tc.missing] {
			t.Errorf("%s: evidence %s that does not hold: %+v", name, tc.missing, link.Edge.Evidence)
		}
	}

	cabin := tunnelRouter(3, "00:11:22:00:00:03", "Cabin", "198.51.100.30/24", "10.77.0.1/24")
	cabin.Addresses[1].Prefix = netip.MustParsePrefix("192.168.3.1/24")
	for name, tc := range map[string]struct {
		change func(a, b *TunnelDevice) []TunnelDevice
		reason string
	}{
		"branch's keys not read": {func(a, b *TunnelDevice) []TunnelDevice { b.KeysRead, b.OwnKeys = false, nil; return nil },
			"Branch's own public keys were not read"},
		"key is not Branch's": {func(a, b *TunnelDevice) []TunnelDevice { b.OwnKeys = map[string]string{"wg0": keyD}; return nil },
			"matches none of the WireGuard keys read from Branch"},
		"branch's wg0 has no private key": {func(a, b *TunnelDevice) []TunnelDevice { b.OwnKeys = map[string]string{}; return nil },
			"matches none of the WireGuard keys read from Branch"},
		"key copied to Cabin": {func(a, b *TunnelDevice) []TunnelDevice {
			c := cabin
			c.KeysRead, c.OwnKeys = true, map[string]string{"wg0": keyB}
			return []TunnelDevice{c}
		}, "more than one router interface (Branch wg0, Cabin wg0)"},
		"key copied to Cabin, now paused": {func(a, b *TunnelDevice) []TunnelDevice {
			c := cabin
			c.VetoKeys = map[string]string{"wg0": keyB}
			return []TunnelDevice{c}
		}, "was the own key of Cabin wg0 at its last read, which is not current"},
		"office's own key": {func(a, b *TunnelDevice) []TunnelDevice { a.Peers[0].PublicKey = keyA; return nil },
			"Office's own key on wg0"},
		"nothing points at Branch and its keys are unread": {func(a, b *TunnelDevice) []TunnelDevice {
			b.KeysRead, b.OwnKeys = false, nil
			a.Peers[0].Endpoint, a.Peers[0].AllowedIPs = netip.AddrPort{}, nil
			return nil
		}, "no endpoint, and no allowed IP of it is a known tunnel address"},
	} {
		a, b := sitePair()
		extra := tc.change(&a, &b)
		devices := append([]TunnelDevice{a, b}, extra...)
		unresolvedBecause(t, name, onlyTunnel(t, TunnelInput{At: readAt, Devices: devices}, 1), tc.reason)
	}
}

// A laptop behind Branch, NATed to Branch's WAN address, uses the same
// tunnel address as Branch's own wg0. Endpoint and allowed IP both name
// Branch, but the laptop's key is not Branch's, so it is never Branch, even
// beside a real Office-Branch tunnel on another interface.
func TestTunnelHostBehindARouterWithTheSameTunnelAddressIsNotThatRouter(t *testing.T) {
	a := tunnelRouter(1, "00:11:22:00:00:01", "Office", "198.51.100.10/24", "10.66.0.1/24",
		tunnelPeer(keyC, "198.51.100.20:40112", "10.66.0.2/32"))
	b := tunnelRouter(2, "00:11:22:00:00:02", "Branch", "198.51.100.20/24", "10.66.0.2/24")
	b.Addresses[1].Prefix = netip.MustParsePrefix("192.168.2.1/24")
	b.KeysRead, b.OwnKeys = true, map[string]string{"wg0": keyB}
	link := onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{a, b}}, 1)
	unresolvedBecause(t, "laptop", link, "the endpoint 198.51.100.20 is Branch's address, but the peer's public key matches none")
	if kinds := evidenceKinds(link); !kinds[EvidenceTunnelEndpoint] || !kinds[EvidenceTunnelAllowedIP] || kinds[EvidenceTunnelKey] {
		t.Errorf("laptop evidence = %v, want the endpoint and allowed IP shown and no key", kinds)
	}

	a.Interfaces = []string{"wg0", "wg1"}
	a.Addresses = append(a.Addresses, TunnelAddress{Interface: "wg1", Device: "wg1", Prefix: netip.MustParsePrefix("10.77.0.1/24")})
	a.Peers = append(a.Peers, TunnelPeer{Interface: "wg1", PublicKey: keyB, Endpoint: netip.MustParseAddrPort("198.51.100.20:51820"),
		AllowedIPs: []netip.Prefix{netip.MustParsePrefix("10.77.0.2/32")}, LatestHandshake: readAt - 30})
	input := TunnelInput{At: readAt, Devices: []TunnelDevice{a, b}}
	unresolvedBecause(t, "laptop beside a real tunnel", peerTunnel(t, input, 1, keyC), "matches none of the WireGuard keys read from Branch")
	if real := peerTunnel(t, input, 1, keyB); !real.Resolved || real.Edge.ChildNode != b.Node || real.Edge.ParentPort != "wg1" {
		t.Errorf("real tunnel = %+v, want resolved to Branch on wg1", real)
	}
}

// Without a key match the vetoes still say first why nothing is named.
func TestTunnelVetoesComeBeforeTheKeyReason(t *testing.T) {
	cabin := tunnelRouter(3, "00:11:22:00:00:03", "Cabin", "198.51.100.20/24", "")
	cabin.Interfaces = nil
	cabin.Addresses[1].Prefix = netip.MustParsePrefix("192.168.3.1/24")
	for name, tc := range map[string]struct {
		change func(a, b *TunnelDevice) []TunnelDevice
		reason string
	}{
		"endpoint shared with a router without WireGuard": {func(a, b *TunnelDevice) []TunnelDevice { return []TunnelDevice{cabin} },
			"more than one router"},
		"endpoint of a router without WireGuard": {func(a, b *TunnelDevice) []TunnelDevice {
			c := cabin
			c.Addresses = []TunnelAddress{{Interface: "wan", Device: "eth1", Prefix: netip.MustParsePrefix("198.51.100.30/24"), Upstream: true}}
			a.Peers[0].Endpoint = netip.MustParseAddrPort("198.51.100.30:51820")
			return []TunnelDevice{c}
		}, "has no WireGuard interface"},
		"link-local endpoint that is Branch's": {func(a, b *TunnelDevice) []TunnelDevice {
			b.Addresses = append(b.Addresses, TunnelAddress{Interface: "lan6", Device: "br-lan", Prefix: netip.MustParsePrefix("fe80::1/64")})
			a.Peers[0].Endpoint = netip.MustParseAddrPort("[fe80::1%eth1]:51820")
			return nil
		}, "link-local"},
		"tunnel address also on an unread router": {func(a, b *TunnelDevice) []TunnelDevice {
			c := tunnelRouter(3, "00:11:22:00:00:03", "Cabin", "198.51.100.30/24", "10.66.0.2/24")
			c.Read = false
			return []TunnelDevice{c}
		}, "Cabin, whose WireGuard read is not current"},
		"endpoint is Office's own": {func(a, b *TunnelDevice) []TunnelDevice {
			a.Peers[0].Endpoint = netip.MustParseAddrPort("198.51.100.10:51820")
			return nil
		}, "Office's own addresses"},
	} {
		a, b := sitePair()
		b.KeysRead, b.OwnKeys = false, nil
		extra := tc.change(&a, &b)
		devices := append([]TunnelDevice{a, b}, extra...)
		unresolvedBecause(t, name, onlyTunnel(t, TunnelInput{At: readAt, Devices: devices}, 1), tc.reason)
	}
}

// Default tunnel subnets repeat: two routers with 10.0.0.2 on wg0 are both
// named by the same allowed IP, so nothing is drawn to either.
func TestTunnelRepeatedTunnelAddressIsNeverGuessed(t *testing.T) {
	a := tunnelRouter(1, "00:11:22:00:00:01", "Office", "198.51.100.10/24", "10.0.0.1/24",
		tunnelPeer(keyB, "", "10.0.0.2/32"))
	b := tunnelRouter(2, "00:11:22:00:00:02", "Branch", "198.51.100.20/24", "10.0.0.2/24")
	c := tunnelRouter(3, "00:11:22:00:00:03", "Cabin", "198.51.100.30/24", "10.0.0.2/24")
	unresolvedBecause(t, "repeated", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{a, b, c}}, 1), "more than one router")
}

// A peer whose endpoint is a host on the router's own LAN is never named: the
// router's recently confirmed neighbour entry at the endpoint is kept as
// evidence on the unresolved leaf, since it names the host that held the
// address and no read binds the peer's key to it.
func TestTunnelToAKnownClientAddress(t *testing.T) {
	nas := TunnelClient{Node: "client:00:11:22:33:44:55", Name: "NAS", Address: netip.MustParseAddr("192.168.1.50"),
		Device: "br-lan", Family: 4, State: "REACHABLE"}
	office := func(neighbors ...TunnelClient) TunnelDevice {
		a := tunnelRouter(1, "00:11:22:00:00:01", "Office", "198.51.100.10/24", "10.66.0.1/24",
			tunnelPeer(keyC, "192.168.1.50:51820", "10.66.0.5/32"))
		a.Neighbors = neighbors
		return a
	}
	link := onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(nas)}}, 1)
	checkTunnelEdge(t, link)
	unresolvedBecause(t, "client", link, "held by NAS in Office's neighbour table, but no read binds the peer's public key to a host")
	if link.Edge.ChildNode == nas.Node || !evidenceKinds(link)[EvidenceTunnelClient] {
		t.Fatalf("client = %+v, want an unresolved leaf carrying the neighbour entry", link)
	}

	other := nas
	other.Node = "client:00:11:22:33:44:66"
	unresolvedBecause(t, "two hosts", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(nas, other)}}, 1), "more than one host")

	// No observed entry: host hints, leases and static ethers never reach
	// Neighbors, so the match is missing.
	unresolvedBecause(t, "no neighbour entry", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office()}}, 1), "no recent, confirmed entry")

	// The entry is on another interface than the subnet holding the
	// endpoint: an overlapping network elsewhere on the router.
	onWiFi := nas
	onWiFi.Device = "wlan-guest"
	unresolvedBecause(t, "entry on another interface", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(onWiFi)}}, 1), "no recent, confirmed entry")

	// Two of the router's own LANs hold the endpoint: which interface it is on is not known, even with an entry
	// on the first.
	overlap := office(nas)
	overlap.Addresses = append(overlap.Addresses, TunnelAddress{Interface: "guest", Device: "br-guest", Prefix: netip.MustParsePrefix("192.168.1.1/24")})
	unresolvedBecause(t, "overlapping LANs", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{overlap}}, 1), "no match in the available router and LAN records")

	// No handshake for a while: the endpoint may be an address the NAS
	// held earlier.
	quiet := office(nas)
	quiet.Peers[0].LatestHandshake = readAt - TunnelHandshakeWindow - 60
	unresolvedBecause(t, "old handshake", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{quiet}}, 1), "no handshake within")

	// Branch has an overlapping 192.168.1.0/24 LAN holding the endpoint as
	// its own address: a veto.
	branch := tunnelRouter(2, "00:11:22:00:00:02", "Branch", "198.51.100.20/24", "")
	branch.Interfaces = nil
	branch.Addresses[1].Prefix = netip.MustParsePrefix("192.168.1.50/24")
	unresolvedBecause(t, "endpoint another router holds", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(nas), branch}}, 1), "no WireGuard interface")

	// A public endpoint is translated on the way in.
	public := office(TunnelClient{Node: nas.Node, Name: "NAS", Address: netip.MustParseAddr("192.0.2.44"), Device: "eth1", Family: 4, State: "REACHABLE"})
	public.Peers[0].Endpoint = netip.MustParseAddrPort("192.0.2.44:51820")
	unresolvedBecause(t, "public endpoint", onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{public}}, 1), "no match in the available router and LAN records")

	// The key beats the neighbour entry: a peer whose key is Cabin's own is
	// Cabin, wherever its endpoint sits.
	cabin := tunnelRouter(3, "00:11:22:00:00:03", "Cabin", "198.51.100.30/24", "10.77.0.1/24")
	cabin.Addresses[1].Prefix = netip.MustParsePrefix("192.168.3.1/24")
	cabin.KeysRead, cabin.OwnKeys = true, map[string]string{"wg0": keyC}
	if link := onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(nas), cabin}}, 1); !link.Resolved || link.Edge.ChildNode != cabin.Node {
		t.Errorf("router's key behind a LAN address = %+v, want Cabin", link)
	}
	// A router with other keys leaves the peer unresolved with the neighbour entry, and the evidence says how many
	// routers' keys were compared.
	cabin.OwnKeys = map[string]string{"wg0": keyD}
	unread := tunnelRouter(2, "00:11:22:00:00:02", "Branch", "198.51.100.20/24", "10.88.0.1/24")
	unread.Addresses[1].Prefix = netip.MustParsePrefix("192.168.2.1/24")
	link = onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{office(nas), cabin, unread}}, 1)
	unresolvedBecause(t, "client beside routers", link, "held by NAS")
	if d := link.Edge.Evidence[1].Detail; d["routers_keys_read"] != 1 || d["routers_keys_unread"] != 1 {
		t.Errorf("client evidence = %+v, want one router's keys compared and one not read", d)
	}
}

// No endpoint, an unreadable one, or nothing known at it: unresolved leaves
// with the reason, never a link.
func TestTunnelWithoutUsableClueIsAnUnresolvedLeaf(t *testing.T) {
	for name, tc := range map[string]struct {
		peer   TunnelPeer
		reason string
	}{
		"none":       {tunnelPeer(keyC, ""), "gives this peer no endpoint"},
		"unreadable": {TunnelPeer{Interface: "wg0", PublicKey: keyC, EndpointUnreadable: true}, "could not print"},
		"unknown":    {tunnelPeer(keyC, "192.0.2.99:51820", "0.0.0.0/0"), "no match in the available router and LAN records"},
	} {
		a := tunnelRouter(1, "00:11:22:00:00:01", "Office", "198.51.100.10/24", "10.66.0.1/24", tc.peer)
		link := onlyTunnel(t, TunnelInput{At: readAt, Devices: []TunnelDevice{a}}, 1)
		unresolvedBecause(t, name, link, tc.reason)
		if link.Edge.ChildNode != TunnelEndNode(1, "wg0", keyC) {
			t.Errorf("%s: leaf node = %q", name, link.Edge.ChildNode)
		}
	}
}
