package collector

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The read of a switch's ports (Phase 28a, D17): which ports exist and
// whether each has link. Read-only; nothing here changes a switch.
//
// # Sources
//
// Every shape below was checked against OpenWrt's own source, pinned in the
// phase notes (phase-28a/refs/SOURCES.md):
//
//   - DSA user ports: luci-rpc.getNetworkDevices (luci
//     libs/rpcd-mod-luci/src/luci.c, rpc_luci_parse_network_device_sys at
//     8d1aecd) lists every entry under /sys/class/net. A DSA user port carries
//     devtype "dsa" (the kernel sets DEVTYPE=dsa: net/dsa/user.c dsa_type).
//     flags.up is IFF_UP, the administrative state; link.carrier is the
//     sysfs carrier, which reads false on an interface that is down.
//   - netifd's network.device status (netifd device.c device_dump_status at
//     bd6f4d4) lists only devices netifd itself tracks: those its
//     configuration references (a bridge's ports, an interface's device).
//     A DSA port no configuration names is not in it. So the port LIST comes
//     from getNetworkDevices, and network.device status only freshens the
//     link state of the ports it does carry, on every poll.
//   - swconfig: `swconfig list` prints "Found: <dev> - <alias>" per switch
//     (swconfig swlib.c list_switch). `swconfig dev <dev> show` prints
//     "Global attributes:", then "Port <n>:" for every port, then
//     "VLAN <n>:" for VLANs with members, each followed by "\t<attr>: <value>"
//     lines (cli.c show_global/show_port/show_vlan). The link attribute is
//     "port:<n> link:up speed:... <full|half>-duplex ..." or
//     "port:<n> link:down" (cli.c print_attr_val, SWITCH_TYPE_LINK), "???"
//     when the driver fails to answer (cli.c show_attrs), and on a driver
//     that defines its own "link" attribute it can be something else
//     entirely: ip17xx's is an integer speed (kernel ip17xx.c). String
//     attributes such as "mib" and "arl_table" span several lines that do
//     not start with a tab, and arl_table's lines read "Port <n>: MAC ..."
//     (ar8216.c, mt7530.c), so only an exact "Port <n>:" line opens a port.
//   - Port labels on a swconfig board: board.json's switch section, through
//     luci-rpc.getBoardJSON (base-files uci-defaults.sh
//     _ucidef_add_switch_port): ports[] of {num, device, role, index}. A port
//     with a device is the CPU port; role and index are the label printed on
//     the case ("lan" 4 is LAN 4).
//
// # Cost
//
// The port reads ride the poll's batch: no request of their own. They are
// taken every SwitchPortsInterval, not on every poll, because swconfig is a
// process spawn and DEVICE-BUDGET keeps file.exec to the slow loop. The
// switch list and the board description change only when someone reflashes
// or rewires, so they are re-read with the other slow facts.

// SwitchPortsInterval is how often a full poll carries the port reads.
const SwitchPortsInterval = 5 * time.Minute

// SwitchPortsStaleAfter is how old a port read may be before neither the
// ports view nor the port history uses it: two missed read intervals plus
// the longest backed-off poll.
const SwitchPortsStaleAfter = 2*SwitchPortsInterval + DefaultMaxInterval

// Link states a port read can report. The empty string is never used: a
// value that is not known is LinkUnknown with a reason.
const (
	LinkUp       = "up"
	LinkDown     = "down"
	LinkDisabled = "disabled"
	LinkUnknown  = "unknown"
)

// PortsPart is the outcome of one port read.
type PortsPart struct {
	Asked    bool
	Answered bool
	Cause    DegradationCause
	Err      string
}

// PortNetDev is one network device as getNetworkDevices reported it, reduced
// to what the port view uses. Nil pointers are fields the reply lacked.
type PortNetDev struct {
	Name    string
	DevType string
	Master  string
	// Parent is LuCI's "parent", the device an 802.1q device sits on.
	Parent string
	// AdminUp is flags.up (IFF_UP); Carrier is link.carrier.
	AdminUp *bool
	Carrier *bool
	RxBytes *uint64
	TxBytes *uint64
	// RxErrors and TxErrors are stats.rx_errors and tx_errors. LuCI writes 0
	// when the sysfs read fails (strtoull of an empty string), so a drop to
	// zero reads as a counter reset, never as a negative delta.
	RxErrors *uint64
	TxErrors *uint64
	// SpeedMbps is link.speed, LuCI's atoi of /sys/class/net/<dev>/speed
	// (luci.c:1096-1098), kept only when positive: the kernel prints
	// SPEED_UNKNOWN as -1 (net-sysfs.c speed_show, ethtool.h:1904) and libubox
	// formats the u32 as signed (blobmsg_json.c:269), and LuCI leaves the field
	// out when the read fails (an interface that is not running). Duplex is
	// link.duplex, "full" or "half"; the kernel's "unknown" and anything else
	// is "".
	SpeedMbps *int
	Duplex    string
}

// SwconfigPort is one "Port <n>:" block of `swconfig dev <dev> show`.
type SwconfigPort struct {
	Num  int
	Link string
	// Note says why Link is LinkUnknown; empty otherwise.
	Note string
	// SpeedMbps and Duplex are the negotiated speed and duplex the link line
	// (or ip17xx's status) printed beside link:up; nil and "" otherwise.
	// swconfig prints "speed:unknown" for every speed but 10, 100 and 1000
	// (cli.c speed_str), which stays nil.
	SpeedMbps *int
	Duplex    string
	// FixedCPU marks ip17xx's CPU port, whose "up, 100 Mbps, cpu port" is a
	// fixed string (ip17xx.c:1089), not a reading: no history is recorded.
	FixedCPU bool
}

// SwconfigSwitch is one switch's show output.
type SwconfigSwitch struct {
	Name  string
	Ports []SwconfigPort
	Part  PortsPart
}

// BoardSwitchPort is one entry of board.json's switch.<name>.ports.
type BoardSwitchPort struct {
	Num   int
	Role  string
	Index *int
	// CPU is true for the port board.json gives a device (the CPU port).
	CPU    bool
	Device string
}

// SwitchPortsRead is one poll's port reads. Nil on a Snapshot means the poll
// did not ask.
type SwitchPortsRead struct {
	NetDevs     []PortNetDev
	NetDevsPart PortsPart

	// SwitchNames is `swconfig list`, when this poll asked for it.
	SwitchNames []string
	ListPart    PortsPart
	Switches    []SwconfigSwitch

	// Board is board.json's switch section, when this poll asked for it.
	// An answered board with no switch section is an empty, non-nil map.
	Board     map[string][]BoardSwitchPort
	BoardPart PortsPart
}

// Port read kinds carried on a call.
const (
	portsNetDevs = "netdevs"
	portsList    = "swlist"
	portsBoard   = "board"
	portsShow    = "show:"
)

func (r *SwitchPortsRead) part(kind string) *PortsPart {
	switch {
	case kind == portsNetDevs:
		return &r.NetDevsPart
	case kind == portsList:
		return &r.ListPart
	case kind == portsBoard:
		return &r.BoardPart
	case strings.HasPrefix(kind, portsShow):
		name := strings.TrimPrefix(kind, portsShow)
		for i := range r.Switches {
			if r.Switches[i].Name == name {
				return &r.Switches[i].Part
			}
		}
		r.Switches = append(r.Switches, SwconfigSwitch{Name: name})
		return &r.Switches[len(r.Switches)-1].Part
	}
	return nil
}

func (s *Snapshot) portsPart(kind string) *PortsPart {
	if s.SwitchPorts == nil {
		s.SwitchPorts = &SwitchPortsRead{}
	}
	return s.SwitchPorts.part(kind)
}

func (s *Snapshot) portsFailed(kind string, cause DegradationCause, err string) {
	if kind == "" {
		return
	}
	p := s.portsPart(kind)
	p.Answered, p.Cause, p.Err = false, cause, err
}

func (s *Snapshot) portsAnswered(kind string) {
	if kind == "" {
		return
	}
	// The shared getNetworkDevices call can answer for topology while its
	// port decode failed; that failure stands.
	if p := s.portsPart(kind); p.Err == "" {
		p.Answered = true
	}
}

// takeSwitchPorts is the cadence gate. It stamps the attempt, so a refused
// read is retried at the next interval rather than on every poll.
func (p *poller) takeSwitchPorts() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.c.now()
	if !p.portsAt.IsZero() && now.Sub(p.portsAt) >= 0 && now.Sub(p.portsAt) < SwitchPortsInterval {
		return false
	}
	p.portsAt = now
	return true
}

// switchPortCalls adds this poll's port reads to calls when they are due. A
// getNetworkDevices call already in the batch for topology is shared rather
// than repeated, and is read for the ports whether or not they are due: what
// it says, a failure included, is the newest word on the DSA ports.
func (p *poller) switchPortCalls(target Target, calls []call, due bool) []call {
	if target.DSAPorts {
		shared := false
		for i := range calls {
			if calls[i].inv.Object == "luci-rpc" && calls[i].inv.Method == "getNetworkDevices" {
				topologyDecode := calls[i].decode
				calls[i].decode = func(raw json.RawMessage, s *Snapshot) error {
					// The port decode is stricter about nothing the topology
					// decode accepts, so run it first and keep the topology
					// result whatever the port decode says.
					portErr := decodePortNetDevices(raw, s)
					if err := topologyDecode(raw, s); err != nil {
						return err
					}
					if portErr != nil {
						s.portsFailed(portsNetDevs, CauseDecode, "decode: "+portErr.Error())
					}
					return nil
				}
				calls[i].ports = portsNetDevs
				shared = true
				break
			}
		}
		if !shared && due {
			calls = append(calls, call{
				inv:      ubus.Invocation{Object: "luci-rpc", Method: "getNetworkDevices"},
				decode:   decodePortNetDevices,
				optional: true,
				ports:    portsNetDevs,
			})
		}
	}
	if target.SwconfigPorts && due {
		p.mu.Lock()
		names := append([]string(nil), p.swNames...)
		slow := p.swListAt.IsZero() || len(names) == 0 || p.c.now().Sub(p.swListAt) >= rediscoverInterval
		p.mu.Unlock()
		if slow {
			calls = append(calls,
				call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
					"command": "/sbin/swconfig", "params": []string{"list"},
				}}, decode: decodeSwconfigList, optional: true, ports: portsList},
				call{inv: ubus.Invocation{Object: "luci-rpc", Method: "getBoardJSON"},
					decode: decodeBoardSwitches, optional: true, ports: portsBoard},
			)
		}
		for _, name := range names {
			calls = append(calls, call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
				"command": "/sbin/swconfig", "params": []string{"dev", name, "show"},
			}}, decode: decodeSwconfigShow(name), optional: true, ports: portsShow + name})
		}
	}
	return calls
}

// settleSwitchPorts keeps the switch names a list read returned for the
// next polls. A switch list learned on this poll, with no show asked yet,
// brings the next read forward to the next poll instead of the next
// interval, so a newly adopted switch is not blank for five minutes.
func (p *poller) settleSwitchPorts(snap *Snapshot) {
	r := snap.SwitchPorts
	if r == nil || !r.ListPart.Asked {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.swListAt = snap.At
	if !r.ListPart.Answered {
		return
	}
	learned := len(p.swNames) == 0 && len(r.SwitchNames) > 0
	p.swNames = append([]string(nil), r.SwitchNames...)
	if learned && len(r.Switches) == 0 {
		p.portsAt = time.Time{}
	}
}

// maxPortSpeedMbps bounds a believable link speed (800GBASE is 800000).
const maxPortSpeedMbps = 1_000_000

func decodePortNetDevices(raw json.RawMessage, s *Snapshot) error {
	var rows map[string]struct {
		DevType string `json:"devtype"`
		Master  string `json:"master"`
		Parent  string `json:"parent"`
		Flags   *struct {
			Up *bool `json:"up"`
		} `json:"flags"`
		Link *struct {
			Carrier *bool `json:"carrier"`
			// Raw so a value of an unexpected type leaves the speed unknown
			// rather than failing the whole port list.
			Speed  json.RawMessage `json:"speed"`
			Duplex json.RawMessage `json:"duplex"`
		} `json:"link"`
		Stats *struct {
			RxBytes  *uint64 `json:"rx_bytes"`
			TxBytes  *uint64 `json:"tx_bytes"`
			RxErrors *uint64 `json:"rx_errors"`
			TxErrors *uint64 `json:"tx_errors"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	if rows == nil {
		return fmt.Errorf("getNetworkDevices answered null")
	}
	out := make([]PortNetDev, 0, len(rows))
	for name, row := range rows {
		if !validPortName(name) {
			return fmt.Errorf("invalid device name")
		}
		d := PortNetDev{Name: name, DevType: row.DevType}
		// The kernel never names an interface with a colon (dev_valid_name); getifaddrs' IPv4 alias labels
		// ("eth0:1") do. Such a row is no DSA port, which also keeps DSA keys apart from swconfig's "switch0:1".
		if d.DevType == "dsa" && strings.Contains(name, ":") {
			d.DevType = ""
		}
		if validPortName(row.Master) {
			d.Master = row.Master
		}
		if validPortName(row.Parent) {
			d.Parent = row.Parent
		}
		if row.Flags != nil {
			d.AdminUp = row.Flags.Up
		}
		if row.Link != nil {
			d.Carrier = row.Link.Carrier
			var speed int64
			if json.Unmarshal(row.Link.Speed, &speed) == nil && speed > 0 && speed <= maxPortSpeedMbps {
				v := int(speed)
				d.SpeedMbps = &v
			}
			var duplex string
			if json.Unmarshal(row.Link.Duplex, &duplex) == nil && (duplex == "full" || duplex == "half") {
				d.Duplex = duplex
			}
		}
		if row.Stats != nil {
			d.RxBytes, d.TxBytes = row.Stats.RxBytes, row.Stats.TxBytes
			d.RxErrors, d.TxErrors = row.Stats.RxErrors, row.Stats.TxErrors
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if s.SwitchPorts == nil {
		s.SwitchPorts = &SwitchPortsRead{}
	}
	s.SwitchPorts.NetDevs = out
	return nil
}

func decodeSwconfigList(raw json.RawMessage, s *Snapshot) error {
	exec, err := topology.DecodeExecOutput(raw)
	if err != nil {
		return err
	}
	names, err := ParseSwconfigList(exec.Stdout)
	if err != nil {
		return err
	}
	// The device was probed as having a swconfig switch. swconfig exits 0
	// with no output when its netlink setup fails (cli.c:271-273, swlib.c:815), so an empty
	// list is no evidence the switch is gone.
	if len(names) == 0 {
		return errors.New("swconfig list returned no switch")
	}
	if s.SwitchPorts == nil {
		s.SwitchPorts = &SwitchPortsRead{}
	}
	s.SwitchPorts.SwitchNames = names
	return nil
}

func decodeSwconfigShow(name string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		exec, err := topology.DecodeExecOutput(raw)
		if err != nil {
			return err
		}
		ports, err := ParseSwconfigShow(exec.Stdout)
		if err != nil {
			return err
		}
		if s.SwitchPorts == nil {
			s.SwitchPorts = &SwitchPortsRead{}
		}
		s.SwitchPorts.part(portsShow + name) // creates the entry
		for i := range s.SwitchPorts.Switches {
			if s.SwitchPorts.Switches[i].Name == name {
				s.SwitchPorts.Switches[i].Ports = ports
			}
		}
		return nil
	}
}

func decodeBoardSwitches(raw json.RawMessage, s *Snapshot) error {
	board, err := ParseBoardSwitches(raw)
	if err != nil {
		return err
	}
	if s.SwitchPorts == nil {
		s.SwitchPorts = &SwitchPortsRead{}
	}
	s.SwitchPorts.Board = board
	return nil
}

var (
	swconfigFound    = regexp.MustCompile(`^Found: (\S+) - .*$`)
	swconfigPortHead = regexp.MustCompile(`^Port ([0-9]{1,4}):$`)
	swconfigVLANHead = regexp.MustCompile(`^VLAN [0-9]{1,5}:$`)
	// cli.c print_attr_val, SWITCH_TYPE_LINK: "port:%d link:up speed:%s %s-duplex %s%s%s%s%s" (speed_str: 10baseT,
	// 100baseT, 1000baseT or unknown; then txflow, rxflow, eee100, eee1000, each with a trailing space, and auto) or
	// "port:%d link:down". Anything else in that attribute is not a link state.
	swconfigLinkUp = regexp.MustCompile(`^port:([0-9]{1,4}) link:up speed:(10baseT|100baseT|1000baseT|unknown) ` +
		`(full|half)-duplex( txflow)?( rxflow)?( eee100)?( eee1000)?( auto)? ?$`)
	swconfigLinkDown = regexp.MustCompile(`^port:([0-9]{1,4}) link:down$`)
	// ip17xx's own "link" attribute is an integer speed setting (ip17xx.c:1232), replacing the kernel's.
	swconfigLinkInt = regexp.MustCompile(`^-?[0-9]+$`)
	// ip17xx.c ip17xx_get_port_status (1085-1120): "up, 100 Mbps, cpu port"; or "up, %d Mbps, %s duplex" (10 or
	// 100) or "down", then ", auto-negotiate" (" (in progress)") or ", fixed speed (%d)".
	// Groups: 1 speed and 2 duplex of a linked user port, 3 "down".
	ip17xxStatus = regexp.MustCompile(`^(?:up, 100 Mbps, cpu port|(?:up, (10|100) Mbps, (full|half) duplex|(down))` +
		`(?:, auto-negotiate(?: \(in progress\))?|, fixed speed \((?:10|100)\)))$`)
	swconfigNameRunes = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
)

// ParseSwconfigList reads `swconfig list`. An empty output parses to no
// names; decodeSwconfigList decides what that means.
func ParseSwconfigList(out []byte) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := swconfigFound.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("line %d: not a swconfig list line", n)
		}
		if !swconfigNameRunes.MatchString(m[1]) {
			return nil, fmt.Errorf("line %d: invalid switch name", n)
		}
		if !seen[m[1]] {
			seen[m[1]] = true
			names = append(names, m[1])
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

// ParseSwconfigShow reads `swconfig dev <dev> show` into one entry per port,
// in port order. The link attribute is interpreted when it has the kernel's
// link shape; otherwise the ip17xx driver's "status" attribute is. Anything
// else is unknown, not guessed; see the package comment.
func ParseSwconfigShow(out []byte) ([]SwconfigPort, error) {
	var ports []SwconfigPort
	seen := map[int]bool{}
	global, vlans := false, false
	var current *SwconfigPort
	hasLink := false
	linkIsInt := false // the port's "link" is ip17xx's integer speed setting, not a link state
	var status string  // the port's "status" attribute, when it has one
	flush := func() {
		if current == nil {
			return
		}
		// The ip17xx "status" attribute is read only where that driver's shape is established: its integer "link"
		// beside it, or no "link" at all. It never overrides a stock link line, malformed or not.
		if status != "" && (!hasLink || linkIsInt) {
			if l, speed, duplex := ip17xxStatusLink(status); l != "" {
				current.Link, current.Note, current.SpeedMbps, current.Duplex = l, "", speed, duplex
				current.FixedCPU = status == "up, 100 Mbps, cpu port"
			}
		}
		if !hasLink && current.Link == "" {
			current.Link = LinkUnknown
			current.Note = "This switch didn't report whether this port has a link."
		}
		ports = append(ports, *current)
		current = nil
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case line == "Global attributes:":
			if global {
				return nil, fmt.Errorf("line %d: second global section", n)
			}
			flush()
			global = true
			continue
		case swconfigVLANHead.MatchString(line):
			flush()
			vlans = true
			continue
		}
		if m := swconfigPortHead.FindStringSubmatch(line); m != nil {
			if !global {
				return nil, fmt.Errorf("line %d: port before the global section", n)
			}
			// cli.c show_attrs prints every port before the first VLAN.
			if vlans {
				return nil, fmt.Errorf("line %d: port after the VLAN sections", n)
			}
			flush()
			num, _ := strconv.Atoi(m[1])
			if seen[num] {
				return nil, fmt.Errorf("line %d: port %d listed twice", n, num)
			}
			seen[num] = true
			current = &SwconfigPort{Num: num}
			hasLink, linkIsInt, status = false, false, ""
			continue
		}
		if current == nil {
			continue
		}
		if v, ok := strings.CutPrefix(line, "\tstatus: "); ok {
			status = strings.TrimSpace(v)
			continue
		}
		if !strings.HasPrefix(line, "\tlink: ") {
			continue
		}
		if hasLink {
			return nil, fmt.Errorf("line %d: port %d has two link lines", n, current.Num)
		}
		hasLink = true
		value := strings.TrimPrefix(line, "\tlink: ")
		linkIsInt = swconfigLinkInt.MatchString(strings.TrimSpace(value))
		current.Link, current.Note, current.SpeedMbps, current.Duplex = swconfigLink(current.Num, value)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !global {
		return nil, fmt.Errorf("swconfig show output has no global section")
	}
	flush()
	sort.Slice(ports, func(i, j int) bool { return ports[i].Num < ports[j].Num })
	return ports, nil
}

// swconfigLink reads one link attribute: the state, why it is unknown, and
// beside link:up the speed and duplex cli.c printed. speed_str prints
// "unknown" for every speed but 10, 100 and 1000, and the kernel zeroes the
// link before the driver fills it (swconfig.c swconfig_get_link), so a driver
// that leaves the speed unset prints "unknown" too; both stay nil. The duplex
// word is the driver's duplex flag, which every pinned get_port_link sets from
// the switch's status register whenever it reports a link.
func swconfigLink(num int, value string) (string, string, *int, string) {
	value = strings.TrimRight(value, "\r\n")
	if strings.TrimSpace(value) == "???" {
		return LinkUnknown, "the switch driver did not answer for this port's link", nil, ""
	}
	if m := swconfigLinkUp.FindStringSubmatch(value); m != nil {
		if got, _ := strconv.Atoi(m[1]); got != num {
			return LinkUnknown, "the link line names a different port", nil, ""
		}
		var speed *int
		switch m[2] {
		case "10baseT", "100baseT", "1000baseT":
			v, _ := strconv.Atoi(strings.TrimSuffix(m[2], "baseT"))
			speed = &v
		}
		return LinkUp, "", speed, m[3]
	}
	if m := swconfigLinkDown.FindStringSubmatch(value); m != nil {
		if got, _ := strconv.Atoi(m[1]); got != num {
			return LinkUnknown, "the link line names a different port", nil, ""
		}
		return LinkDown, "", nil, ""
	}
	return LinkUnknown, "this switch driver's \"link\" attribute is not a link state", nil, ""
}

// ip17xxStatusLink reads the ip17xx "status" string: the state ("" when it is
// not in that driver's form, "???" included, the CLI's mark for a failed get)
// and, for a linked user port, the speed and duplex read from the PHY
// (ip17xx.c:1104-1107). The CPU port's "up, 100 Mbps, cpu port" is a fixed
// string, not a reading, so it gives no speed.
func ip17xxStatusLink(v string) (string, *int, string) {
	m := ip17xxStatus.FindStringSubmatch(v)
	switch {
	case m == nil:
		return "", nil, ""
	case m[3] != "":
		return LinkDown, nil, ""
	case m[1] == "":
		return LinkUp, nil, ""
	}
	speed, _ := strconv.Atoi(m[1])
	return LinkUp, &speed, m[2]
}

// ParseBoardSwitches reads board.json's switch section from a getBoardJSON
// reply. A board without one answers with an empty map.
func ParseBoardSwitches(raw []byte) (map[string][]BoardSwitchPort, error) {
	var board struct {
		Switch map[string]struct {
			Ports []struct {
				Num    *int   `json:"num"`
				Device string `json:"device"`
				Role   string `json:"role"`
				Index  *int   `json:"index"`
			} `json:"ports"`
		} `json:"switch"`
	}
	if err := json.Unmarshal(raw, &board); err != nil {
		return nil, err
	}
	out := make(map[string][]BoardSwitchPort, len(board.Switch))
	for name, sw := range board.Switch {
		if !swconfigNameRunes.MatchString(name) {
			return nil, fmt.Errorf("invalid switch name in board.json")
		}
		seen := map[int]bool{}
		rows := make([]BoardSwitchPort, 0, len(sw.Ports))
		for _, p := range sw.Ports {
			if p.Num == nil || *p.Num < 0 || *p.Num > 9999 {
				return nil, fmt.Errorf("switch %s: port without a valid number", name)
			}
			if seen[*p.Num] {
				return nil, fmt.Errorf("switch %s: port %d listed twice", name, *p.Num)
			}
			seen[*p.Num] = true
			row := BoardSwitchPort{Num: *p.Num, CPU: p.Device != ""}
			if p.Device != "" && validPortName(p.Device) {
				row.Device = p.Device
			}
			if p.Role != "" {
				if !boardRole.MatchString(p.Role) {
					return nil, fmt.Errorf("switch %s: invalid role", name)
				}
				row.Role = p.Role
			}
			if p.Index != nil && *p.Index >= 0 && *p.Index <= 9999 {
				v := *p.Index
				row.Index = &v
			}
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Num < rows[j].Num })
		out[name] = rows
	}
	return out, nil
}

var (
	boardRole     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}$`)
	portNameRunes = regexp.MustCompile(`^[A-Za-z0-9_.@:-]{1,15}$`)
)

// validPortName bounds a Linux interface name (IFNAMSIZ 16 with the NUL).
// It also accepts getifaddrs' alias labels ("eth0:1"), which some reads print.
func validPortName(name string) bool { return portNameRunes.MatchString(name) }

// validKernelName is validPortName less what the kernel's dev_valid_name
// refuses: a colon, "." and "..". Bridge members are kernel interfaces, so
// an alias label among them is not netifd's form.
func validKernelName(name string) bool {
	return validPortName(name) && !strings.Contains(name, ":") && name != "." && name != ".."
}
