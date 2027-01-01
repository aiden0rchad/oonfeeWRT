package integrations

import (
	"context"
	"errors"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
)

// snmpAgent is a real UDP SNMP agent over an in-memory MIB, so the reader is
// tested through the library's own encoding. It records every PDU type it is
// sent and answers only its community, as a device does.
type snmpAgent struct {
	conn      *net.UDPConn
	community string

	mu    sync.Mutex
	order []string
	mib   map[string]gosnmp.SnmpPDU
	pdus  map[gosnmp.PDUType]int
}

func newSNMPAgent(t *testing.T, community string) *snmpAgent {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	a := &snmpAgent{conn: conn, community: community, mib: map[string]gosnmp.SnmpPDU{}, pdus: map[gosnmp.PDUType]int{}}
	done := make(chan struct{})
	go func() { defer close(done); a.serve() }()
	t.Cleanup(func() { conn.Close(); <-done })
	return a
}

func oidLess(a, b string) bool {
	x, y := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := 0; i < len(x) && i < len(y); i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m < n
		}
	}
	return len(x) < len(y)
}

func (a *snmpAgent) set(oid string, kind gosnmp.Asn1BER, value any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.mib[oid]; !ok {
		at := 0
		for at < len(a.order) && oidLess(a.order[at], oid) {
			at++
		}
		a.order = append(a.order[:at], append([]string{oid}, a.order[at:]...)...)
	}
	a.mib[oid] = gosnmp.SnmpPDU{Name: oid, Type: kind, Value: value}
}

func (a *snmpAgent) next(oid string) gosnmp.SnmpPDU {
	for _, candidate := range a.order {
		if oidLess(oid, candidate) {
			return a.mib[candidate]
		}
	}
	return gosnmp.SnmpPDU{Name: oid, Type: gosnmp.EndOfMibView}
}

func (a *snmpAgent) serve() {
	buffer := make([]byte, 65535)
	for {
		n, from, err := a.conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		request, err := (&gosnmp.GoSNMP{Version: gosnmp.Version2c}).SnmpDecodePacket(buffer[:n])
		if err != nil {
			continue
		}
		a.mu.Lock()
		a.pdus[request.PDUType]++
		response := &gosnmp.SnmpPacket{Version: gosnmp.Version2c, Community: request.Community, PDUType: gosnmp.GetResponse, RequestID: request.RequestID}
		switch request.PDUType {
		case gosnmp.GetRequest:
			for _, v := range request.Variables {
				if held, ok := a.mib[v.Name]; ok {
					response.Variables = append(response.Variables, held)
				} else {
					response.Variables = append(response.Variables, gosnmp.SnmpPDU{Name: v.Name, Type: gosnmp.NoSuchObject})
				}
			}
		case gosnmp.GetBulkRequest, gosnmp.GetNextRequest:
			at := request.Variables[0].Name
			for range max(1, min(int(request.MaxRepetitions), 20)) {
				v := a.next(at)
				response.Variables = append(response.Variables, v)
				at = v.Name
				if v.Type == gosnmp.EndOfMibView {
					break
				}
			}
		}
		a.mu.Unlock()
		if request.Community != a.community {
			continue
		}
		if out, err := response.MarshalMsg(); err == nil {
			_, _ = a.conn.WriteToUDP(out, from)
		}
	}
}

func (a *snmpAgent) reader() *SNMPReader {
	return &SNMPReader{now: time.Now, resolve: func(context.Context, string) (netip.AddrPort, error) {
		return netip.ParseAddrPort(a.conn.LocalAddr().String())
	}}
}

func (a *snmpAgent) system(ticks uint32) {
	a.set(oidSysDescr, gosnmp.OctetString, "Example\r\nswitch\x00 one")
	a.set(oidSysUpTime, gosnmp.TimeTicks, ticks)
	a.set(oidSysName, gosnmp.OctetString, "example-switch")
}

type agentPort struct {
	index, kind, oper int
	name              string
	low, high         uint32
	in, out           uint64
}

func (a *snmpAgent) port(p agentPort) {
	n := "." + strconv.Itoa(p.index)
	a.set(oidIfDescr+n, gosnmp.OctetString, "descr "+p.name)
	a.set(oidIfName+n, gosnmp.OctetString, p.name)
	a.set(oidIfType+n, gosnmp.Integer, p.kind)
	a.set(oidIfAdmin+n, gosnmp.Integer, 1)
	a.set(oidIfOper+n, gosnmp.Integer, p.oper)
	a.set(oidIfSpeed+n, gosnmp.Gauge32, p.low)
	a.set(oidIfHighSpeed+n, gosnmp.Gauge32, p.high)
	a.set(oidIfHCInOctets+n, gosnmp.Counter64, p.in)
	a.set(oidIfHCOutOctets+n, gosnmp.Counter64, p.out)
	a.set(oidIfInErrors+n, gosnmp.Counter32, uint32(0))
	a.set(oidIfOutErrors+n, gosnmp.Counter32, uint32(3))
}

var testSNMPConfig = SNMPConfig{Name: "Example switch", Host: "switch.example.test", Community: "reader-only"}

func readAgent(t *testing.T, a *snmpAgent) *SNMPReading {
	t.Helper()
	reading, err := a.reader().Read(context.Background(), testSNMPConfig)
	if err != nil {
		t.Fatal(err)
	}
	return reading
}

func portByIndex(t *testing.T, reading *SNMPReading, index int) SNMPPort {
	t.Helper()
	for _, p := range reading.Ports {
		if p.Index == index {
			return p
		}
	}
	t.Fatalf("no port %d in %+v", index, reading.Ports)
	return SNMPPort{}
}

func num(v *float64) string {
	if v == nil {
		return "unknown"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// Some switches answer ifHighSpeed with the port's highest speed whatever it
// negotiated. ifSpeed and the link it describes must win, and no speed is
// given for a port that is down, saturates ifSpeed without a usable
// ifHighSpeed, or reports none.
func TestSNMPSpeedIsNegotiatedOrUnknownNeverWrong(t *testing.T) {
	for _, test := range []struct {
		name            string
		low, high       int64
		hasLow, hasHigh bool
		want            string
		disagree        bool
	}{
		{"agree", 1e9, 1000, true, true, "1000", false},
		{"ifHighSpeed is the maximum, not the link", 1e8, 1000, true, true, "100", true},
		{"no ifHighSpeed", 1e7, 0, true, false, "10", false},
		{"ten gigabit", snmpIfSpeedMax, 10000, true, true, "10000", false},
		{"saturated, ifHighSpeed absent", snmpIfSpeedMax, 0, true, false, "unknown", false},
		{"saturated, ifHighSpeed contradicts it", snmpIfSpeedMax, 1000, true, true, "unknown", false},
		{"bridge", 0, 0, true, true, "unknown", false},
		{"zero ifSpeed, claimed ifHighSpeed", 0, 1000, true, true, "unknown", false},
		{"ifSpeed missing", 0, 1000, false, true, "unknown", false},
	} {
		got, disagree := snmpSpeed(test.low, test.hasLow, test.high, test.hasHigh)
		if num(got) != test.want || disagree != test.disagree {
			t.Errorf("%s: %s disagree=%v, want %s %v", test.name, num(got), disagree, test.want, test.disagree)
		}
	}
}

func TestSNMPReadsASwitchWithGetAndBulkOnly(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.system(360000)
	a.port(agentPort{index: 1, kind: 6, oper: 1, name: "Port 1", low: 1e8, high: 1000, in: 1000, out: 2000})
	a.port(agentPort{index: 2, kind: 6, oper: 1, name: "Port 2", low: 1e9, high: 1000})
	a.port(agentPort{index: 3, kind: 6, oper: 2, name: "Port 3", low: 1e9, high: 1000})
	a.port(agentPort{index: 50001, kind: 135, oper: 1, name: "VLAN 1"})
	a.set(oidDot3Duplex+".1", gosnmp.Integer, 3)
	for i, state := range []int{3, 2, 4} {
		n := ".1." + strconv.Itoa(i+1)
		a.set(oidPoEAdmin+n, gosnmp.Integer, 1)
		a.set(oidPoEDetect+n, gosnmp.Integer, state)
		a.set(oidPoEClass+n, gosnmp.Integer, 5)
	}
	a.set(oidPoEBudget+".1", gosnmp.Gauge32, uint32(240))
	a.set(oidPoEUsed+".1", gosnmp.Gauge32, uint32(44))

	reading := readAgent(t, a)
	if reading.SysDescr != "Example switch one" || reading.SysName != "example-switch" || reading.UptimeS == nil || *reading.UptimeS != 3600 {
		t.Fatalf("system: %+v", reading)
	}
	if len(reading.Ports) != 4 {
		t.Fatalf("ports: %+v", reading.Ports)
	}
	one, two, three, vlan := portByIndex(t, reading, 1), portByIndex(t, reading, 2), portByIndex(t, reading, 3), portByIndex(t, reading, 50001)
	if num(one.SpeedMbps) != "100" || num(two.SpeedMbps) != "1000" || three.SpeedMbps != nil || vlan.SpeedMbps != nil {
		t.Fatalf("speeds %s %s %s %s", num(one.SpeedMbps), num(two.SpeedMbps), num(three.SpeedMbps), num(vlan.SpeedMbps))
	}
	if one.Name != "Port 1" || one.Duplex != "full" || two.Duplex != "" || !one.Physical || vlan.Physical || three.Oper != "down" || three.Admin != "up" {
		t.Fatalf("port facts: %+v %+v %+v %+v", one, two, three, vlan)
	}
	if one.RxBps != nil || one.TxErrors == nil || *one.TxErrors != 3 {
		t.Fatalf("first reading: %+v", one)
	}
	if one.PoE == nil || one.PoE.State != "delivering" || one.PoE.Class == nil || *one.PoE.Class != 4 || two.PoE.State != "searching" || two.PoE.Class != nil || three.PoE.State != "fault" || vlan.PoE != nil {
		t.Fatalf("PoE: %+v %+v %+v %+v", one.PoE, two.PoE, three.PoE, vlan.PoE)
	}
	if reading.PoEBudgetW == nil || *reading.PoEBudgetW != 240 || *reading.PoEUsedW != 44 {
		t.Fatalf("PoE budget: %v %v", reading.PoEBudgetW, reading.PoEUsedW)
	}
	if reading.CPUPercent != nil || reading.MemoryTotal != nil {
		t.Fatal("a device without HOST-RESOURCES must not get CPU or memory figures")
	}
	if !strings.Contains(strings.Join(reading.Notes, " "), "ifHighSpeed") {
		t.Fatalf("the disagreement is not noted: %q", reading.Notes)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for kind := range a.pdus {
		if kind != gosnmp.GetRequest && kind != gosnmp.GetNextRequest && kind != gosnmp.GetBulkRequest {
			t.Errorf("the reader sent PDU type %v", kind)
		}
	}
}

func TestSNMPReadsARouterWithoutPoEOrDuplex(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.system(100)
	a.port(agentPort{index: 1, kind: 6, oper: 1, name: "wan", low: 1e9, high: 1000})
	a.port(agentPort{index: 2, kind: 209, oper: 1, name: "bridge"})
	a.set(oidHrProcessorLoad+".1", gosnmp.Integer, 10)
	a.set(oidHrProcessorLoad+".2", gosnmp.Integer, 25)
	for i, kind := range []string{".1.3.6.1.2.1.25.2.1.4", hrStorageRAM} {
		n := "." + strconv.Itoa(i+1)
		a.set(oidHrStorageType+n, gosnmp.ObjectIdentifier, kind)
		a.set(oidHrStorageUnits+n, gosnmp.Integer, 1024)
		a.set(oidHrStorageSize+n, gosnmp.Integer, 1000*(i+1))
		a.set(oidHrStorageUsed+n, gosnmp.Integer, 100*(i+1))
	}
	reading := readAgent(t, a)
	if num(reading.CPUPercent) != "17.5" || reading.MemoryTotal == nil || *reading.MemoryTotal != 2000*1024 || *reading.MemoryUsed != 200*1024 {
		t.Fatalf("host: %s %v %v", num(reading.CPUPercent), reading.MemoryTotal, reading.MemoryUsed)
	}
	if p := portByIndex(t, reading, 1); p.PoE != nil || p.Duplex != "" || reading.PoEBudgetW != nil {
		t.Fatalf("invented PoE or duplex: %+v", p)
	}
}

// As one real PoE switch answers: PoE on and "disabled" on every port, and
// more power in use than the supply has.
func TestSNMPContradictoryPoEIsUnknown(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.system(100)
	a.port(agentPort{index: 1, kind: 6, oper: 1, name: "Port 1", low: 1e9, high: 1000})
	a.set(oidPoEAdmin+".1.1", gosnmp.Integer, 1)
	a.set(oidPoEDetect+".1.1", gosnmp.Integer, 1)
	a.set(oidPoEBudget+".1", gosnmp.Gauge32, uint32(240))
	a.set(oidPoEUsed+".1", gosnmp.Gauge32, uint32(445))
	reading := readAgent(t, a)
	if p := portByIndex(t, reading, 1).PoE; p == nil || p.State != "unknown" || !*p.Enabled || reading.PoEUsedW != nil || len(reading.Notes) != 2 {
		t.Fatalf("%+v used=%v notes=%q", p, reading.PoEUsedW, reading.Notes)
	}
}

// A stack's PoE ports are numbered per member, so nothing may be matched.
func TestSNMPDoesNotGuessPoEPortsOfAStack(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.system(100)
	a.port(agentPort{index: 1, kind: 6, oper: 1, name: "1/1", low: 1e9, high: 1000})
	a.set(oidPoEDetect+".1.1", gosnmp.Integer, 3)
	a.set(oidPoEDetect+".2.1", gosnmp.Integer, 2)
	reading := readAgent(t, a)
	if portByIndex(t, reading, 1).PoE != nil || !strings.Contains(strings.Join(reading.Notes, " "), "PoE port numbers") {
		t.Fatalf("%+v %q", reading.Ports, reading.Notes)
	}
}

func TestSNMPRatesNeedTwoReadingsAndSurviveNoReset(t *testing.T) {
	reading := func(at time.Duration, uptime int64, in uint64) *SNMPReading {
		return &SNMPReading{taken: time.Unix(1000, 0).Add(at), UptimeS: &uptime,
			Ports: []SNMPPort{{Index: 1, Name: "Port 1", rxOctets: &in}}}
	}
	first := reading(0, 100, 5000)
	next := reading(60*time.Second, 160, 5000+7500)
	addSNMPRates(next, first)
	if got := next.Ports[0]; num(got.RxBps) != "1000" || got.TxBps != nil {
		t.Fatalf("%s %v", num(got.RxBps), got.TxBps)
	}
	for name, bad := range map[string]*SNMPReading{
		"counter went back": reading(60*time.Second, 160, 10),
		"device restarted":  reading(60*time.Second, 5, 90000),
		"no time passed":    reading(0, 100, 90000),
	} {
		addSNMPRates(bad, first)
		if bad.Ports[0].RxBps != nil {
			t.Errorf("%s: rate %s", name, num(bad.Ports[0].RxBps))
		}
	}
	// Above 2^63 octets the difference is still exact.
	low, high := reading(0, 1, math.MaxUint64-750), reading(6*time.Second, 7, math.MaxUint64)
	addSNMPRates(high, low)
	if num(high.Ports[0].RxBps) != "1000" {
		t.Fatalf("near the 64-bit end: %s", num(high.Ports[0].RxBps))
	}
}

func TestSNMPWrongCommunityIsNoAnswerAndLeaksNothing(t *testing.T) {
	a := newSNMPAgent(t, "another")
	a.system(100)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := a.reader().Read(ctx, testSNMPConfig)
	if !errors.Is(err, ErrSNMPNoAnswer) || strings.Contains(err.Error(), testSNMPConfig.Community) {
		t.Fatalf("%v", err)
	}
}

func TestSNMPConfigNormalizeAndGuard(t *testing.T) {
	good := SNMPConfig{Name: " Core ", Host: "Switch.Example.Test", Community: "c"}
	if err := good.Normalize(); err != nil || good.Name != "Core" || good.Host != "switch.example.test" || good.Port != 161 {
		t.Fatalf("%+v %v", good, err)
	}
	for _, bad := range []SNMPConfig{
		{Name: "", Host: "a.test", Community: "c"},
		{Name: "x\ny", Host: "a.test", Community: "c"},
		{Name: "x", Host: "127.0.0.1", Community: "c"},
		{Name: "x", Host: "169.254.169.254", Community: "c"},
		{Name: "x", Host: "http://a.test", Community: "c"},
		{Name: "x", Host: "a.test", Port: 70000, Community: "c"},
		{Name: "x", Host: "a.test", Community: ""},
		{Name: "x", Host: "a.test", Community: "two words"},
	} {
		if bad.Normalize() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// A name that resolves to a refused address is refused at dial time.
	if _, err := NewSNMPReader().Read(context.Background(), SNMPConfig{Name: "x", Host: "localhost", Community: "c"}); err == nil || errors.Is(err, ErrSNMPNoAnswer) {
		t.Fatalf("localhost: %v", err)
	}
}

func TestSNMPPollerKeepsTheLastReadingThroughAFailureAndDropsAnotherRevision(t *testing.T) {
	var mu sync.Mutex
	revision, fail := int64(1), false
	uptime, octets := int64(100), uint64(0)
	clock := time.Unix(1000, 0)
	p := &SNMPPoller{
		Load: func(context.Context) ([]SNMPTarget, error) {
			mu.Lock()
			defer mu.Unlock()
			return []SNMPTarget{{ID: 7, Revision: revision, Config: testSNMPConfig}}, nil
		},
		Read: func(context.Context, SNMPConfig) (*SNMPReading, error) {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return nil, ErrSNMPNoAnswer
			}
			clock = clock.Add(10 * time.Second)
			uptime += 10
			octets += 1250
			u, o := uptime, octets
			return &SNMPReading{taken: clock, UptimeS: &u, Ports: []SNMPPort{{Index: 1, rxOctets: &o}}}, nil
		},
	}
	ctx := context.Background()
	p.round(ctx)
	p.round(ctx)
	status, ok := p.Status(7, 1)
	if !ok || status.Error != "" || num(status.Reading.Ports[0].RxBps) != "1000" {
		t.Fatalf("%+v %v", status, ok)
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	p.round(ctx)
	if status, _ := p.Status(7, 1); status.Error == "" || status.Reading == nil {
		t.Fatalf("after a failure: %+v", status)
	}
	mu.Lock()
	revision, fail = 2, false
	mu.Unlock()
	if _, ok := p.Status(7, 2); ok {
		t.Fatal("a changed target showed the old one's reading")
	}
	p.round(ctx)
	if status, ok := p.Status(7, 2); !ok || status.Reading.Ports[0].RxBps != nil {
		t.Fatalf("the first reading at a new revision has a rate: %+v", status)
	}
}

func TestSNMPPollerInterruptIsNotAFailure(t *testing.T) {
	started := make(chan struct{}, 4)
	p := &SNMPPoller{
		Interval: time.Hour,
		Load: func(context.Context) ([]SNMPTarget, error) {
			return []SNMPTarget{{ID: 1, Revision: 1, Config: testSNMPConfig}}, nil
		},
		Read: func(ctx context.Context, _ SNMPConfig) (*SNMPReading, error) {
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx) }()
	<-started
	p.Interrupt()
	<-started // The next round starts at once, not an hour later.
	if _, ok := p.Status(1, 1); ok {
		t.Error("an interrupted read was recorded")
	}
	cancel()
	<-done
}

// The same switch, recognised: its class tells which ports power a device, and
// its power is in tenths of a watt.
func TestSNMPReadsAxisT8516PoE(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.system(100)
	a.set(oidSysObject, gosnmp.ObjectIdentifier, oidAxisT8516)
	for i, class := range []int{4, 1} {
		n := strconv.Itoa(i + 1)
		a.port(agentPort{index: i + 1, kind: 6, oper: 1, name: "Port " + n, low: 1e9, high: 1000})
		a.set(oidPoEAdmin+".1."+n, gosnmp.Integer, 1)
		a.set(oidPoEDetect+".1."+n, gosnmp.Integer, 1)
		a.set(oidPoEClass+".1."+n, gosnmp.Integer, class)
	}
	a.set(oidPoEBudget+".1", gosnmp.Gauge32, uint32(240))
	a.set(oidPoEUsed+".1", gosnmp.Gauge32, uint32(460))
	reading := readAgent(t, a)
	one, two := portByIndex(t, reading, 1).PoE, portByIndex(t, reading, 2).PoE
	if one.State != "delivering" || *one.Class != 3 || two.State != "searching" || two.Class != nil || *reading.PoEUsedW != 46 || len(reading.Notes) != 0 {
		t.Fatalf("%+v %+v used=%d notes=%q", one, two, *reading.PoEUsedW, reading.Notes)
	}
}
