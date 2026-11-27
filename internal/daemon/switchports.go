package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// Switch ports (Phase 28a, D17), read-only. The polls carry the port reads
// (collector/switchports.go); this keeps the last of each piece and composes,
// per port, a link state that is either what the router said or "unknown"
// with the reason. Nothing is guessed: a port whose last read failed, or
// whose read is too old, is unknown, never assumed up or down.

// portsStaleAfter is how old a port read may be before its value is no
// longer shown (the port history uses the same limit).
const portsStaleAfter = collector.SwitchPortsStaleAfter

// stpStaleAfter is the same rule for spanning-tree state, read on the slower
// topology cycle.
const stpStaleAfter = 2*collector.TopologyInterval + collector.DefaultMaxInterval

type heldSwitch struct {
	ports []collector.SwconfigPort // last answered show; kept across failures to list the ports
	part  collector.PortsPart      // last attempt
	at    time.Time                // last attempt
	okAt  time.Time                // last answered show
}

type heldPorts struct {
	netdevs     []collector.PortNetDev // last answered getNetworkDevices
	netdevsPart collector.PortsPart
	netdevsAt   time.Time // last attempt
	netdevsOKAt time.Time

	names    []string // last answered `swconfig list`
	listPart collector.PortsPart
	switches map[string]*heldSwitch
	board    map[string][]collector.BoardSwitchPort // nil until board.json answered

	// status is the last network.device status reply: netifd's own devices,
	// read on every poll, so it freshens the link of the ports it carries.
	status   map[string]collector.Interface
	statusAt time.Time

	// pollOKAt and pollFailedAt are the last poll that answered and the last
	// that failed as a whole (unreachable, login refused). A poll failure
	// newer than every answer makes each held port state unknown: the router
	// is not answering now, whatever it said before.
	pollOKAt     time.Time
	pollFailedAt time.Time
	pollCause    collector.DegradationCause

	// stp is each bridge port's spanning-tree state from the last topology
	// cycle that read `brctl showstp`, by interface name; stpAt is that cycle.
	// A port the switch blocks usually has no learned MAC, so no topology
	// edge carries its state; this does.
	stp   map[string]string
	stpAt time.Time

	// runningAt is, per interface, the last network.device status that
	// reported carrier: it retires an older "switched off" flag.
	runningAt map[string]time.Time
}

type portsStore struct {
	mu   sync.Mutex
	byID map[int64]*heldPorts
}

// put keeps a poll's port reads. A device gets an entry with its first port
// read; network.device status is kept only for devices that have one. A poll
// that failed as a whole is kept as a failed attempt of every port read, so
// only a later read of that same source, not any later successful poll,
// brings a port's state back.
func (m *portsStore) put(s collector.Snapshot) {
	if !s.OK() {
		if errors.Is(s.Err, context.Canceled) {
			return // the controller stopping, not the router failing
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if h := m.byID[s.DeviceID]; h != nil {
			h.pollFailedAt, h.pollCause = s.At, collector.CauseTransport
			if errors.Is(s.Err, collector.ErrNotAsked) {
				h.pollCause = collector.CauseUnknown
			}
			failed := collector.PortsPart{Asked: true, Cause: h.pollCause, Err: "the poll failed"}
			if !h.netdevsAt.IsZero() {
				h.netdevsPart, h.netdevsAt = failed, s.At
			}
			for _, hs := range h.switches {
				hs.part, hs.at = failed, s.At
			}
			h.status = nil
		}
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[s.DeviceID]
	if h == nil {
		if s.SwitchPorts == nil {
			return
		}
		if m.byID == nil {
			m.byID = map[int64]*heldPorts{}
		}
		h = &heldPorts{switches: map[string]*heldSwitch{}}
		m.byID[s.DeviceID] = h
	}
	h.pollOKAt = s.At
	// network.device status is asked on every poll; one that did not answer
	// this time says nothing current, so its old carriers are dropped.
	if s.NetDevsFresh {
		h.status, h.statusAt = maps.Clone(s.Interfaces), s.At
		for name, st := range s.Interfaces {
			if st.CarrierKnown && st.Carrier {
				if h.runningAt == nil {
					h.runningAt = map[string]time.Time{}
				}
				h.runningAt[name] = s.At
			}
		}
	} else {
		h.status = nil
	}
	if s.Topology.Cycle {
		// Every topology cycle replaces the spanning-tree states: a bridge
		// whose `brctl showstp` failed, or that is gone, has none now.
		stp := map[string]string{}
		for _, b := range s.Topology.Bridges {
			if b.STP == nil {
				continue
			}
			for _, port := range b.STP.Ports {
				stp[port.Name] = port.State
			}
		}
		h.stp, h.stpAt = stp, s.At
	}
	r := s.SwitchPorts
	if r == nil {
		return
	}
	if r.NetDevsPart.Asked {
		h.netdevsPart, h.netdevsAt = r.NetDevsPart, s.At
		if r.NetDevsPart.Answered {
			h.netdevs, h.netdevsOKAt = r.NetDevs, s.At
		}
	}
	if r.ListPart.Asked {
		h.listPart = r.ListPart
		if r.ListPart.Answered {
			h.names = r.SwitchNames
			for name := range h.switches {
				if !slices.Contains(h.names, name) {
					delete(h.switches, name)
				}
			}
		}
	}
	if r.BoardPart.Asked && r.BoardPart.Answered {
		h.board = r.Board
	}
	for _, sw := range r.Switches {
		if !sw.Part.Asked {
			continue
		}
		// A list answered in this same poll is the membership: a show of a
		// switch it no longer names does not bring that switch back.
		if r.ListPart.Answered && !slices.Contains(h.names, sw.Name) {
			continue
		}
		hs := h.switches[sw.Name]
		if hs == nil {
			hs = &heldSwitch{}
			h.switches[sw.Name] = hs
		}
		hs.part, hs.at = sw.Part, s.At
		if sw.Part.Answered {
			hs.ports, hs.okAt = sw.Ports, s.At
		}
	}
}

// snapshot copies a device's held reads so the report is built unlocked.
// put replaces status, stp, board and the slices whole, so sharing those is
// safe; runningAt and switches are written in place, so they are copied.
func (m *portsStore) get(deviceID int64) (heldPorts, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.byID[deviceID]
	if h == nil {
		return heldPorts{}, false
	}
	out := *h
	out.runningAt = maps.Clone(h.runningAt)
	out.switches = make(map[string]*heldSwitch, len(h.switches))
	for k, v := range h.switches {
		c := *v
		out.switches[k] = &c
	}
	return out, true
}

func (m *portsStore) forget(deviceID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, deviceID)
}

// SwitchPortsReport is one device's ports. Reads nothing from any device.
func (d *Daemon) SwitchPortsReport(ctx context.Context, deviceID int64) (*api.SwitchPortsResult, error) {
	dev, err := d.Store.DeviceByID(ctx, deviceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, api.ErrNoSuchDevice
	}
	if err != nil {
		return nil, err
	}
	out := &api.SwitchPortsResult{
		DeviceID: dev.ID, DeviceName: dev.Name, DeviceMAC: dev.MAC, Paused: dev.Paused(),
		IntervalSeconds:   int(collector.SwitchPortsInterval / time.Second),
		StaleAfterSeconds: int(portsStaleAfter / time.Second),
	}
	switch {
	case !dev.Adopted():
		out.State, out.Reason = "unknown", "This device is not adopted, so the controller does not read it."
		return out, nil
	case !deviceFunctions(dev).Switches():
		out.State = "no_switch_function"
		out.Reason = "This device is not given the switch function, so the controller does not read its ports."
		return out, nil
	}
	caps, err := deviceCaps(dev)
	if err != nil {
		out.State, out.Reason = "unknown", "The stored capability record cannot be read: "+err.Error()
		return out, nil
	}
	switch caps.SwitchPortSource() {
	case "":
		out.State = "no_switch"
		out.Reason = "When this device was last probed it had neither DSA switch ports nor a swconfig switch."
		return out, nil
	case capability.SwitchPortsUnknown:
		if caps.State(capability.FeatSwitchPorts) == capability.NotObservable {
			out.State = "access_needed"
			out.Reason = "This router's controller access refused the reads that find a switch, so the controller " +
				"cannot tell whether it has one. Use \"Review or refresh controller access payload\" on the " +
				"device's Manage tab, then re-probe."
		} else {
			out.State = "unknown"
			out.Reason = "The controller has not checked this device for a switch: it was last probed before the " +
				"check existed, or the check failed. Re-probing the device checks."
		}
		return out, nil
	case capability.SwitchPortsDSA:
		out.Kind = capability.SwitchPortsDSA
	default:
		out.Kind = capability.SwitchPortsSwconfig
	}
	h, ok := d.ports.get(dev.ID)
	now := time.Now()
	if !ok {
		if dev.Paused() {
			out.State, out.Reason = "paused", "Polling of this device is paused, so its ports have not been read."
		} else {
			out.State = "waiting"
			out.Reason = fmt.Sprintf("Not read yet. The controller reads a switch's ports every %d minutes.",
				int(collector.SwitchPortsInterval/time.Minute))
		}
		return out, nil
	}
	var newest time.Time
	if out.Kind == capability.SwitchPortsDSA {
		out.Ports, newest = dsaPorts(h, now)
		out.VLANsRead, out.BridgeVLANs = bridgeVLANs(h, now)
	} else {
		out.Ports, newest = swconfigPorts(h, now)
	}
	if !newest.IsZero() {
		at := newest.Unix()
		out.ReadAt = &at
	}
	sortPorts(out.Ports)
	summarisePorts(out, h, newest, now)
	if dev.Paused() {
		out.Reason += " Polling of this device is paused, so this is the last reading taken."
	}
	return out, nil
}

// dsaPorts lists the DSA user ports of the last answered getNetworkDevices.
//
// Link comes from netifd's network.device status when that reply carries the
// port's carrier and is at least as new as the last getNetworkDevices attempt
// (so a cached netifd reply never hides a later failed read); otherwise from
// getNetworkDevices. The port list itself comes only from getNetworkDevices,
// so once that is older than the staleness limit no port is shown as known,
// whatever netifd says about a name. Admin-down is getNetworkDevices' IFF_UP
// flag, which only that read gives; once netifd has since reported the port
// running, the old flag is retired and the port is unknown until the next
// full read rather than "disabled" again.
//
// LuCI writes carrier=false when the sysfs read fails (luci.c, readstr of
// /sys/class/net/<dev>/carrier), and the kernel fails that read only for an
// interface that is not running (net-sysfs.c carrier_show, -EINVAL). So a
// LuCI false is "no link" only beside IFF_UP=true; without the flag it is
// unknown.
func dsaPorts(h heldPorts, now time.Time) ([]api.SwitchPort, time.Time) {
	var out []api.SwitchPort
	newest := h.netdevsOKAt
	netdevsFailed := h.netdevsAt.After(h.netdevsOKAt)
	for _, nd := range h.netdevs {
		if nd.DevType != "dsa" {
			continue
		}
		p := api.SwitchPort{Key: nd.Name, Name: nd.Name, Interface: nd.Name, Bridge: nd.Master,
			WAN: nd.Name == "wan", RxBytes: nd.RxBytes, TxBytes: nd.TxBytes}
		at, carrier, fromStatus := h.netdevsOKAt, nd.Carrier, false
		// netifd counts only when strictly newer than the last getNetworkDevices attempt (the same batch gives both
		// one timestamp, and then LuCI's word stands) and only while that attempt answered: after a failed inventory
		// read a status-only poll must not bring a name back before LuCI lists it again.
		if st, ok := h.status[nd.Name]; ok && st.CarrierKnown && !netdevsFailed && h.statusAt.After(h.netdevsAt) {
			c := st.Carrier
			carrier, at, fromStatus = &c, h.statusAt, true
			p.RxBytes, p.TxBytes = nil, nil
			if st.Stats.RxBytesKnown {
				v := uint64(st.Stats.RxBytes)
				p.RxBytes = &v
			}
			if st.Stats.TxBytesKnown {
				v := uint64(st.Stats.TxBytes)
				p.TxBytes = &v
			}
			if at.After(newest) {
				newest = at
			}
		}
		flaggedOff := nd.AdminUp != nil && !*nd.AdminUp
		retired := flaggedOff && h.runningAt[nd.Name].After(h.netdevsOKAt)
		switch {
		case h.pollFailed():
			p.Link, p.LinkReason = collector.LinkUnknown, h.pollFailure()
		case now.Sub(h.netdevsOKAt) > portsStaleAfter:
			p.Link = collector.LinkUnknown
			p.LinkReason = "The router's port list was last read " + agoText(now.Sub(h.netdevsOKAt)) +
				" ago; it has not answered a port read since."
		case !fromStatus && netdevsFailed:
			p.Link = collector.LinkUnknown
			p.LinkReason = "The last read of this port failed: " + portsFailure(h.netdevsPart) + "."
		case fromStatus && *carrier:
			p.Link = collector.LinkUp
		case retired:
			p.Link = collector.LinkUnknown
			p.LinkReason = "It was switched off at the last full read and has had a link since, so whether it is " +
				"switched off now is not known until the next full read."
		case flaggedOff:
			p.Link = collector.LinkDisabled
		case carrier == nil:
			p.Link = collector.LinkUnknown
			p.LinkReason = "The router listed this port without its link state."
		case *carrier:
			p.Link = collector.LinkUp
		case !fromStatus && nd.AdminUp == nil:
			p.Link = collector.LinkUnknown
			p.LinkReason = "The router listed this port as having no link but did not say whether it is switched " +
				"on, and a port that is switched off reads the same."
		default:
			p.Link = collector.LinkDown
		}
		if p.Link == collector.LinkUnknown {
			p.RxBytes, p.TxBytes = nil, nil
		} else {
			if p.Link == collector.LinkUp {
				if fromStatus {
					st := h.status[nd.Name]
					setSpeed(&p, st.SpeedMbps, netifdDuplex(st), "netifd")
				} else {
					setSpeed(&p, nd.SpeedMbps, nd.Duplex, "luci")
				}
			}
			// The port list bounds every DSA state: past its limit the port is unknown whatever netifd says.
			p.FreshForSeconds = freshFor(h.netdevsOKAt, now)
			if st := h.stp[nd.Name]; st != "" && now.Sub(h.stpAt) <= stpStaleAfter {
				p.STPState = st
			}
		}
		out = append(out, p)
	}
	return out, newest
}

// bridgeVLANs names each bridge the last getNetworkDevices read showed an
// 802.1q device on: a "vlan" device whose master is the bridge, or whose
// parent (the name before the last dot) is the bridge or one of its ports.
// read is false when that read is missing, stale or failed since. VLAN
// filtering inside the bridge makes no device, so it is not seen here.
func bridgeVLANs(h heldPorts, now time.Time) (read bool, bridges map[string]bool) {
	if h.netdevsOKAt.IsZero() || h.netdevsAt.After(h.netdevsOKAt) || now.Sub(h.netdevsOKAt) > portsStaleAfter {
		return false, nil
	}
	master := map[string]string{}
	for _, nd := range h.netdevs {
		master[nd.Name] = nd.Master
	}
	bridges = map[string]bool{}
	for _, nd := range h.netdevs {
		if nd.DevType != "vlan" {
			continue
		}
		if nd.Master != "" {
			bridges[nd.Master] = true
		}
		if dot := strings.LastIndexByte(nd.Name, '.'); dot > 0 {
			parent := nd.Name[:dot]
			bridges[parent] = true
			if m := master[parent]; m != "" {
				bridges[m] = true
			}
		}
	}
	return true, bridges
}

// freshFor is how long a state read at okAt stays within portsStaleAfter, as
// seen at now (at least 0).
func freshFor(okAt, now time.Time) *int64 {
	left := int64((portsStaleAfter - now.Sub(okAt)) / time.Second)
	if left < 0 {
		left = 0
	}
	return &left
}

// netifdDuplex is the duplex beside a netifd speed. netifd prints 'H' for
// half and 'F' for everything else, unknown included (system-linux.c
// system_if_dump_info), so 'F' is not a reading of full, and an older
// getNetworkDevices "full" is not carried forward over it: the link may have
// dropped and come back half since.
func netifdDuplex(st collector.Interface) string {
	if st.SpeedMbps != nil && st.DuplexHalf {
		return "half"
	}
	return ""
}

// setSpeed fills an up port's speed and duplex from the reading behind its
// link, and says which of the two that reading lacked.
func setSpeed(p *api.SwitchPort, speed *int, duplex, source string) {
	p.SpeedMbps = speed
	if duplex != "" {
		d := duplex
		p.Duplex = &d
	}
	switch {
	case speed == nil && source == "swconfig":
		p.SpeedReason = "swconfig printed no speed for this link: it names only 10, 100 and 1000 Mb/s, and some " +
			"switch drivers give none."
	case speed == nil:
		p.SpeedReason = "The router reported a link but not its speed."
	case duplex == "" && source == "netifd":
		p.SpeedReason = "netifd gave the speed, but its duplex mark does not tell full from not known."
	case duplex == "":
		p.SpeedReason = "The router reported the link's speed but not its duplex."
	}
}

// pollFailed is true while the last poll failed as a whole and none has
// answered since.
func (h heldPorts) pollFailed() bool { return h.pollFailedAt.After(h.pollOKAt) }

func (h heldPorts) pollFailure() string {
	if h.pollCause == collector.CauseUnknown {
		return "The last poll of this router failed before the router was asked, so no port state is current."
	}
	return "The router did not answer the last poll, so no port state is current."
}

// swconfigPorts lists each switch's ports. board.json names them and marks
// the CPU port, which is internal and not drawn; without board.json every
// port the show listed is drawn under its number.
func swconfigPorts(h heldPorts, now time.Time) ([]api.SwitchPort, time.Time) {
	var out []api.SwitchPort
	var newest time.Time
	names := slices.Clone(h.names)
	for name := range h.switches {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		hs := h.switches[name]
		if hs == nil {
			hs = &heldSwitch{}
		}
		if hs.okAt.After(newest) {
			newest = hs.okAt
		}
		shown := map[int]collector.SwconfigPort{}
		for _, sp := range hs.ports {
			shown[sp.Num] = sp
		}
		type portDef struct {
			num   int
			label string
			wan   bool
		}
		var defs []portDef
		board, boardKnown := h.board[name]
		if boardKnown {
			for _, bp := range board {
				if bp.CPU {
					continue
				}
				defs = append(defs, portDef{num: bp.Num, label: boardLabel(bp), wan: bp.Role == "wan"})
			}
		} else {
			for _, sp := range hs.ports {
				defs = append(defs, portDef{num: sp.Num, label: "port " + strconv.Itoa(sp.Num)})
			}
		}
		failed := hs.at.After(hs.okAt)
		for _, def := range defs {
			num := def.num
			p := api.SwitchPort{Key: name + ":" + strconv.Itoa(num), Name: def.label, Switch: name, Number: &num,
				WAN: def.wan}
			sp, inShow := shown[num]
			switch {
			case hs.okAt.IsZero() && hs.at.IsZero():
				p.Link, p.LinkReason = collector.LinkUnknown, "This switch's ports have not been read yet."
			case hs.okAt.IsZero() || failed:
				p.Link = collector.LinkUnknown
				p.LinkReason = "The last read of this switch failed: " + portsFailure(hs.part) + "."
			case h.pollFailed():
				p.Link, p.LinkReason = collector.LinkUnknown, h.pollFailure()
			case now.Sub(hs.okAt) > portsStaleAfter:
				p.Link = collector.LinkUnknown
				p.LinkReason = "Last read " + agoText(now.Sub(hs.okAt)) + " ago; the router has not answered a port read since."
			case !inShow:
				p.Link = collector.LinkUnknown
				p.LinkReason = "board.json lists this port but swconfig did not show it."
			default:
				p.Link, p.LinkReason = sp.Link, sp.Note
				if p.Link != collector.LinkUnknown {
					p.FreshForSeconds = freshFor(hs.okAt, now)
				}
				if p.Link == collector.LinkUp {
					setSpeed(&p, sp.SpeedMbps, sp.Duplex, "swconfig")
				}
			}
			out = append(out, p)
		}
	}
	return out, newest
}

// boardLabel is the label board.json gives a port: its role and index
// ("lan4"), the role alone when there is no index, or its number when it has
// no role. A WAN port is labelled "wan" even when board.json gives it an index
// ("4:wan:5" in 02_network): the drawing marks it WAN, and "wan5" reads as a
// fifth WAN port.
func boardLabel(bp collector.BoardSwitchPort) string {
	switch {
	case bp.Role == "wan":
		return "wan"
	case bp.Role != "" && bp.Index != nil:
		return bp.Role + strconv.Itoa(*bp.Index)
	case bp.Role != "":
		return bp.Role
	}
	return "port " + strconv.Itoa(bp.Num)
}

func summarisePorts(out *api.SwitchPortsResult, h heldPorts, newest, now time.Time) {
	unknown := 0
	reasons := map[string]bool{}
	for _, p := range out.Ports {
		if p.Link == collector.LinkUnknown {
			unknown++
			reasons[p.LinkReason] = true
		}
	}
	stale := !newest.IsZero() && now.Sub(newest) > portsStaleAfter
	emptyDSA := len(out.Ports) == 0 && out.Kind == capability.SwitchPortsDSA && !h.netdevsOKAt.IsZero()
	switch {
	case h.pollFailed():
		out.State, out.Reason = "unreadable", h.pollFailure()
	case emptyDSA && h.netdevsAt.After(h.netdevsOKAt):
		out.State = "unreadable"
		out.Reason = "The last port read failed: " + portsFailure(h.netdevsPart) + "."
	case emptyDSA && stale:
		out.State = "stale"
		out.Reason = "The newest port read is " + agoText(now.Sub(newest)) + " old; the router has not answered a " +
			"port read since."
	case emptyDSA:
		out.State = "ok"
		out.Reason = "The router lists no DSA user ports now."
	case len(out.Ports) == 0:
		out.State = "unreadable"
		out.Reason = "No port read has answered yet: " + firstFailure(out.Kind, h) + "."
	case stale:
		out.State = "stale"
		out.Reason = "The newest port read is " + agoText(now.Sub(newest)) + " old; the router has not answered a " +
			"port read since, so no port's state is shown as known."
	case unknown == len(out.Ports) && len(reasons) == 1:
		// One cause for every port: say it once, up front.
		out.State = "unreadable"
		for r := range reasons {
			out.Reason = "No port's link state is known. " + r
		}
	case unknown == len(out.Ports):
		out.State = "unreadable"
		out.Reason = "No port's link state is known; each port says why."
	case unknown > 0:
		out.State = "partial"
		out.Reason = fmt.Sprintf("%d of %d ports have no known link state; each says why.", unknown, len(out.Ports))
	default:
		out.State = "ok"
		out.Reason = "Every port's link state was read."
	}
}

func firstFailure(kind string, h heldPorts) string {
	if kind == capability.SwitchPortsDSA {
		if h.netdevsAt.IsZero() {
			return "not asked yet"
		}
		return portsFailure(h.netdevsPart)
	}
	if h.listPart.Asked && !h.listPart.Answered {
		return "the switch list: " + portsFailure(h.listPart)
	}
	for _, name := range slices.Sorted(maps.Keys(h.switches)) {
		if hs := h.switches[name]; hs.at.After(hs.okAt) {
			return name + ": " + portsFailure(hs.part)
		}
	}
	if len(h.names) == 0 && h.listPart.Answered {
		return "swconfig lists no switch now"
	}
	return "not asked yet"
}

// portsFailure says why one read did not answer, in the controller's words.
func portsFailure(p collector.PortsPart) string {
	switch {
	case p.Cause == collector.CausePermission:
		return "access denied"
	case p.Cause == collector.CauseDecode:
		return "the reply was not in the expected form"
	case p.Cause == collector.CauseTransport:
		return "no answer in time"
	case p.Err != "":
		return "the router refused or failed it"
	}
	return "not asked"
}

func agoText(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "1 minute"
	case d < 2*time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " minutes"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " hours"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + " days"
}

// sortPorts is the default order: WAN first (design direction 4.7: "wan,
// lan1…"), then by name with runs of digits compared as numbers, so lan2
// comes before lan10.
func sortPorts(ports []api.SwitchPort) {
	slices.SortStableFunc(ports, func(a, b api.SwitchPort) int {
		if a.WAN != b.WAN {
			if a.WAN {
				return -1
			}
			return 1
		}
		if c := naturalCompare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
}

func naturalCompare(a, b string) int {
	for a != "" && b != "" {
		da, db := digitRun(a), digitRun(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) - len(nb)
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	return len(a) - len(b)
}

func digitRun(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}
