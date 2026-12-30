package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// A zone's temp is a signed integer in millidegrees (thermal_sysfs.c
// temp_show); the kernel's invalid marker, non-numbers and readings outside
// -40 to 150 °C are refused, with reasons that carry no router bytes.
func TestThermalTempAcceptsOnlyAPlausibleMillidegreeReading(t *testing.T) {
	for data, want := range map[string]int64{"54000\n": 54000, "-40000": -40000, "150000\n": 150000, " 61250 ": 61250} {
		if got, err := parseThermalTemp(data); err != nil || got != want {
			t.Errorf("%q = %d, %v; want %d", data, got, err, want)
		}
	}
	for _, data := range []string{"", "hot\n", "-274000\n", "150001", "-40001", "54.5", "54000 C", "<b>INJECT</b>"} {
		_, err := parseThermalTemp(data)
		if err == nil || strings.Contains(err.Error(), "INJECT") {
			t.Errorf("%q: err = %v, want a refusal without the router's text", data, err)
		}
	}
}

// Only the names the ACL grants are read: thermal_zone0 to thermal_zone99,
// in index order, so cooling devices and odd names never become a read the
// router would refuse.
func TestThermalListKeepsOnlyGrantedZoneNamesInIndexOrder(t *testing.T) {
	raw := json.RawMessage(`{"entries":[{"name":"thermal_zone10"},{"name":"cooling_device0"},{"name":"thermal_zone2"},` +
		`{"name":"thermal_zone01"},{"name":"thermal_zone100"},{"name":"thermal_zone0"},{"name":"thermal_zone9x"}]}`)
	var s Snapshot
	if err := decodeThermalList(raw, &s); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.thermal.zones, ","); got != "thermal_zone0,thermal_zone2,thermal_zone10" {
		t.Fatalf("zones = %s", got)
	}
	if err := decodeThermalList(json.RawMessage(`{"data":"x"}`), &s); err == nil {
		t.Fatal("an answer with no entries list decoded")
	}
}

func setThermal(t *testing.T, args map[string]any) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: mockAddr})
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer admin.Close()
	if err := admin.Call(ctx, "__test", "set_thermal", args, nil); err != nil {
		t.Fatalf("set_thermal %v: %v", args, err)
	}
}

func thermalPoller(t *testing.T, target Target) (*poller, func() Snapshot) {
	t.Helper()
	t.Cleanup(func() { setThermal(t, map[string]any{"defaults": true, "mode": "present"}) })
	p, poll := cpuPoller(t)
	target.DeviceID = 1
	p.target = target
	p.c.pollers[1] = p
	return p, poll
}

func thermalCalls(s Snapshot) (list bool, reads int) {
	return s.thermal.listDue, len(s.thermal.reads)
}

// The zones are listed inside the batch, read on the next poll, and the
// device temperature is the hottest valid zone, named by its type.
func TestThermalReadRidesThePollBatchAndReportsTheHottestZone(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{
		{"type": "cpu-thermal", "milli": 54000}, {"type": "wifi-thermal", "milli": 71000}}})
	_, poll := thermalPoller(t, Target{})
	first := poll()
	if first.Temp.State != TempWaiting {
		t.Fatalf("first poll = %+v, want waiting for the first reading", first.Temp)
	}
	second := poll()
	c, ok := second.Temp.Measured()
	if !ok || second.Temp.Sensor != "wifi-thermal" || len(second.Temp.Zones) != 2 {
		t.Fatalf("second poll = %+v, want the wifi zone measured", second.Temp)
	}
	// The mock wanders by at most 1.5 °C.
	if math.Abs(c-71) > 1.6 {
		t.Errorf("temperature = %v °C, want about 71", c)
	}
	if list, reads := thermalCalls(second); list || reads != 2 {
		t.Errorf("second poll listed=%v reads=%d, want the two zone reads only", list, reads)
	}
	if len(second.Degraded) != 0 {
		t.Errorf("degradations = %+v", second.Degraded)
	}
}

// No sensor, a refused read, or a garbage value is unavailable with its
// reason, never a 0 °C; a refusal is held and not asked again every poll.
func TestThermalMissingDeniedOrGarbageIsUnavailableNeverZero(t *testing.T) {
	for _, tc := range []struct {
		mode, reason string
		held         bool
		degraded     bool
	}{
		{"none", "lists no thermal zone", false, false},
		{"missing", "no /sys/devices/virtual/thermal", false, false},
		{"denied", "access list", true, true},
		{"garbage", "not a whole number", false, false},
		{"invalid", "invalid-reading marker", false, false},
		{"error", "driver returned an error", false, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			setThermal(t, map[string]any{"mode": tc.mode})
			p, poll := thermalPoller(t, Target{})
			s := poll()
			if tc.mode != "denied" && tc.mode != "none" && tc.mode != "missing" {
				// The zone is listed on the first poll and read on the second.
				s = poll()
			}
			if s.Temp.State != TempUnavailable || s.Temp.MilliC != 0 || !strings.Contains(s.Temp.Reason, tc.reason) {
				t.Fatalf("reading = %+v, want unavailable because %q", s.Temp, tc.reason)
			}
			if _, ok := s.Temp.Measured(); ok {
				t.Fatal("an unavailable reading reports a measurement")
			}
			degraded := false
			for _, d := range s.Degraded {
				degraded = degraded || d.Object == "file" && (d.Method == "read" || d.Method == "list")
			}
			if degraded != tc.degraded {
				t.Errorf("degraded = %v (%+v), want %v", degraded, s.Degraded, tc.degraded)
			}
			again := poll()
			if again.thermal.asked == tc.held || again.Temp.State != TempUnavailable {
				t.Fatalf("next poll asked=%v reading=%+v, want asked=%v and still unavailable", again.thermal.asked, again.Temp, !tc.held)
			}
			if tc.held {
				// Accepting the refresh installs the grant and asks again at once.
				setThermal(t, map[string]any{"mode": "present"})
				p.c.RefreshAccess(1)
				if s := poll(); !s.thermal.asked || s.Temp.State != TempWaiting {
					t.Fatalf("after an access refresh = asked %v %+v, want a fresh listing", s.thermal.asked, s.Temp)
				}
				if s := poll(); s.Temp.State != TempMeasured {
					t.Fatalf("poll after the refresh = %+v, want measured", s.Temp)
				}
			}
		})
	}
}

// A probe that found the read refused (an ACL from before the grant) asks
// nothing at all: declining the refresh leaves the router untouched and the
// temperature unavailable with the refresh as its remedy.
func TestThermalWithoutTheGrantAsksNothing(t *testing.T) {
	_, poll := thermalPoller(t, Target{ThermalNoGrant: true})
	for range 2 {
		s := poll()
		if s.thermal.asked || s.Temp.State != TempUnavailable || !strings.Contains(s.Temp.Reason, "refreshing controller access") {
			t.Fatalf("reading = asked %v %+v", s.thermal.asked, s.Temp)
		}
	}
}

// A zone that disappears between list and read is listed again on the next
// poll rather than read forever; a new zone then appears in the reading.
func TestThermalRelistsWhenAZoneGoesAway(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{
		{"type": "cpu-thermal", "milli": 50000}, {"type": "ddr-thermal", "milli": 45000}}})
	p, poll := thermalPoller(t, Target{})
	poll()
	if s := poll(); len(s.Temp.Zones) != 2 {
		t.Fatalf("zones = %+v", s.Temp.Zones)
	}
	setThermal(t, map[string]any{"zones": []map[string]any{{"type": "cpu-thermal", "milli": 50000}}})
	s := poll()
	if s.Temp.State != TempWaiting || len(s.Degraded) != 0 {
		t.Fatalf("with a listed zone gone = %+v, degraded %+v; want waiting, not the survivor's figure", s.Temp, s.Degraded)
	}
	p.mu.Lock()
	due := p.thermalListAt.IsZero()
	p.mu.Unlock()
	if !due {
		t.Fatal("a vanished zone did not make the list due")
	}
	if s := poll(); !s.thermal.listDue {
		t.Fatal("the next poll did not list the zones again")
	}
	if s := poll(); len(s.Temp.Zones) != 1 || s.Temp.State != TempMeasured {
		t.Fatalf("after relisting = %+v", s.Temp)
	}
}

// A zone still listed whose read answers NOT_FOUND, and a zone replaced by a
// hotter one under a new number, publish nothing until a list settles it.
func TestThermalVanishedZoneNeverLeavesAPartialMaximum(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{
		{"id": 0, "type": "cpu-thermal", "milli": 50000}, {"id": 1, "type": "ddr-thermal", "milli": 45000}}})
	_, poll := thermalPoller(t, Target{})
	poll()
	poll()
	setThermal(t, map[string]any{"zones": []map[string]any{
		{"id": 0, "type": "cpu-thermal", "milli": 50000}, {"id": 1, "type": "ddr-thermal", "milli": 45000, "status": 4}}})
	for i := range 3 { // the listing poll still names zone 1, so it stays withheld
		if s := poll(); s.Temp.State != TempWaiting {
			t.Fatalf("poll %d with a still-listed zone not found = %+v, want waiting", i, s.Temp)
		}
	}
	setThermal(t, map[string]any{"zones": []map[string]any{
		{"id": 0, "type": "cpu-thermal", "milli": 50000}, {"id": 2, "type": "hot-thermal", "milli": 95000}}})
	for i := 0; ; i++ {
		s := poll()
		if s.Temp.State == TempMeasured {
			if s.Temp.Sensor != "hot-thermal" {
				t.Fatalf("after the replacement = %+v, want the new hot zone", s.Temp)
			}
			break
		}
		if s.Temp.State != TempWaiting || i > 4 {
			t.Fatalf("poll %d during the replacement = %+v, want waiting then the hot zone", i, s.Temp)
		}
	}
}

// A scheduled relist whose whole batch fails is asked again on the next
// poll, so the old zone set is not read for another rediscoverInterval.
func TestThermalFailedBatchRearmsTheList(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{{"type": "cpu-thermal", "milli": 50000}}})
	p, poll := thermalPoller(t, Target{})
	poll()
	poll()
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
	client, err := mockConnect(t)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s := p.poll(ctx, client, p.target, Baseline, nil, nil); s.Err == nil || !s.thermal.listDue {
		t.Fatalf("cancelled poll: err %v, listDue %v", s.Err, s.thermal.listDue)
	}
	if s := poll(); !s.thermal.listDue {
		t.Fatal("after a failed listing batch the next poll did not list again")
	}
}

// Every listed zone is read, however many and however sparse, so the figure
// really is the hottest; a zone number the grant does not cover makes the
// reading unavailable rather than a partial maximum; and a listing re-reads
// every name, so a reused zone number never keeps the old sensor's.
func TestThermalReadsEveryZoneAndNeverPublishesAPartialMaximum(t *testing.T) {
	zones := []map[string]any{}
	for i := range 9 {
		zones = append(zones, map[string]any{"id": i * 7, "type": fmt.Sprintf("z%d", i), "milli": 40000 + i*1000})
	}
	zones[8]["milli"] = 90000 // the ninth, highest-numbered zone is the hot one
	setThermal(t, map[string]any{"mode": "present", "zones": zones})
	p, poll := thermalPoller(t, Target{})
	poll()
	s := poll()
	if c, ok := s.Temp.Measured(); !ok || len(s.Temp.Zones) != 9 || s.Temp.Sensor != "z8" || math.Abs(c-90) > 1.6 {
		t.Fatalf("nine sparse zones = %+v, want all nine read and z8 the hottest", s.Temp)
	}

	// The kernel reuses zone number 0 for another sensor; the next listing
	// renames it.
	zones[0]["type"] = "renamed"
	setThermal(t, map[string]any{"zones": zones})
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
	poll() // lists, and re-reads every name
	if s := poll(); s.Temp.Zones[0].Type != "renamed" {
		t.Fatalf("zone 0 after relisting = %+v, want the new name", s.Temp.Zones[0])
	}

	zones = append(zones[:2], map[string]any{"id": 100, "type": "hot", "milli": 99000})
	setThermal(t, map[string]any{"zones": zones})
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
	if s := poll(); s.Temp.State != TempUnavailable || !strings.Contains(s.Temp.Reason, "100 or above") {
		t.Fatalf("listing poll with a zone the grant does not cover = %+v, want unavailable at once", s.Temp)
	}
	if s := poll(); s.Temp.State != TempUnavailable || len(s.thermal.reads) != 0 {
		t.Fatalf("next poll = %+v reads %v, want unavailable and no zone read", s.Temp, s.thermal.reads)
	}
}

// A relist that finds a new zone publishes no maximum until that zone has been
// read too, and a board with more zones than one poll reads is unavailable.
func TestThermalNewZoneWaitsAndTooManyZonesIsUnavailable(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{{"type": "cpu-thermal", "milli": 50000}}})
	p, poll := thermalPoller(t, Target{})
	poll()
	if s := poll(); s.Temp.State != TempMeasured {
		t.Fatalf("one zone = %+v", s.Temp)
	}
	setThermal(t, map[string]any{"zones": []map[string]any{{"type": "cpu-thermal", "milli": 50000}, {"type": "wifi-thermal", "milli": 90000}}})
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
	if s := poll(); s.Temp.State != TempWaiting {
		t.Fatalf("relist poll that found a new zone = %+v, want waiting, not the old zone's maximum", s.Temp)
	}
	if s := poll(); s.Temp.State != TempMeasured || s.Temp.Sensor != "wifi-thermal" {
		t.Fatalf("after the new zone is read = %+v", s.Temp)
	}

	many := []map[string]any{}
	for i := range thermalMaxZones + 1 {
		many = append(many, map[string]any{"id": i, "type": "z", "milli": 40000})
	}
	setThermal(t, map[string]any{"zones": many})
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
	if s := poll(); s.Temp.State != TempUnavailable || !strings.Contains(s.Temp.Reason, "more than the 32") {
		t.Fatalf("%d zones = %+v, want unavailable", len(many), s.Temp)
	}
	if s := poll(); len(s.thermal.reads) != 0 {
		t.Fatalf("with too many zones the next poll still read %v", s.thermal.reads)
	}
}

// A zone whose read failed (here an unexpected status) could be the hottest,
// so the others' maximum is withheld; a zone whose driver answered with its
// own error is the sensor's answer, and the others still give the figure.
func TestThermalFailedZoneReadWithholdsTheMaximum(t *testing.T) {
	setThermal(t, map[string]any{"mode": "present", "zones": []map[string]any{
		{"type": "cpu-thermal", "milli": 55000}, {"type": "wifi-thermal", "milli": 90000, "status": 9}}})
	_, poll := thermalPoller(t, Target{})
	poll()
	s := poll()
	if s.Temp.State != TempUnavailable || !strings.Contains(s.Temp.Reason, "could not be checked") {
		t.Fatalf("with one zone's read failed = %+v, want unavailable, not 55 °C", s.Temp)
	}
	// A driver error on one zone does not hide that another zone's read failed.
	setThermal(t, map[string]any{"zones": []map[string]any{
		{"type": "ddr-thermal", "milli": 40000, "status": 5}, {"type": "wifi-thermal", "milli": 90000, "status": 9}}})
	if s := poll(); s.Temp.State != TempUnavailable || !strings.Contains(s.Temp.Reason, "status 9") {
		t.Fatalf("a failed read beside a driver error = %+v, want the failed read as the reason", s.Temp)
	}
	setThermal(t, map[string]any{"zones": []map[string]any{
		{"type": "cpu-thermal", "milli": 55000}, {"type": "wifi-thermal", "milli": 90000, "status": 5}}})
	if s := poll(); s.Temp.State != TempMeasured || s.Temp.Sensor != "cpu-thermal" {
		t.Fatalf("with one zone's driver error = %+v, want the other zone measured", s.Temp)
	}
}
