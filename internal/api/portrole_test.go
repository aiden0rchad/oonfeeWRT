package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func TestPortRoleSaveIsDesiredStateAndSkipsWAN(t *testing.T) {
	h := newHarness(t)
	h.setup()
	dev := &store.Device{
		MAC: "aa:bb:cc:00:00:55", Host: "192.0.2.55", Name: "gateway",
		Role: "gateway", Functions: []string{"gateway"},
	}
	if err := h.db.UpsertDevice(context.Background(), dev); err != nil {
		t.Fatal(err)
	}
	caps := capability.NewRegistry()
	caps.Ports = capability.Ports{Bridge: "br-lan", LAN: []string{"lan1", "lan2", "lan3"}, WAN: "wan"}
	if err := h.db.SetCapabilities(context.Background(), dev.ID, caps, "A"); err != nil {
		t.Fatal(err)
	}
	created := h.do(http.MethodPost, "/api/v1/site/networks", map[string]any{
		"name": "Dom", "vlan": 50, "cidr": "192.168.50.1/24", "zone": "dom", "enabled": true,
		"dhcp": map[string]any{"enabled": true, "start": 100, "limit": 150, "leasetime": "12h"},
	})
	if created.Code != http.StatusOK {
		t.Fatalf("create network: %d %s", created.Code, created.Body.String())
	}
	networkID := int(h.json(created)["id"].(float64))

	saved := h.do(http.MethodPost, "/api/v1/site/port-roles", map[string]any{
		"device_id": dev.ID, "port": "lan2", "mode": "access", "network_id": networkID,
	})
	if saved.Code != http.StatusOK {
		t.Fatalf("save role: %d %s", saved.Code, saved.Body.String())
	}
	if note, _ := h.json(saved)["note"].(string); note == "" {
		t.Fatal("save response did not say that no router was written")
	}

	site := h.json(h.do(http.MethodGet, "/api/v1/site", nil))
	roles := site["port_roles"].([]any)
	if len(roles) != 1 {
		t.Fatalf("port_roles = %v", roles)
	}
	role := roles[0].(map[string]any)
	if role["port"] != "lan2" || role["mode"] != "access" || int(role["network_id"].(float64)) != networkID {
		t.Fatalf("role = %v", role)
	}
	var sawLAN, sawWAN bool
	for _, raw := range site["lan_ports"].([]any) {
		row := raw.(map[string]any)
		if int64(row["device_id"].(float64)) != dev.ID {
			continue
		}
		for _, port := range row["ports"].([]any) {
			if port == "lan2" {
				sawLAN = true
			}
			if port == "wan" {
				sawWAN = true
			}
		}
	}
	if !sawLAN || sawWAN {
		t.Fatalf("lan_ports = %v", site["lan_ports"])
	}

	rejected := h.do(http.MethodPost, "/api/v1/site/port-roles", map[string]any{
		"device_id": dev.ID, "port": "wan", "mode": "access", "network_id": networkID,
	})
	if rejected.Code != http.StatusBadRequest {
		t.Fatalf("WAN role: %d %s", rejected.Code, rejected.Body.String())
	}
}

func TestAccessRoleGuardsNetworkAndStalePortCanBeCleared(t *testing.T) {
	h := newHarness(t)
	h.setup()
	ctx := context.Background()
	dev := &store.Device{MAC: "aa:bb:cc:00:00:56", Host: "192.0.2.56", Name: "gateway", Role: "gateway", Functions: []string{"gateway"}}
	if err := h.db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	caps := capability.NewRegistry()
	caps.Ports = capability.Ports{Bridge: "br-lan", LAN: []string{"lan1", "lan4"}, WAN: "wan"}
	if err := h.db.SetCapabilities(ctx, dev.ID, caps, "A"); err != nil {
		t.Fatal(err)
	}
	created := h.do(http.MethodPost, "/api/v1/site/networks", map[string]any{"name": "guest", "vlan": 50, "zone": "guest", "enabled": true})
	if created.Code != http.StatusOK {
		t.Fatalf("create: %s", created.Body.String())
	}
	id := int(h.json(created)["id"].(float64))
	role := map[string]any{"device_id": dev.ID, "port": "lan4", "mode": "access", "network_id": id}
	if saved := h.do(http.MethodPost, "/api/v1/site/port-roles", role); saved.Code != http.StatusOK {
		t.Fatalf("save: %s", saved.Body.String())
	}
	for _, change := range []map[string]any{{"enabled": false}, {"vlan": 1}} {
		change["id"] = id
		refused := h.do(http.MethodPost, "/api/v1/site/networks", change)
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "1 port(s) still use") {
			t.Fatalf("edit: %d %s", refused.Code, refused.Body.String())
		}
	}
	refused := h.do(http.MethodDelete, fmt.Sprintf("/api/v1/site/networks/%d", id), nil)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "1 port(s) still use") {
		t.Fatalf("delete: %d %s", refused.Code, refused.Body.String())
	}
	caps.Ports.LAN = []string{"lan1"}
	if err := h.db.SetCapabilities(ctx, dev.ID, caps, "A"); err != nil {
		t.Fatal(err)
	}
	if refused := h.do(http.MethodPost, "/api/v1/site/port-roles", role); refused.Code != http.StatusBadRequest {
		t.Fatalf("stale access accepted: %s", refused.Body.String())
	}
	role["mode"] = "trunk"
	for i := 0; i < 2; i++ {
		cleared := h.do(http.MethodPost, "/api/v1/site/port-roles", role)
		if cleared.Code != http.StatusOK {
			t.Fatalf("clear: %d %s", cleared.Code, cleared.Body.String())
		}
	}
	site, err := h.db.Site(ctx)
	if err != nil || len(site.PortRoles) != 0 {
		t.Fatalf("site=%+v err=%v", site.PortRoles, err)
	}
}
