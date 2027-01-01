package integrations

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gosnmp/gosnmp"

	"github.com/aiden0rchad/oonfeewrt/internal/netguard"
)

// Bounds of one SNMP reading. A device with more interfaces than this is
// reported as over the limit, never as a partial list that looks complete.
const (
	MaxSNMPTargets     = 16
	MaxSNMPPorts       = 512
	snmpDefaultPort    = 161
	snmpRequestTimeout = 3 * time.Second
	snmpReadTimeout    = 45 * time.Second
	snmpMaxRepetitions = 20
	snmpIfSpeedMax     = 4294967295
)

// SNMPConfig is one read-only SNMP v2c target. It is encrypted as a whole;
// never return this type from an API: Community is a credential.
type SNMPConfig struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Community string `json:"community"`
}

func (c *SNMPConfig) Normalize() error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || utf8.RuneCountInString(c.Name) > 64 || !utf8.ValidString(c.Name) || strings.ContainsFunc(c.Name, unicode.IsControl) {
		return errors.New("the name must be 1 to 64 printable characters")
	}
	host := strings.ToLower(strings.TrimSpace(c.Host))
	if address, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if !netguard.Allowed(address) {
			return errors.New("loopback, link-local, cloud-metadata, shared-address, and multicast targets are not allowed")
		}
		host = address.Unmap().String()
	} else if !netguard.ValidHostname(host) {
		return errors.New("the host must be an IP address or a DNS name, without a scheme, port, or path")
	}
	c.Host = host
	if c.Port == 0 {
		c.Port = snmpDefaultPort
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("the port must be between 1 and 65535")
	}
	if c.Community == "" || len(c.Community) > 255 || strings.ContainsFunc(c.Community, func(r rune) bool { return r < 33 || r > 126 }) {
		return errors.New("the community must be 1 to 255 printable ASCII characters without spaces")
	}
	return nil
}

// SNMPPort is one interface. Nil is "the device did not say", never zero.
type SNMPPort struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
	// Physical is an Ethernet port (ifType 6), as opposed to a bridge, VLAN,
	// tunnel or loopback.
	Physical bool   `json:"physical"`
	Admin    string `json:"admin"`
	Oper     string `json:"oper"`
	// SpeedMbps is the negotiated speed, only while the port is up and only
	// when the device gives one that can be trusted (snmpSpeed).
	SpeedMbps *float64 `json:"speed_mbps"`
	Duplex    string   `json:"duplex,omitempty"`
	RxBps     *float64 `json:"rx_bps"`
	TxBps     *float64 `json:"tx_bps"`
	RxErrors  *uint64  `json:"rx_errors"`
	TxErrors  *uint64  `json:"tx_errors"`
	PoE       *SNMPPoE `json:"poe,omitempty"`

	rxOctets, txOctets *uint64
}

// SNMPPoE is RFC 3621's per-port state. The standard table has no per-port
// power draw.
type SNMPPoE struct {
	Enabled *bool  `json:"enabled"`
	State   string `json:"state"`
	Class   *int   `json:"class"`
}

// SNMPReading is one complete read. Rates need two readings, so they are nil
// in the first.
type SNMPReading struct {
	ReadAt      int64      `json:"read_at"`
	SysName     string     `json:"sys_name"`
	SysDescr    string     `json:"sys_descr"`
	UptimeS     *int64     `json:"uptime_s"`
	CPUPercent  *float64   `json:"cpu_percent"`
	MemoryUsed  *int64     `json:"memory_used_bytes"`
	MemoryTotal *int64     `json:"memory_total_bytes"`
	PoEBudgetW  *int64     `json:"poe_budget_w"`
	PoEUsedW    *int64     `json:"poe_used_w"`
	Ports       []SNMPPort `json:"ports"`
	Notes       []string   `json:"notes"`

	taken time.Time
}

// snmpSession is the part of a gosnmp connection the reader uses. There is no
// Set in it: the reader cannot write to a device.
type snmpSession interface {
	Get(oids []string) (*gosnmp.SnmpPacket, error)
	BulkWalk(root string, fn gosnmp.WalkFunc) error
}

// SNMPReader reads one target with GET, GETNEXT and GETBULK only.
type SNMPReader struct {
	// resolve turns host:port into the address to send to. Tests replace it;
	// the default resolves the host once and checks every answer, and the
	// library is given the checked address, never the name.
	resolve func(ctx context.Context, address string) (netip.AddrPort, error)
	now     func() time.Time
}

func NewSNMPReader() *SNMPReader {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &SNMPReader{now: time.Now, resolve: func(ctx context.Context, address string) (netip.AddrPort, error) {
		// Opening a UDP socket sends nothing; it only picks an address this
		// host has a route to.
		conn, err := netguard.Dial(ctx, address, net.DefaultResolver.LookupIPAddr, func(ctx context.Context, _, checked string) (net.Conn, error) {
			return dialer.DialContext(ctx, "udp", checked)
		})
		if err != nil {
			return netip.AddrPort{}, err
		}
		defer conn.Close()
		return netip.ParseAddrPort(conn.RemoteAddr().String())
	}}
}

// ErrSNMPNoAnswer covers a wrong address, a wrong community, SNMP turned off
// and a device that limits who may ask: SNMP v2c answers none of them, so
// they cannot be told apart.
var ErrSNMPNoAnswer = errors.New("no SNMP answer: check the address, that SNMP v2c is on, the community, and that the device accepts requests from this controller")

var errSNMPTooMany = errors.New("over the limit")

const (
	oidSysDescr  = ".1.3.6.1.2.1.1.1.0"
	oidSysObject = ".1.3.6.1.2.1.1.2.0"
	oidSysUpTime = ".1.3.6.1.2.1.1.3.0"
	oidSysName   = ".1.3.6.1.2.1.1.5.0"

	oidIfDescr       = ".1.3.6.1.2.1.2.2.1.2"
	oidIfType        = ".1.3.6.1.2.1.2.2.1.3"
	oidIfSpeed       = ".1.3.6.1.2.1.2.2.1.5"
	oidIfAdmin       = ".1.3.6.1.2.1.2.2.1.7"
	oidIfOper        = ".1.3.6.1.2.1.2.2.1.8"
	oidIfInErrors    = ".1.3.6.1.2.1.2.2.1.14"
	oidIfOutErrors   = ".1.3.6.1.2.1.2.2.1.20"
	oidIfName        = ".1.3.6.1.2.1.31.1.1.1.1"
	oidIfHCInOctets  = ".1.3.6.1.2.1.31.1.1.1.6"
	oidIfHCOutOctets = ".1.3.6.1.2.1.31.1.1.1.10"
	oidIfHighSpeed   = ".1.3.6.1.2.1.31.1.1.1.15"
	oidIfAlias       = ".1.3.6.1.2.1.31.1.1.1.18"
	oidDot3Duplex    = ".1.3.6.1.2.1.10.7.2.1.19"

	oidHrProcessorLoad = ".1.3.6.1.2.1.25.3.3.1.2"
	oidHrStorageType   = ".1.3.6.1.2.1.25.2.3.1.2"
	oidHrStorageUnits  = ".1.3.6.1.2.1.25.2.3.1.4"
	oidHrStorageSize   = ".1.3.6.1.2.1.25.2.3.1.5"
	oidHrStorageUsed   = ".1.3.6.1.2.1.25.2.3.1.6"
	hrStorageRAM       = ".1.3.6.1.2.1.25.2.1.2"

	oidPoEAdmin  = ".1.3.6.1.2.1.105.1.1.1.3"
	oidPoEDetect = ".1.3.6.1.2.1.105.1.1.1.6"
	oidPoEClass  = ".1.3.6.1.2.1.105.1.1.1.10"
	oidPoEBudget = ".1.3.6.1.2.1.105.1.3.1.1.2"
	oidPoEUsed   = ".1.3.6.1.2.1.105.1.3.1.1.4"
)

// Read takes one reading. The error is safe to show: it never carries the
// community or a library error.
func (r *SNMPReader) Read(ctx context.Context, config SNMPConfig) (*SNMPReading, error) {
	if err := config.Normalize(); err != nil {
		return nil, errors.New("the saved SNMP target is invalid; review it")
	}
	ctx, cancel := context.WithTimeout(ctx, snmpReadTimeout)
	defer cancel()
	target, err := r.resolve(ctx, net.JoinHostPort(config.Host, strconv.Itoa(config.Port)))
	if err != nil {
		return nil, errors.New("the SNMP address could not be resolved, or is not one the controller may contact")
	}
	session := &gosnmp.GoSNMP{
		Transport: "udp", Target: target.Addr().String(), Port: target.Port(),
		Version: gosnmp.Version2c, Community: config.Community, Context: ctx,
		Timeout: snmpRequestTimeout, Retries: 1, MaxRepetitions: snmpMaxRepetitions, MaxOids: gosnmp.MaxOids,
	}
	if err := session.Connect(); err != nil {
		return nil, ErrSNMPNoAnswer
	}
	defer session.Close() //nolint:errcheck
	return r.read(ctx, session)
}

func (r *SNMPReader) read(ctx context.Context, session snmpSession) (*SNMPReading, error) {
	packet, err := session.Get([]string{oidSysDescr, oidSysObject, oidSysUpTime, oidSysName})
	if err != nil || packet == nil {
		return nil, ErrSNMPNoAnswer
	}
	out := &SNMPReading{Ports: []SNMPPort{}, Notes: []string{}}
	axisT8516 := false
	for _, v := range packet.Variables {
		switch v.Name {
		case oidSysDescr:
			out.SysDescr = snmpText(v)
		case oidSysObject:
			id, _ := v.Value.(string)
			axisT8516 = id == oidAxisT8516
		case oidSysName:
			out.SysName = snmpText(v)
		case oidSysUpTime:
			if n, ok := snmpInt(v); ok {
				seconds := n / 100
				out.UptimeS = &seconds
			}
		}
	}
	out.taken = r.now()
	out.ReadAt = out.taken.UnixMilli()
	w := &snmpWalker{ctx: ctx, session: session, now: r.now}

	ports, err := w.ports(out)
	if err != nil {
		return nil, err
	}
	w.host(out)
	w.poe(out, ports, axisT8516)
	if ctx.Err() != nil {
		return nil, errors.New("the device answered too slowly to read it whole")
	}
	for _, p := range ports {
		out.Ports = append(out.Ports, *p)
	}
	sort.Slice(out.Ports, func(i, j int) bool { return out.Ports[i].Index < out.Ports[j].Index })
	return out, nil
}

type snmpWalker struct {
	ctx     context.Context
	session snmpSession
	now     func() time.Time
}

// column walks one table column into index-suffix → value, at most limit rows.
func (w *snmpWalker) column(root string, limit int) (map[string]gosnmp.SnmpPDU, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	rows := map[string]gosnmp.SnmpPDU{}
	err := w.session.BulkWalk(root, func(v gosnmp.SnmpPDU) error {
		index, ok := strings.CutPrefix(v.Name, root+".")
		if !ok || v.Type == gosnmp.NoSuchObject || v.Type == gosnmp.NoSuchInstance || v.Type == gosnmp.EndOfMibView {
			return nil
		}
		if len(rows) >= limit {
			return errSNMPTooMany
		}
		rows[index] = v
		return nil
	})
	return rows, err
}

func (w *snmpWalker) ports(out *SNMPReading) (map[int]*SNMPPort, error) {
	// ifOperStatus is mandatory and names every interface, so it is the list.
	oper, err := w.column(oidIfOper, MaxSNMPPorts)
	if errors.Is(err, errSNMPTooMany) {
		return nil, fmt.Errorf("the device has more than %d interfaces, which is more than this integration reads", MaxSNMPPorts)
	}
	if err != nil {
		return nil, errors.New("the device stopped answering while its interfaces were read")
	}
	ports := map[int]*SNMPPort{}
	for index, v := range oper {
		id, err := strconv.Atoi(index)
		if err != nil || id < 1 {
			continue
		}
		n, _ := snmpInt(v)
		ports[id] = &SNMPPort{Index: id, Oper: snmpOper(n), Admin: "unknown"}
	}
	missing := 0
	each := func(root string, use func(p *SNMPPort, v gosnmp.SnmpPDU)) {
		rows, err := w.column(root, MaxSNMPPorts)
		if err != nil {
			missing++
			return
		}
		for index, v := range rows {
			if id, err := strconv.Atoi(index); err == nil && ports[id] != nil {
				use(ports[id], v)
			}
		}
	}
	each(oidIfDescr, func(p *SNMPPort, v gosnmp.SnmpPDU) { p.Name = snmpText(v) })
	each(oidIfName, func(p *SNMPPort, v gosnmp.SnmpPDU) {
		if name := snmpText(v); name != "" {
			p.Name = name
		}
	})
	each(oidIfAlias, func(p *SNMPPort, v gosnmp.SnmpPDU) { p.Alias = snmpText(v) })
	each(oidIfType, func(p *SNMPPort, v gosnmp.SnmpPDU) { n, _ := snmpInt(v); p.Physical = n == 6 })
	each(oidIfAdmin, func(p *SNMPPort, v gosnmp.SnmpPDU) {
		switch n, _ := snmpInt(v); n {
		case 1:
			p.Admin = "up"
		case 2:
			p.Admin = "down"
		case 3:
			p.Admin = "testing"
		}
	})
	low, high := map[int]int64{}, map[int]int64{}
	each(oidIfSpeed, func(p *SNMPPort, v gosnmp.SnmpPDU) {
		if n, ok := snmpInt(v); ok {
			low[p.Index] = n
		}
	})
	each(oidIfHighSpeed, func(p *SNMPPort, v gosnmp.SnmpPDU) {
		if n, ok := snmpInt(v); ok {
			high[p.Index] = n
		}
	})
	disagree := false
	for id, p := range ports {
		if p.Oper != "up" {
			continue
		}
		l, hasLow := low[id]
		h, hasHigh := high[id]
		var conflict bool
		p.SpeedMbps, conflict = snmpSpeed(l, hasLow, h, hasHigh)
		disagree = disagree || conflict
	}
	if disagree {
		out.Notes = append(out.Notes, "The device's two speed figures (ifSpeed and ifHighSpeed) disagree on some ports. The bit-exact ifSpeed is shown, because some switches give the port's highest speed in ifHighSpeed instead of the negotiated one.")
	}
	each(oidDot3Duplex, func(p *SNMPPort, v gosnmp.SnmpPDU) {
		if p.Oper != "up" {
			return
		}
		switch n, _ := snmpInt(v); n {
		case 2:
			p.Duplex = "half"
		case 3:
			p.Duplex = "full"
		}
	})
	counter := func(field func(p *SNMPPort) **uint64) func(*SNMPPort, gosnmp.SnmpPDU) {
		return func(p *SNMPPort, v gosnmp.SnmpPDU) {
			if n, ok := snmpCounter(v); ok {
				*field(p) = &n
			}
		}
	}
	// Rates are measured from here, not from the start of the read: a slow
	// device takes seconds to walk.
	out.taken = w.now()
	each(oidIfHCInOctets, counter(func(p *SNMPPort) **uint64 { return &p.rxOctets }))
	each(oidIfHCOutOctets, counter(func(p *SNMPPort) **uint64 { return &p.txOctets }))
	each(oidIfInErrors, counter(func(p *SNMPPort) **uint64 { return &p.RxErrors }))
	each(oidIfOutErrors, counter(func(p *SNMPPort) **uint64 { return &p.TxErrors }))
	for id, p := range ports {
		if p.Name == "" {
			p.Name = "Interface " + strconv.Itoa(id)
		}
	}
	if missing > 0 {
		out.Notes = append(out.Notes, "Some interface figures could not be read this time; they are shown as unknown.")
	}
	return ports, nil
}

// snmpSpeed picks the negotiated speed in Mbps of a port that is up.
//
// ifSpeed is exact to the bit per second but stops at 4294967295, where
// RFC 2863 has the reader use ifHighSpeed. Below that the two should agree;
// where they do not, ifSpeed is the one that was measured to be right: a
// managed PoE switch answered ifHighSpeed 1000 for every port while ifSpeed
// and its MAU type both said 100 for the ports linked at 100. A port that is
// up with ifSpeed 0 gives no speed (bridges and tunnels do this), and nor does
// one whose ifSpeed is missing, since ifHighSpeed alone cannot be checked.
func snmpSpeed(low int64, hasLow bool, high int64, hasHigh bool) (mbps *float64, disagree bool) {
	if !hasLow || low <= 0 {
		return nil, false
	}
	if low >= snmpIfSpeedMax {
		if !hasHigh || high < 4294 {
			return nil, false
		}
		value := float64(high)
		return &value, false
	}
	value := float64(low) / 1e6
	return &value, hasHigh && high > 0 && math.Abs(float64(high)-value) >= 1
}

func (w *snmpWalker) host(out *SNMPReading) {
	if load, err := w.column(oidHrProcessorLoad, 256); err == nil && len(load) > 0 {
		sum, count := 0.0, 0
		for _, v := range load {
			if n, ok := snmpInt(v); ok && n >= 0 && n <= 100 {
				sum += float64(n)
				count++
			}
		}
		if count > 0 {
			mean := sum / float64(count)
			out.CPUPercent = &mean
		}
	}
	types, err := w.column(oidHrStorageType, 256)
	if err != nil {
		return
	}
	for index, v := range types {
		if id, _ := v.Value.(string); id != hrStorageRAM {
			continue
		}
		packet, err := w.session.Get([]string{oidHrStorageUnits + "." + index, oidHrStorageSize + "." + index, oidHrStorageUsed + "." + index})
		if err != nil || packet == nil || len(packet.Variables) != 3 {
			return
		}
		units, ok1 := snmpInt(packet.Variables[0])
		size, ok2 := snmpInt(packet.Variables[1])
		used, ok3 := snmpInt(packet.Variables[2])
		if !ok1 || !ok2 || !ok3 || units <= 0 || size <= 0 || used < 0 || used > size || size > math.MaxInt64/units {
			return
		}
		total, inUse := size*units, used*units
		out.MemoryTotal, out.MemoryUsed = &total, &inUse
		return
	}
}

// oidAxisT8516 is the switch whose PoE answers were compared, port by port, with
// its own status page: it says "disabled" of every port, gives the power in use
// in tenths of a watt, and gives a class above 0 to exactly the ports that are
// powering a device.
const oidAxisT8516 = ".1.3.6.1.4.1.5205.2.131"

func (w *snmpWalker) poe(out *SNMPReading, ports map[int]*SNMPPort, axisT8516 bool) {
	detect, err := w.column(oidPoEDetect, MaxSNMPPorts)
	if err != nil || len(detect) == 0 {
		return // Not a PoE source, or RFC 3621 is not implemented.
	}
	admin, _ := w.column(oidPoEAdmin, MaxSNMPPorts)
	class, _ := w.column(oidPoEClass, MaxSNMPPorts)
	if group, ok := snmpSingle(w, oidPoEBudget); ok {
		out.PoEBudgetW = &group
	}
	if group, ok := snmpSingle(w, oidPoEUsed); ok {
		if axisT8516 {
			group = (group + 5) / 10
		}
		if out.PoEBudgetW != nil && group > *out.PoEBudgetW {
			// Seen on a real switch, which seems to count in another unit.
			out.Notes = append(out.Notes, "The device reports more PoE power in use than it can supply, so the figure is not shown.")
		} else {
			out.PoEUsedW = &group
		}
	}
	// RFC 3621 numbers ports within a group (a stack member) and does not tie
	// them to ifIndex. With one group whose every number is an Ethernet port's
	// index, the two are the same numbers; otherwise nothing is matched.
	matched := map[int]*SNMPPoE{}
	contradicts := false
	for index, v := range detect {
		group, port, ok := strings.Cut(index, ".")
		id, err := strconv.Atoi(port)
		if !ok || group != "1" || err != nil || ports[id] == nil || !ports[id].Physical {
			out.Notes = append(out.Notes, "The device reports PoE, but its PoE port numbers do not match its interfaces, so no port state is shown.")
			return
		}
		n, _ := snmpInt(v)
		p := &SNMPPoE{State: snmpPoEState(n)}
		if axisT8516 && n == 1 {
			if c, ok := snmpInt(class[index]); ok && c > 1 && ports[id].Oper == "up" {
				p.State, n = "delivering", 3
			} else {
				p.State, n = "searching", 2
			}
		}
		if a, ok := admin[index]; ok {
			if n, ok := snmpInt(a); ok && (n == 1 || n == 2) {
				on := n == 1
				p.Enabled = &on
				if on && p.State == "disabled" {
					// A port cannot be both. The same real switch says this of
					// ports that are powering a device.
					p.State = "unknown"
					contradicts = true
				}
			}
		}
		// The class is only meaningful while a device is powered.
		if c, ok := class[index]; ok && n == 3 {
			if n, ok := snmpInt(c); ok && n >= 1 && n <= 9 {
				value := int(n - 1)
				p.Class = &value
			}
		}
		matched[id] = p
	}
	for id, p := range matched {
		ports[id].PoE = p
	}
	if contradicts {
		out.Notes = append(out.Notes, "The device says PoE is switched on for some ports and disabled on the same ports, so their PoE state is unknown.")
	}
}

// snmpSingle reads a per-group figure when there is exactly one group.
func snmpSingle(w *snmpWalker, root string) (int64, bool) {
	rows, err := w.column(root, 64)
	if err != nil || len(rows) != 1 {
		return 0, false
	}
	for _, v := range rows {
		n, ok := snmpInt(v)
		return n, ok && n >= 0
	}
	return 0, false
}

func snmpOper(n int64) string {
	switch n {
	case 1:
		return "up"
	case 2:
		return "down"
	case 3:
		return "testing"
	case 5:
		return "dormant"
	case 6:
		return "not_present"
	case 7:
		return "lower_layer_down"
	}
	return "unknown"
}

func snmpPoEState(n int64) string {
	switch n {
	case 1:
		return "disabled"
	case 2:
		return "searching"
	case 3:
		return "delivering"
	case 4:
		return "fault"
	case 5:
		return "test"
	case 6:
		return "other_fault"
	}
	return "unknown"
}

func snmpInt(v gosnmp.SnmpPDU) (int64, bool) {
	switch v.Type {
	case gosnmp.Integer, gosnmp.Gauge32, gosnmp.Counter32, gosnmp.TimeTicks, gosnmp.Uinteger32:
		return gosnmp.ToBigInt(v.Value).Int64(), true
	}
	return 0, false
}

func snmpCounter(v gosnmp.SnmpPDU) (uint64, bool) {
	switch v.Type {
	case gosnmp.Counter64, gosnmp.Counter32:
		return gosnmp.ToBigInt(v.Value).Uint64(), true
	}
	return 0, false
}

// snmpText is a device's text as one clean line of at most 255 characters.
func snmpText(v gosnmp.SnmpPDU) string {
	raw, ok := v.Value.([]byte)
	if !ok {
		return ""
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(string(raw), ""))
	runes := []rune(strings.Join(strings.Fields(text), " "))
	return string(runes[:min(len(runes), 255)])
}

// addSNMPRates fills reading's rates from the one before it. No rate is given
// across a device restart or a counter that went back: that is a reset, not
// traffic.
func addSNMPRates(reading, previous *SNMPReading) {
	if previous == nil {
		return
	}
	elapsed := reading.taken.Sub(previous.taken).Seconds()
	if elapsed < 1 || reading.UptimeS == nil || previous.UptimeS == nil || *reading.UptimeS < *previous.UptimeS {
		return
	}
	before := map[int]*SNMPPort{}
	for i := range previous.Ports {
		before[previous.Ports[i].Index] = &previous.Ports[i]
	}
	rate := func(now, then *uint64) *float64 {
		if now == nil || then == nil || *now < *then {
			return nil
		}
		value := float64(*now-*then) * 8 / elapsed
		return &value
	}
	for i := range reading.Ports {
		p := &reading.Ports[i]
		if b := before[p.Index]; b != nil && b.Name == p.Name {
			p.RxBps, p.TxBps = rate(p.rxOctets, b.rxOctets), rate(p.txOctets, b.txOctets)
		}
	}
}
