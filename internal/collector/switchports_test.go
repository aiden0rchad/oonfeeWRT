package collector

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The fixtures in testdata/switchports were written from OpenWrt's source,
// not from memory: swconfig cli.c (show_global/show_port/print_attr_val),
// the kernel drivers' attribute tables (mt7530.c, ar8216.c, ip17xx.c),
// base-files uci-defaults.sh for board.json, luci.c for getNetworkDevices and
// netifd device.c for network.device status. Commits: phase-28a/refs.

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "switchports", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func links(ports []SwconfigPort) map[int]string {
	out := map[int]string{}
	for _, p := range ports {
		out[p.Num] = p.Link
	}
	return out
}

func TestSwconfigShowReadsEveryPortsLinkAndIgnoresMultiLineValues(t *testing.T) {
	ports, err := ParseSwconfigShow(fixture(t, "swconfig-show-mt7530.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// arl_table prints "Port 0: MAC ..." and mib prints "Port 0 MIB
	// counters"; neither may open a port or duplicate one.
	want := map[int]string{0: LinkUp, 1: LinkDown, 2: LinkDown, 3: LinkUp, 4: LinkUp, 5: LinkDown, 6: LinkUp}
	got := links(ports)
	if len(ports) != 7 || len(got) != len(want) {
		t.Fatalf("ports = %+v", ports)
	}
	for n, l := range want {
		if got[n] != l {
			t.Errorf("port %d link = %q, want %q", n, got[n], l)
		}
	}
}

func TestSwconfigUnansweredOrForeignLinkIsUnknownNotDown(t *testing.T) {
	ar, err := ParseSwconfigShow(fixture(t, "swconfig-show-ar8327.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if ar[2].Link != LinkUnknown || ar[2].Note == "" {
		t.Fatalf("\"???\" link = %+v, want unknown with a reason", ar[2])
	}
	if ar[3].Link != LinkDown || ar[5].Link != LinkUp {
		t.Fatalf("ar8327 ports = %+v", ar)
	}
	// ip17xx replaces the kernel's "link" with an integer speed; its link state is the "status" string
	// (ip17xx.c ip17xx_get_port_status). "???" there is a failed get: unknown, not down.
	ip, err := ParseSwconfigShow(fixture(t, "swconfig-show-ip17xx.txt"))
	if err != nil {
		t.Fatal(err)
	}
	wantIP := map[int]string{0: LinkUp, 1: LinkDown, 2: LinkUp, 3: LinkUnknown, 4: LinkDown}
	if got := links(ip); len(ip) != 6 {
		t.Fatalf("ip17xx ports = %+v", ip)
	} else {
		for n, l := range wantIP {
			if got[n] != l {
				t.Errorf("ip17xx port %d link = %q, want %q", n, got[n], l)
			}
		}
	}
	if ip[3].Note == "" {
		t.Fatalf("ip17xx failed get has no reason: %+v", ip[3])
	}
}

// A link line cut short, or a port block after the VLANs, is not the CLI's output: never read as up.
func TestSwconfigShowTruncatedOrMisplacedLinkIsNotUp(t *testing.T) {
	ports, err := ParseSwconfigShow([]byte("Global attributes:\n\tenable_vlan: 1\nPort 0:\n\tlink: port:0 link:up\n"))
	if err != nil || len(ports) != 1 || ports[0].Link != LinkUnknown {
		t.Fatalf("truncated link line = %+v, %v; want unknown", ports, err)
	}
	if _, err := ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tlink: port:0 link:down\nVLAN 1:\n\tports: 0\nPort 1:\n\tlink: port:1 link:up speed:1000baseT full-duplex \n")); err == nil {
		t.Fatal("a port after the VLAN sections was accepted")
	}
	// Only cli.c's exact link-up shape is up; and an ip17xx-shaped "status" never overrides a stock link line,
	// malformed or naming another port.
	for name, link := range map[string]string{
		"unknown speed token": "port:0 link:up speed:2500baseT full-duplex auto",
		"trailing text":       "port:0 link:up speed:1000baseT full-duplex auto garbage",
		"another port":        "port:3 link:up speed:1000baseT full-duplex ",
	} {
		out := "Global attributes:\nPort 0:\n\tlink: " + link + "\n\tstatus: up, 100 Mbps, full duplex, auto-negotiate\n"
		ports, err := ParseSwconfigShow([]byte(out))
		if err != nil || len(ports) != 1 || ports[0].Link != LinkUnknown {
			t.Errorf("%s: %+v, %v; want unknown", name, ports, err)
		}
	}
	ports, err = ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tlink: 0\n\tstatus: down, then something\n"))
	if err != nil || ports[0].Link == LinkDown {
		t.Fatalf("ip17xx status with foreign text = %+v, %v; want not down", ports, err)
	}
	ports, err = ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tlink: port:0 link:up speed:1000baseT full-duplex txflow rxflow eee1000 auto\n"))
	if err != nil || ports[0].Link != LinkUp {
		t.Fatalf("stock link-up with every flag = %+v, %v; want up", ports, err)
	}
}

// swconfig exits 0 with no output when its netlink setup fails (cli.c:271-273, swlib.c:815): no evidence the
// switch is gone.
func TestSwconfigEmptyListIsAFailureNotNoSwitch(t *testing.T) {
	raw := []byte(`{"code":0,"stdout":""}`)
	if err := decodeSwconfigList(raw, &Snapshot{}); err == nil {
		t.Fatal("empty swconfig list was accepted")
	}
}

func TestSwconfigShowRejectsOutputOfAnotherShape(t *testing.T) {
	for name, out := range map[string]string{
		"no global section": "Port 0:\n\tlink: port:0 link:up\n",
		"duplicate port":    "Global attributes:\nPort 1:\n\tlink: port:1 link:down\nPort 1:\n",
		"two link lines":    "Global attributes:\nPort 1:\n\tlink: port:1 link:down\n\tlink: port:1 link:down\n",
		"usage text":        "swconfig list\nswconfig dev <dev> [port <port>|vlan <vlan>] (help|set <key> <value>|get <key>|load <config>|show)\n",
	} {
		if _, err := ParseSwconfigShow([]byte(out)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A port with no link attribute at all is listed, as unknown.
	ports, err := ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tpvid: 1\n"))
	if err != nil || len(ports) != 1 || ports[0].Link != LinkUnknown {
		t.Fatalf("ports = %+v, err = %v", ports, err)
	}
	// A link line naming another port is not trusted.
	ports, _ = ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tlink: port:3 link:up speed:1000baseT full-duplex \n"))
	if ports[0].Link != LinkUnknown {
		t.Fatalf("mismatched link line = %+v", ports[0])
	}
}

func TestSwconfigListAndBoardSwitches(t *testing.T) {
	names, err := ParseSwconfigList(fixture(t, "swconfig-list.txt"))
	if err != nil || len(names) != 1 || names[0] != "switch0" {
		t.Fatalf("names = %v, err = %v", names, err)
	}
	if names, err := ParseSwconfigList(nil); err != nil || len(names) != 0 {
		t.Fatalf("empty list = %v, %v", names, err)
	}
	if _, err := ParseSwconfigList([]byte("Found: sw;rm - x\n")); err == nil {
		t.Fatal("unsafe switch name accepted")
	}
	board, err := ParseBoardSwitches(fixture(t, "board-swconfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	ports := board["switch0"]
	if len(ports) != 6 || ports[0].Role != "lan" || ports[0].Index == nil || *ports[0].Index != 4 ||
		!ports[5].CPU || ports[5].Num != 6 || ports[5].Device != "eth0" || ports[4].Role != "wan" {
		t.Fatalf("board ports = %+v", ports)
	}
	if b, err := ParseBoardSwitches([]byte(`{"model":{}}`)); err != nil || b == nil || len(b) != 0 {
		t.Fatalf("board without switch = %v, %v", b, err)
	}
}

func TestNetworkDevicesKeepAdminStateCarrierAndCounters(t *testing.T) {
	var s Snapshot
	if err := decodePortNetDevices(fixture(t, "getnetworkdevices-dsa.json"), &s); err != nil {
		t.Fatal(err)
	}
	byName := map[string]PortNetDev{}
	for _, d := range s.SwitchPorts.NetDevs {
		byName[d.Name] = d
	}
	lan4, lan1 := byName["lan4"], byName["lan1"]
	if lan4.DevType != "dsa" || lan4.AdminUp == nil || *lan4.AdminUp || lan4.Carrier == nil || *lan4.Carrier {
		t.Fatalf("lan4 = %+v", lan4)
	}
	if lan1.Master != "br-lan" || lan1.RxBytes == nil || *lan1.RxBytes != 123456789 || !*lan1.Carrier {
		t.Fatalf("lan1 = %+v", lan1)
	}
}

func setSwitch(t *testing.T, mode string, down ...string) {
	t.Helper()
	setSwitchWith(t, map[string]any{"mode": mode, "down": down})
}

func setSwitchWith(t *testing.T, args map[string]any) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	t.Cleanup(admin.Close)
	if err := admin.Call(ctx, "__test", "set_switch", args, nil); err != nil {
		t.Fatalf("set_switch %v: %v", args, err)
	}
	t.Cleanup(func() {
		_ = admin.Call(context.Background(), "__test", "set_switch", map[string]any{"mode": "default"}, nil)
	})
}

func portsPoller(now *time.Time, target Target) *poller {
	return &poller{
		c:      New(newRecorder(), Options{Now: func() time.Time { return *now }, Log: quiet()}),
		target: target,
		meshAt: *now, logAt: *now, topologyAt: *now,
	}
}

// A swconfig board's first poll learns the switch names; the show cannot be
// in that batch, so the next poll carries it rather than waiting a whole
// interval. After that the reads wait SwitchPortsInterval.
func TestSwconfigPortsAreReadOnTheNextPollAfterTheListThenOnTheInterval(t *testing.T) {
	setSwitch(t, "swconfig", "3")
	now := time.Unix(10_000, 0)
	p := portsPoller(&now, Target{DeviceID: 1, SwconfigPorts: true})
	first := steeringPoll(t, p)
	r := first.SwitchPorts
	if r == nil || !r.ListPart.Answered || !r.BoardPart.Answered || len(r.Switches) != 0 {
		t.Fatalf("first poll = %+v", r)
	}
	now = now.Add(time.Minute)
	second := steeringPoll(t, p).SwitchPorts
	if second == nil || len(second.Switches) != 1 || !second.Switches[0].Part.Answered || second.ListPart.Asked {
		t.Fatalf("second poll = %+v", second)
	}
	// The mock was told port 3 is down; the fixture has it up.
	if got := links(second.Switches[0].Ports); got[3] != LinkDown || got[0] != LinkUp {
		t.Fatalf("links = %v", got)
	}
	now = now.Add(time.Minute)
	if third := steeringPoll(t, p).SwitchPorts; third != nil {
		t.Fatalf("read again inside the interval: %+v", third)
	}
	now = now.Add(SwitchPortsInterval)
	if fourth := steeringPoll(t, p).SwitchPorts; fourth == nil || len(fourth.Switches) != 1 {
		t.Fatalf("not read after the interval: %+v", fourth)
	}
}

func TestSwconfigRefusedOrUnreadableShowIsAFailureNotAnEmptySwitch(t *testing.T) {
	for mode, cause := range map[string]DegradationCause{
		"swconfig-denied": CausePermission, "swconfig-garbage": CauseDecode,
	} {
		t.Run(mode, func(t *testing.T) {
			setSwitch(t, mode)
			now := time.Unix(10_000, 0)
			p := portsPoller(&now, Target{DeviceID: 1, SwconfigPorts: true})
			steeringPoll(t, p)
			now = now.Add(time.Minute)
			snap := steeringPoll(t, p)
			sw := snap.SwitchPorts.Switches
			if len(sw) != 1 || sw[0].Part.Answered || sw[0].Part.Cause != cause || len(sw[0].Ports) != 0 {
				t.Fatalf("switches = %+v", sw)
			}
			degraded := false
			for _, d := range snap.Degraded {
				if d.Object == "file" && d.Method == "exec" {
					degraded = true
				}
			}
			if !degraded {
				t.Fatalf("failure not recorded as a degradation: %+v", snap.Degraded)
			}
		})
	}
}

// When the topology read is due it already carries getNetworkDevices; the
// port read shares that call instead of asking twice.
func TestDSAPortsShareTheTopologyNetworkDevicesCall(t *testing.T) {
	setSwitch(t, "dsa")
	now := time.Unix(10_000, 0)
	p := portsPoller(&now, Target{DeviceID: 1, DSAPorts: true})
	p.topologyAt = time.Time{} // topology due
	calls := p.buildCalls(Baseline, nil, nil)
	calls = p.switchPortCalls(p.target, calls, true)
	n := 0
	for _, c := range calls {
		if c.inv.Method == "getNetworkDevices" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("getNetworkDevices asked %d times", n)
	}
	// buildCalls stamped both cadences; make both due again for the poll.
	p.portsAt, p.topologyAt = time.Time{}, time.Time{}
	snap := steeringPoll(t, p)
	r := snap.SwitchPorts
	if r == nil || !r.NetDevsPart.Answered || len(snap.Topology.NetworkDevices) == 0 {
		t.Fatalf("ports = %+v, topology devices = %d", r, len(snap.Topology.NetworkDevices))
	}
	dsa := 0
	for _, d := range r.NetDevs {
		if d.DevType == "dsa" {
			dsa++
		}
	}
	if dsa != 5 {
		t.Fatalf("dsa ports = %d, want 5", dsa)
	}
}

// Phase 41: the mock router's netifd status carries br-lan's bridge-attributes and, when told, its bridge-vlans, and
// the poll that already reads network.device status keeps them: no new call is made for them.
func TestDSABridgeVLANsArriveWithTheStatusThePollAlreadyReads(t *testing.T) {
	setSwitchWith(t, map[string]any{"mode": "dsa", "vlans": []map[string]any{
		{"id": 1, "local": true, "ports": []string{"lan1:*", "lan2:*"}}, {"id": 10, "ports": []string{"lan1:t"}}}})
	now := time.Unix(10_000, 0)
	p := portsPoller(&now, Target{DeviceID: 1, DSAPorts: true})
	snap := steeringPoll(t, p)
	b := snap.Interfaces["br-lan"].Bridge
	if !snap.NetDevsFresh || b == nil || !b.AttributesKnown || !b.VLANFiltering || len(b.VLANs) != 2 ||
		b.VLANs[1].Ports[0] != (NetifdVLANPort{Name: "lan1", Tagged: true}) {
		t.Fatalf("br-lan = %+v", b)
	}
}

// Phase 28b. Speed and duplex come only from what each source prints for a port with link, each read as that
// source writes it (phase-28b/refs): LuCI's sysfs speed is -1 for SPEED_UNKNOWN and its duplex may be "unknown";
// netifd's "%d%c" says 'F' for full and for unknown alike; swconfig names only 10, 100 and 1000.
func TestPortSpeedAndDuplexAreReadOnlyAsEachSourcePrintsThem(t *testing.T) {
	var s Snapshot
	if err := decodePortNetDevices(fixture(t, "getnetworkdevices-dsa.json"), &s); err != nil {
		t.Fatal(err)
	}
	byName := map[string]PortNetDev{}
	for _, d := range s.SwitchPorts.NetDevs {
		byName[d.Name] = d
	}
	type want struct {
		speed  int // 0: none
		duplex string
	}
	for name, w := range map[string]want{"lan1": {1000, "full"}, "lan2": {100, "half"}, "lan3": {}, "lan4": {}} {
		d := byName[name]
		got := 0
		if d.SpeedMbps != nil {
			got = *d.SpeedMbps
		}
		if got != w.speed || d.Duplex != w.duplex {
			t.Errorf("%s speed = %d %q, want %d %q", name, got, d.Duplex, w.speed, w.duplex)
		}
	}
	if d := byName["lan1"]; d.RxErrors == nil || d.TxErrors == nil {
		t.Errorf("lan1 error counters missing: %+v", d)
	}
	// A value of the wrong type leaves the speed unknown without losing the port.
	odd := []byte(`{"lan1":{"name":"lan1","devtype":"dsa","up":true,"link":{"carrier":true,"speed":"1000","duplex":1}}}`)
	var o Snapshot
	if err := decodePortNetDevices(odd, &o); err != nil || len(o.SwitchPorts.NetDevs) != 1 ||
		o.SwitchPorts.NetDevs[0].SpeedMbps != nil || o.SwitchPorts.NetDevs[0].Duplex != "" {
		t.Fatalf("mistyped speed = %+v, %v", o.SwitchPorts, err)
	}

	for in, w := range map[string]struct {
		speed int
		half  bool
	}{"1000F": {1000, false}, "100H": {100, true}, "10H": {10, true}, "2500F": {2500, false},
		"-1F": {}, "0F": {}, "": {}, "1000": {}, "1000X": {}, "99999999F": {}, " 1000F": {}} {
		speed, half := parseNetifdSpeed(in)
		got := 0
		if speed != nil {
			got = *speed
		}
		if got != w.speed || half != w.half {
			t.Errorf("netifd %q = %d half=%v, want %d half=%v", in, got, half, w.speed, w.half)
		}
	}

	speedOf := func(p SwconfigPort) int {
		if p.SpeedMbps == nil {
			return 0
		}
		return *p.SpeedMbps
	}
	mt, err := ParseSwconfigShow(fixture(t, "swconfig-show-mt7530.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if speedOf(mt[0]) != 1000 || mt[0].Duplex != "full" || speedOf(mt[3]) != 100 || mt[3].Duplex != "half" ||
		speedOf(mt[1]) != 0 || mt[1].Duplex != "" {
		t.Fatalf("mt7530 speeds = %+v", mt)
	}
	// speed_str's "unknown" (2.5 G and up, or a driver that sets none) is up with no speed; the duplex word stands.
	un, err := ParseSwconfigShow([]byte("Global attributes:\nPort 0:\n\tlink: port:0 link:up speed:unknown full-duplex auto\n"))
	if err != nil || un[0].Link != LinkUp || un[0].SpeedMbps != nil || un[0].Duplex != "full" {
		t.Fatalf("speed:unknown = %+v, %v", un, err)
	}
	// ip17xx: the PHY's reading for a user port; the CPU port's fixed "up, 100 Mbps, cpu port" is no reading.
	ip, err := ParseSwconfigShow(fixture(t, "swconfig-show-ip17xx.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if speedOf(ip[0]) != 100 || ip[0].Duplex != "full" || speedOf(ip[2]) != 10 || ip[2].Duplex != "half" ||
		ip[5].Link != LinkUp || ip[5].SpeedMbps != nil || ip[5].Duplex != "" {
		t.Fatalf("ip17xx speeds = %+v", ip)
	}
}

// A bridge's configured VLANs come from network.device status as netifd prints them (bridge.c bridge_dump_info and
// bridge_dump_port, the same at the 23.05, 24.10 and 25.12 pins): bridge-attributes' vlan_filtering, and with VLANs
// configured, bridge-vlans whose ports read "name", "name:t", "name:*" or "name:t*". Anything else leaves the bridge's
// VLANs unknown without losing the counters the same reply carries.
func TestNetifdBridgeVLANsAreReadAsNetifdPrintsThem(t *testing.T) {
	var plain, vlans Snapshot
	if err := decodeNetDevices(fixture(t, "network-device-status-dsa.json"), &plain); err != nil {
		t.Fatal(err)
	}
	if b := plain.Interfaces["br-lan"].Bridge; b == nil || !b.AttributesKnown || b.VLANFiltering || len(b.VLANs) != 0 ||
		!slices.Equal(b.Members, []string{"lan1", "lan2", "lan3", "phy0-ap0"}) || plain.Interfaces["lan1"].Bridge != nil {
		t.Fatalf("plain = %+v", b)
	}
	if err := decodeNetDevices(fixture(t, "network-device-status-dsa-vlans.json"), &vlans); err != nil {
		t.Fatal(err)
	}
	b := vlans.Interfaces["br-lan"].Bridge
	if b == nil || !b.VLANFiltering || b.VLANsMalformed || len(b.VLANs) != 3 || b.VLANs[1].ID != 10 ||
		!slices.Equal(b.VLANs[0].Ports, []NetifdVLANPort{{Name: "lan1", PVID: true}, {Name: "lan2"}, {Name: "lan3", PVID: true}}) ||
		!slices.Equal(b.VLANs[1].Ports, []NetifdVLANPort{{Name: "lan1", Tagged: true}, {Name: "lan2", Tagged: true}, {Name: "lan3"}}) {
		t.Fatalf("vlans = %+v", b)
	}
	if got := decodeNetifdBridge(nil, []byte(`{"vlan_filtering":true}`), []byte(`[{"id":10,"ports":["lan1:t*"]}]`)); got.VLANsMalformed ||
		got.VLANs[0].Ports[0] != (NetifdVLANPort{Name: "lan1", Tagged: true, PVID: true}) {
		t.Fatalf("t* = %+v", got)
	}
	for _, bad := range []string{`[{"id":10,"ports":["lan1:"]}]`, `[{"id":10,"ports":["lan1:u"]}]`, `[{"id":0,"ports":[]}]`,
		`[{"ports":["lan1"]}]`, `[{"id":10,"ports":[7]}]`, `{"id":10}`} {
		if got := decodeNetifdBridge(nil, []byte(`{"vlan_filtering":true}`), []byte(bad)); !got.VLANsMalformed || got.VLANs != nil {
			t.Errorf("%s = %+v", bad, got)
		}
	}
	if got := decodeNetifdBridge([]byte(`["lan1"]`), []byte(`{"vlan_filtering":1}`), nil); got.AttributesKnown {
		t.Errorf("a non-boolean vlan_filtering = %+v", got)
	}
	// A malformed table does not cost the counters.
	row := []byte(`{"br-lan":{"up":true,"carrier":true,"statistics":{"rx_bytes":5},"bridge-members":["lan1"],"bridge-vlans":"x"}}`)
	var s Snapshot
	if err := decodeNetDevices(row, &s); err != nil || !s.Interfaces["br-lan"].Stats.RxBytesKnown || !s.Interfaces["br-lan"].Bridge.VLANsMalformed {
		t.Fatalf("err=%v %+v", err, s.Interfaces["br-lan"])
	}
}

// A member list with one entry not a name is not netifd's form: no member is
// taken from it, so a valid name beside the bad entry cannot pass for one.
func TestNetifdBridgeMembersAreAllOrNothing(t *testing.T) {
	for raw, want := range map[string][]string{
		`["lan1","lan2"]`:     {"lan1", "lan2"},
		`["lan1",null]`:       nil,
		`["lan1",7]`:          nil,
		`["lan1",""]`:         nil,
		`["lan1","lan1"]`:     nil,
		`["lan1","bad/name"]`: nil,
		// An address alias label, which the kernel never gives an interface.
		`["lan1","eth0:1"]`: nil,
		`["lan1",".."]`:     nil,
		`null`:              nil,
		`"lan1"`:            nil,
	} {
		b := decodeNetifdBridge([]byte(raw), []byte(`{"vlan_filtering":false}`), nil)
		if !slices.Equal(b.Members, want) || b.MembersMalformed != (want == nil) || !b.AttributesKnown {
			t.Errorf("%s: members %v malformed %v", raw, b.Members, b.MembersMalformed)
		}
	}
}
