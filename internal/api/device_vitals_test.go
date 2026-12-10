package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

// expectVitals compares the "vitals" member of one device object with want,
// given as JSON, by value: member order does not matter, but a member that is
// present as null differs from one that is missing.
func expectVitals(t *testing.T, label string, device map[string]json.RawMessage, want string) {
	t.Helper()
	raw, ok := device["vitals"]
	if !ok {
		t.Errorf("%s: device object has no vitals member", label)
		return
	}
	var got, expected any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: vitals %s: %v", label, raw, err)
	}
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("%s: want %s: %v", label, want, err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("%s vitals = %s, want %s", label, raw, want)
	}
}

func listDevicesRaw(t *testing.T, h *harness, query string) []map[string]json.RawMessage {
	t.Helper()
	w := h.do(http.MethodGet, "/api/v1/devices"+query, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("devices: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Devices []map[string]json.RawMessage `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Devices
}

func TestDeviceListVitalsAreNullUntilAPollSucceeds(t *testing.T) {
	h := newHarness(t)
	h.setup()
	seen := time.Now().Unix()
	h.seedDevice("never-polled", true, &seen)

	devices := listDevicesRaw(t, h, "")
	if len(devices) != 1 {
		t.Fatalf("%d devices, want 1", len(devices))
	}
	expectVitals(t, "before any successful poll", devices[0], `null`)
}

func TestDeviceListVitalsCarryTheLastPollAndKeepUnknownAsNull(t *testing.T) {
	h := newHarness(t)
	h.setup()
	seen := time.Now().Unix()
	full := h.seedDevice("full-vitals", true, &seen)
	partial := h.seedDevice("partial", true, &seen)
	empty := h.seedDevice("zero-clients", true, &seen)
	silent := h.seedDevice("no-uptime-no-load", true, &seen)
	expired := h.seedDevice("expired-split", true, &seen)

	at := time.Unix(1_800_000_000, 0)
	mem, clients, none := 41.5, 3, 0
	up, shortUp, zeroUp := int64(1_065_600), int64(90), int64(0)
	load, zeroLoad, busyLoad := 0.42, 0.0, 1.5
	// Stations per radio under the stable key; radio1's band could not be
	// established, so the count is carried without one.
	h.fleet.setVitals(full.ID, DeviceVitals{At: at, UptimeSeconds: &up, Load1: &load,
		MemPct: &mem, Clients: &clients, RadioClients: []collector.RadioClients{
			{Key: "radio0", Band: "5g", Clients: 2}, {Key: "radio1", Clients: 1}},
		CPU: collector.CPUReading{State: collector.CPUMeasured, Total: 12.5}})
	// The poll answered, but could not read memory, count stations or read
	// /proc/stat. A load of exactly 0 is a measurement; a refused CPU read is
	// "unavailable" with its reason and no figure, never 0.
	h.fleet.setVitals(partial.ID, DeviceVitals{At: at, UptimeSeconds: &shortUp, Load1: &zeroLoad,
		CPU: collector.CPUReading{State: collector.CPUUnavailable, Reason: "refused"}})
	// No BSS at all: a known empty split, not an unknown one. Just restarted,
	// so CPU has only its first reading: settling, no figure.
	h.fleet.setVitals(empty.ID, DeviceVitals{At: at, UptimeSeconds: &zeroUp, Load1: &busyLoad,
		MemPct: &mem, Clients: &none, RadioClients: []collector.RadioClients{},
		CPU: collector.CPUReading{State: collector.CPUSettling, Reason: "first reading"}})
	// system.info gave neither uptime nor load1: both unknown, not 0.
	h.fleet.setVitals(silent.ID, DeviceVitals{At: at, MemPct: &mem})
	// The radio mapping the split rests on expired since that poll: the next
	// poll may find the interfaces moved, so the split is no longer an answer.
	h.fleet.setVitals(expired.ID, DeviceVitals{At: at, Clients: &clients,
		RadioClients:      []collector.RadioClients{{Key: "radio0", Band: "5g", Clients: 3}},
		RadioClientsUntil: time.Now().Add(-time.Second)})

	want := map[string]string{
		"full-vitals": `{"as_of":1800000000,"uptime_s":1065600,"load1":0.42,"mem_pct":41.5,"clients":3,` +
			`"cpu_pct":12.5,"cpu_state":"measured",` +
			`"radio_clients":[{"radio_key":"radio0","band":"5g","clients":2},{"radio_key":"radio1","clients":1}]}`,
		"partial":           `{"as_of":1800000000,"uptime_s":90,"load1":0,"mem_pct":null,"cpu_state":"unavailable","cpu_reason":"refused","clients":null,"radio_clients":null}`,
		"zero-clients":      `{"as_of":1800000000,"uptime_s":0,"load1":1.5,"mem_pct":41.5,"cpu_state":"settling","cpu_reason":"first reading","clients":0,"radio_clients":[]}`,
		"no-uptime-no-load": `{"as_of":1800000000,"uptime_s":null,"load1":null,"mem_pct":41.5,"clients":null,"radio_clients":null}`,
		"expired-split":     `{"as_of":1800000000,"uptime_s":null,"load1":null,"mem_pct":null,"clients":3,"radio_clients":null}`,
	}
	for _, device := range listDevicesRaw(t, h, "") {
		var name string
		if err := json.Unmarshal(device["name"], &name); err != nil {
			t.Fatal(err)
		}
		expectVitals(t, name, device, want[name])
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("devices missing from the list: %v", want)
	}
}

func TestDeviceVitalsStayWithTheirDeviceUnderStatusFilterAndInDetail(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	h.srv.Now = func() time.Time { return now }
	recent := now.Add(-10 * time.Second).Unix()
	stale := now.Add(-time.Hour).Unix()
	online := h.seedDevice("online-ap", true, &recent)
	offline := h.seedDevice("offline-sw", true, &stale)

	mem, clients := 50.0, 7
	upOnline, upOffline := int64(100), int64(200)
	loadOnline, loadOffline := 0.1, 0.2
	h.fleet.setVitals(online.ID, DeviceVitals{At: now.Add(-10 * time.Second), UptimeSeconds: &upOnline,
		Load1: &loadOnline, MemPct: &mem, Clients: &clients})
	// An offline device keeps what its last successful poll said, and the time.
	h.fleet.setVitals(offline.ID, DeviceVitals{At: now.Add(-time.Hour), UptimeSeconds: &upOffline,
		Load1: &loadOffline, MemPct: &mem})

	filtered := listDevicesRaw(t, h, "?status=offline")
	if len(filtered) != 1 {
		t.Fatalf("status=offline returned %d devices, want 1", len(filtered))
	}
	expectVitals(t, "offline", filtered[0],
		`{"as_of":`+strconv.FormatInt(stale, 10)+`,"uptime_s":200,"load1":0.2,"mem_pct":50,"clients":null,"radio_clients":null}`)

	w := h.do(http.MethodGet, "/api/v1/devices/"+strconv.FormatInt(online.ID, 10), nil)
	if w.Code != http.StatusOK {
		t.Fatalf("detail: %d %s", w.Code, w.Body.String())
	}
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	expectVitals(t, "detail", detail,
		`{"as_of":`+strconv.FormatInt(recent, 10)+`,"uptime_s":100,"load1":0.1,"mem_pct":50,"clients":7,"radio_clients":null}`)
}
