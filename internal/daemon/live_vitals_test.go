package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// The live stats message says null for an uptime or load1 the device did not
// report, and the number (including 0) when it did.
func TestLiveStatsKeepUnknownUptimeAndLoadNull(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	device := &store.Device{MAC: "02:00:00:00:30:02", Host: "127.0.0.1", Port: 1,
		Name: "live", Role: "ap", Scheme: "http", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}

	client, base := serveAuthenticatedDaemon(t, d)
	ws := dialDaemonLive(t, client, base)
	writeLiveMessage(t, ws, map[string]any{
		"type": "subscribe", "topic": "device.stats", "device_id": device.ID,
	})
	readLiveUntil(t, ws, func(message map[string]any) bool { return message["type"] == "subscribed" })

	snap := func(at int64, mutate func(*collector.Snapshot)) map[string]any {
		s := collector.Snapshot{
			DeviceID: device.ID, MAC: device.MAC, Tier: collector.Focused, At: time.Unix(at, 0),
		}
		mutate(&s)
		d.publishLive(s)
		return readLiveUntil(t, ws, func(message map[string]any) bool {
			return message["type"] == "stats" && message["ts"] == float64(at)
		})
	}

	known := snap(100, func(s *collector.Snapshot) {}) // uptime 0 and load 0 measured
	if up, ok := known["uptime"]; !ok || up != float64(0) {
		t.Errorf("measured zero uptime = %v (present %v), want 0", up, ok)
	}
	if load, ok := known["load1"]; !ok || load != float64(0) {
		t.Errorf("measured zero load1 = %v (present %v), want 0", load, ok)
	}

	unknown := snap(200, func(s *collector.Snapshot) {
		s.UptimeUnknown = true
		s.LoadUnknown = [3]bool{true}
	})
	if up, ok := unknown["uptime"]; !ok || up != nil {
		t.Errorf("unknown uptime = %v (present %v), want null", up, ok)
	}
	if load, ok := unknown["load1"]; !ok || load != nil {
		t.Errorf("unknown load1 = %v (present %v), want null", load, ok)
	}

	// CPU: a measured 0 % stays 0, a core the last reading lacked is null,
	// and a settling poll sends no figure and no cores.
	measured := snap(300, func(s *collector.Snapshot) {
		s.CPU = collector.CPUReading{State: collector.CPUMeasured, Total: 0, Interval: time.Minute,
			Cores: []collector.CoreCPU{{Name: "cpu0", Pct: 0, Known: true}, {Name: "cpu1"}}}
	})
	cores, _ := measured["cpu_cores"].([]any)
	if measured["cpu_pct"] != float64(0) || len(cores) != 2 ||
		cores[0].(map[string]any)["pct"] != float64(0) || cores[1].(map[string]any)["pct"] != nil {
		t.Errorf("measured CPU frame = pct %v cores %v, want 0 with cpu1 null", measured["cpu_pct"], measured["cpu_cores"])
	}
	settling := snap(400, func(s *collector.Snapshot) {
		s.CPU = collector.CPUReading{State: collector.CPUSettling, Reason: "first reading"}
	})
	if pct, ok := settling["cpu_pct"]; !ok || pct != nil || settling["cpu_state"] != "settling" || settling["cpu_cores"] != nil {
		t.Errorf("settling CPU frame = %v, want cpu_pct null, state settling, no cores", settling)
	}
}

// A failed poll, or a pause, withdraws a measured CPU figure from the vitals:
// the collector dropped its baseline, and the device still counts as online
// for a while. An unavailable reading keeps its reason.
func TestFailedPollOrPauseWithdrawsTheCPUFigure(t *testing.T) {
	d := openDaemon(t)
	set := func(id int64, r collector.CPUReading) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.lastVitals == nil {
			d.lastVitals = map[int64]api.DeviceVitals{}
		}
		d.lastVitals[id] = api.DeviceVitals{At: time.Unix(100, 0), CPU: r}
	}
	get := func(id int64) collector.CPUReading {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.lastVitals[id].CPU
	}
	set(1, collector.CPUReading{State: collector.CPUMeasured, Total: 40})
	set(2, collector.CPUReading{State: collector.CPUUnavailable, Reason: "refused"})
	set(3, collector.CPUReading{State: collector.CPUMeasured, Total: 40})
	d.withdrawCPU(1, "no answer")
	d.withdrawCPU(2, "no answer")
	d.forgetLiveStations(3)
	if r := get(1); r.State != collector.CPUSettling || r.Total != 0 || r.Reason != "no answer" {
		t.Errorf("after a failed poll = %+v, want settling with no figure", r)
	}
	if r := get(2); r.State != collector.CPUUnavailable || r.Reason != "refused" {
		t.Errorf("unavailable after a failed poll = %+v, want its reason kept", r)
	}
	if r := get(3); r.State != collector.CPUSettling || !strings.Contains(r.Reason, "paused") {
		t.Errorf("after a pause = %+v, want settling because paused", r)
	}
}

// A failed poll reaches a watching panel as device.unreachable with its time,
// through the sink that also withdraws the counts from the vitals, so the
// panel can drop its last frame's client total at once instead of keeping it
// for the rest of that frame's window.
func TestFailedPollIsPublishedToTheLiveChannel(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	adopted := int64(1)
	device := &store.Device{MAC: "02:00:00:00:30:04", Host: "127.0.0.1", Port: 1,
		Name: "live", Role: "ap", Scheme: "http", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}
	client, base := serveAuthenticatedDaemon(t, d)
	ws := dialDaemonLive(t, client, base)
	writeLiveMessage(t, ws, map[string]any{
		"type": "subscribe", "topic": "device.stats", "device_id": device.ID,
	})
	readLiveUntil(t, ws, func(message map[string]any) bool { return message["type"] == "subscribed" })

	d.sink().Observe(ctx, collector.Snapshot{DeviceID: device.ID, MAC: device.MAC,
		Tier: collector.Focused, At: time.Unix(300, 0), Err: errors.New("connection refused")})
	got := readLiveUntil(t, ws, func(message map[string]any) bool {
		return message["type"] == "device.unreachable"
	})
	if got["ts"] != float64(300) || got["device_id"] != float64(device.ID) {
		t.Fatalf("unreachable frame = %v, want ts 300 for device %d", got, device.ID)
	}
}

// One adopted device answers real polls over HTTP: first a system.info with no
// uptime and a null load1, then one that measured uptime 0 and load [0 0 0]. The
// real collector decodes each answer and the daemon's sink publishes it, so this
// covers decodeInfo, the poller's per-device state, the vitals cache, the device
// list and the live stats message together. Unknown must be JSON null with the
// key present; the later measured zero must be 0, never the earlier null.
func TestUnknownThenMeasuredZeroUptimeAndLoadReachTheWireAsZero(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := openDaemon(t)

	var info atomic.Value
	info.Store(`{"load":[null,0,0],"memory":{}}`)
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		type request struct {
			ID     int               `json:"id"`
			Params []json.RawMessage `json:"params"`
		}
		if !strings.HasPrefix(strings.TrimSpace(string(body)), "[") { // login
			var req request
			if err := json.Unmarshal(body, &req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
				"result": []any{0, map[string]any{"ubus_rpc_session": "vitals-token", "timeout": 300}}})
			return
		}
		var batch []request
		if err := json.Unmarshal(body, &batch); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		answers := make([]map[string]any, len(batch))
		for i, req := range batch {
			var object, method string
			if len(req.Params) < 3 || json.Unmarshal(req.Params[1], &object) != nil ||
				json.Unmarshal(req.Params[2], &method) != nil {
				http.Error(w, "invalid ubus request", http.StatusBadRequest)
				return
			}
			result := []any{4} // every call but system.info: not found, which an optional call survives
			if object == "system" && method == "info" {
				result = []any{0, json.RawMessage(info.Load().(string))}
			}
			answers[i] = map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}
		}
		_ = json.NewEncoder(w).Encode(answers)
	}))
	defer router.Close()
	routerURL, err := url.Parse(router.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(routerURL.Port())
	if err != nil {
		t.Fatal(err)
	}

	mac := "02:00:00:00:30:03"
	credential, err := d.Keys.SealCredential(mac, "controller", "secret")
	if err != nil {
		t.Fatal(err)
	}
	adopted := int64(1)
	device := &store.Device{MAC: mac, Host: "127.0.0.1", Port: port, Name: "rebooted",
		Role: "ap", Scheme: "http", AdoptedAt: &adopted, CredEnc: credential}
	if err := d.Store.UpsertDevice(ctx, device); err != nil {
		t.Fatal(err)
	}

	client, base := serveAuthenticatedDaemon(t, d)
	ws := dialDaemonLive(t, client, base)
	writeLiveMessage(t, ws, map[string]any{
		"type": "subscribe", "topic": "device.stats", "device_id": device.ID,
	})
	readLiveUntil(t, ws, func(message map[string]any) bool { return message["type"] == "subscribed" })

	// The list's vitals for this device, read until a poll newer than `after` (unix
	// seconds) is in it.
	listVitals := func(after int64) map[string]any {
		var last map[string]any
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			var list struct {
				Devices []struct {
					ID     int64          `json:"id"`
					Vitals map[string]any `json:"vitals"`
				} `json:"devices"`
			}
			resp, err := client.Get(base + "/api/v1/devices")
			if err != nil {
				t.Fatal(err)
			}
			err = json.NewDecoder(resp.Body).Decode(&list)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /api/v1/devices: %d, decode error %v", resp.StatusCode, err)
			}
			for _, listed := range list.Devices {
				if listed.ID != device.ID {
					continue
				}
				last = listed.Vitals
				if asOf, ok := listed.Vitals["as_of"].(float64); ok && asOf > float64(after) {
					return listed.Vitals
				}
			}
		}
		t.Fatalf("no poll newer than %d reached the device list; last vitals %v", after, last)
		return nil
	}
	wantNull := func(where string, got map[string]any, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if value, present := got[key]; !present || value != nil {
				t.Errorf("%s %s = %v (present %v), want JSON null", where, key, value, present)
			}
		}
	}
	wantZero := func(where string, got map[string]any, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if value, present := got[key]; !present || value != float64(0) {
				t.Errorf("%s %s = %v (present %v), want 0", where, key, value, present)
			}
		}
	}

	if err := d.StartCollector(ctx, collector.Options{
		Baseline: 100 * time.Millisecond, Log: quietLogger(),
	}); err != nil {
		t.Fatalf("StartCollector: %v", err)
	}

	// Poll one: uptime missing, load1 null.
	live := readLiveUntil(t, ws, func(message map[string]any) bool { return message["type"] == "stats" })
	wantNull("poll one, live stats", live, "uptime", "load1")
	wantNull("poll one, device list", listVitals(0), "uptime_s", "load1")

	// Poll two: the same device now answers with measured zeros. Only a poll that
	// started after the switch counts (a second-resolution timestamp past it).
	info.Store(`{"uptime":0,"load":[0,0,0],"memory":{}}`)
	switched := time.Now().Unix()
	live = readLiveUntil(t, ws, func(message map[string]any) bool {
		ts, _ := message["ts"].(float64)
		return message["type"] == "stats" && ts > float64(switched)
	})
	wantZero("poll two, live stats", live, "uptime", "load1")
	wantZero("poll two, device list", listVitals(switched), "uptime_s", "load1")
}
