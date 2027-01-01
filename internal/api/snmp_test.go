package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

func snmpTargets(h *harness) []any {
	h.t.Helper()
	return h.json(h.do(http.MethodGet, "/api/v1/integrations/snmp", nil))["targets"].([]any)
}

func TestSNMPTargetsNeverReturnTheCommunityAndDoNotSendItElsewhere(t *testing.T) {
	h := newHarness(t)
	h.setup()
	const path = "/api/v1/integrations/snmp"
	body := map[string]any{"name": "Example switch", "host": "Switch.Example.Test", "port": 0, "community": "COMMUNITY-SENTINEL", "enabled": true}
	w := h.do(http.MethodPost, path, body)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "SENTINEL") {
		t.Fatalf("add %d: %s", w.Code, w.Body)
	}
	target := snmpTargets(h)[0].(map[string]any)
	if target["host"] != "switch.example.test" || target["port"] != float64(161) || target["state"] != "waiting" || target["reading"] != nil {
		t.Fatalf("%+v", target)
	}
	id := int64(target["id"].(float64))
	one := fmt.Sprintf("%s/%d", path, id)

	change := func(fields map[string]any) (int, string) {
		w := h.do(http.MethodPut, one, fields)
		if strings.Contains(w.Body.String(), "SENTINEL") {
			t.Fatalf("a change returned the community: %s", w.Body)
		}
		return w.Code, w.Body.String()
	}
	if code, text := change(map[string]any{"name": "Moved", "host": "other.example.test", "port": 161, "enabled": true, "revision": 1}); code != http.StatusBadRequest || !strings.Contains(text, "community again") {
		t.Fatalf("a new address reused the saved community: %d %s", code, text)
	}
	if code, text := change(map[string]any{"name": "Renamed", "host": "switch.example.test", "port": 161, "enabled": false, "revision": 1}); code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, text)
	}
	if code, _ := change(map[string]any{"name": "Stale", "host": "switch.example.test", "port": 161, "enabled": true, "revision": 1}); code != http.StatusConflict {
		t.Fatalf("stale change: %d", code)
	}
	if got := snmpTargets(h)[0].(map[string]any); got["name"] != "Renamed" || got["state"] != "off" {
		t.Fatalf("%+v", got)
	}
	if w := h.do(http.MethodPost, path, map[string]any{"name": "x", "host": "127.0.0.1", "community": "c", "enabled": true}); w.Code != http.StatusBadRequest {
		t.Fatalf("loopback: %d", w.Code)
	}
	if w := h.do(http.MethodDelete, one, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("removal without a revision: %d", w.Code)
	}
	if w := h.do(http.MethodDelete, one+"?revision=2", nil); w.Code != http.StatusOK || len(snmpTargets(h)) != 0 {
		t.Fatalf("removal: %d %s", w.Code, w.Body)
	}
}

func TestSNMPReadingIsShownAndKeptWhenTheDeviceStopsAnswering(t *testing.T) {
	h := newHarness(t)
	h.setup()
	fail := false
	h.srv.SNMP = newSNMPPoller(h.srv.Store, integrations.NewSNMPReader())
	h.srv.SNMP.Read = func(_ context.Context, config integrations.SNMPConfig) (*integrations.SNMPReading, error) {
		if fail {
			return nil, integrations.ErrSNMPNoAnswer
		}
		speed := 100.0
		return &integrations.SNMPReading{SysName: "example-switch", Notes: []string{},
			Ports: []integrations.SNMPPort{{Index: 1, Name: "Port 1", Oper: "up", SpeedMbps: &speed}}}, nil
	}
	if w := h.do(http.MethodPost, "/api/v1/integrations/snmp", map[string]any{"name": "Example", "host": "switch.example.test", "community": "c", "enabled": true}); w.Code != http.StatusOK {
		t.Fatalf("add %d: %s", w.Code, w.Body)
	}
	round := func() map[string]any {
		h.srv.SNMP.PollOnce(context.Background())
		return snmpTargets(h)[0].(map[string]any)
	}
	got := round()
	port := got["reading"].(map[string]any)["ports"].([]any)[0].(map[string]any)
	if got["state"] != "ok" || port["speed_mbps"] != 100.0 || port["rx_bps"] != nil {
		t.Fatalf("%+v", got)
	}
	fail = true
	if got := round(); got["state"] != "failing" || got["reading"] == nil || !strings.Contains(got["error"].(string), "no SNMP answer") {
		t.Fatalf("%+v", got)
	}
}

// Nothing is read with no device saved, nor from one that is saved and off.
func TestSNMPReadsNothingUntilADeviceIsOn(t *testing.T) {
	h := newHarness(t)
	h.setup()
	reads := 0
	h.srv.SNMP = newSNMPPoller(h.srv.Store, integrations.NewSNMPReader())
	h.srv.SNMP.Read = func(context.Context, integrations.SNMPConfig) (*integrations.SNMPReading, error) {
		reads++
		return &integrations.SNMPReading{Notes: []string{}, Ports: []integrations.SNMPPort{}}, nil
	}
	h.srv.SNMP.PollOnce(context.Background())
	if len(snmpTargets(h)) != 0 || reads != 0 {
		t.Fatalf("a new controller has %d SNMP devices and made %d reads", len(snmpTargets(h)), reads)
	}
	if w := h.do(http.MethodPost, "/api/v1/integrations/snmp", map[string]any{"name": "Example", "host": "switch.example.test", "community": "c", "enabled": false}); w.Code != http.StatusOK {
		t.Fatalf("add %d: %s", w.Code, w.Body)
	}
	h.srv.SNMP.PollOnce(context.Background())
	if got := snmpTargets(h)[0].(map[string]any); reads != 0 || got["state"] != "off" || got["reading"] != nil {
		t.Fatalf("a device that is off was read %d times: %+v", reads, got)
	}
}
