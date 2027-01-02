package integrations

import (
	"encoding/hex"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"
)

// load answers with a device's recorded responses. The files are in the
// snmprec format of snmpsim (OID|type|value, an x after the type meaning hex)
// and hold only what the reader asks for. Names and labels in them are
// replaced, and traffic counters and uptimes are rounded.
func (a *snmpAgent) load(t *testing.T, file string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/snmp/" + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		part := strings.SplitN(line, "|", 3)
		if len(part) != 3 {
			t.Fatalf("%s: %q", file, line)
		}
		oid, value := "."+part[0], part[2]
		number := func() uint64 {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				t.Fatalf("%s: %q", file, line)
			}
			return n
		}
		switch part[1] {
		case "2":
			a.set(oid, gosnmp.Integer, int(number()))
		case "4":
			a.set(oid, gosnmp.OctetString, value)
		case "4x":
			octets, err := hex.DecodeString(value)
			if err != nil {
				t.Fatalf("%s: %q", file, line)
			}
			a.set(oid, gosnmp.OctetString, octets)
		case "6":
			a.set(oid, gosnmp.ObjectIdentifier, "."+value)
		case "65":
			a.set(oid, gosnmp.Counter32, uint32(number()))
		case "66":
			a.set(oid, gosnmp.Gauge32, uint32(number()))
		case "67":
			a.set(oid, gosnmp.TimeTicks, uint32(number()))
		case "70":
			a.set(oid, gosnmp.Counter64, number())
		default:
			t.Fatalf("%s: unknown type in %q", file, line)
		}
	}
}

func recordedSummary(reading *SNMPReading) (up, powering []int) {
	for _, p := range reading.Ports {
		if p.Physical && p.Oper == "up" {
			up = append(up, p.Index)
		}
		if p.PoE != nil && p.PoE.State == "delivering" {
			powering = append(powering, p.Index)
		}
	}
	return up, powering
}

// RouterOS 6: HOST-RESOURCES for processor and memory, no EtherLike duplex
// and no PoE over the standard MIB.
func TestSNMPReadsRecordedMikroTikRB3011(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.load(t, "mikrotik-rb3011.snmprec")
	r := readAgent(t, a)
	up, powering := recordedSummary(r)
	if r.SysDescr != "RouterOS RB3011UiAS" || len(r.Ports) != 14 || len(r.Notes) != 0 || !reflect.DeepEqual(up, []int{1, 10}) {
		t.Fatalf("%q: %d interfaces, up %v, notes %q", r.SysDescr, len(r.Ports), up, r.Notes)
	}
	if ten := portByIndex(t, r, 10); ten.Name != "ether9" || num(ten.SpeedMbps) != "1000" || ten.Duplex != "" {
		t.Fatalf("interface 10: %+v", ten)
	}
	if num(r.CPUPercent) != "0.5" || r.MemoryUsed == nil || *r.MemoryUsed != 48521216 || r.MemoryTotal == nil || *r.MemoryTotal != 1073741824 {
		t.Fatalf("processor %s, memory %v of %v", num(r.CPUPercent), r.MemoryUsed, r.MemoryTotal)
	}
	// This model does not report PoE over the standard MIB: unavailable, not zero.
	if len(powering) != 0 || r.PoEBudgetW != nil || r.PoEUsedW != nil || portByIndex(t, r, 1).PoE != nil {
		t.Fatalf("PoE on %v, %v of %v W", powering, r.PoEUsedW, r.PoEBudgetW)
	}
}

func TestSNMPReadsRecordedAxisT8516(t *testing.T) {
	a := newSNMPAgent(t, "reader-only")
	a.load(t, "axis-t8516.snmprec")
	r := readAgent(t, a)
	up, powering := recordedSummary(r)
	if len(r.Ports) != 20 || !reflect.DeepEqual(up, []int{1, 2, 4, 5, 6, 7, 9, 10, 12, 15, 16, 17, 18}) {
		t.Fatalf("%d interfaces, up %v", len(r.Ports), up)
	}
	if !reflect.DeepEqual(powering, []int{1, 4, 5, 6, 7, 9, 10, 12}) || r.PoEBudgetW == nil || *r.PoEBudgetW != 240 || r.PoEUsedW == nil || *r.PoEUsedW != 50 {
		t.Fatalf("PoE on %v, %v of %v W", powering, r.PoEUsedW, r.PoEBudgetW)
	}
	// It answers ifHighSpeed with 1000 for ports that negotiated 100 Mbps.
	if one, five := portByIndex(t, r, 1), portByIndex(t, r, 5); num(one.SpeedMbps) != "100" || num(five.SpeedMbps) != "1000" || len(r.Notes) != 1 {
		t.Fatalf("speeds %s and %s, notes %q", num(one.SpeedMbps), num(five.SpeedMbps), r.Notes)
	}
	// It has no HOST-RESOURCES figures: unavailable, not zero.
	if r.CPUPercent != nil || r.MemoryTotal != nil {
		t.Fatalf("processor %s, memory %v", num(r.CPUPercent), r.MemoryTotal)
	}
}
