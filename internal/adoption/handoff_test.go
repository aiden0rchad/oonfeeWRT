package adoption

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

type accessCaller struct {
	configs map[string]map[string]map[string]any
	dump    map[string]any
	sets    []map[string]any
}

func (c *accessCaller) Call(_ context.Context, object, method string, args, out any) error {
	if object == "network.interface" && method == "dump" {
		raw, _ := json.Marshal(c.dump)
		return json.Unmarshal(raw, out)
	}
	if object != "uci" {
		return fmt.Errorf("unexpected %s.%s", object, method)
	}
	m, _ := args.(map[string]any)
	config, _ := m["config"].(string)
	switch method {
	case "get":
		raw, err := json.Marshal(map[string]any{"values": c.configs[config]})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	case "set":
		c.sets = append(c.sets, m)
		section, _ := m["section"].(string)
		if c.configs[config] == nil {
			c.configs[config] = map[string]map[string]any{}
		}
		if c.configs[config][section] == nil {
			c.configs[config][section] = map[string]any{}
		}
		if typ, _ := m["type"].(string); typ != "" {
			c.configs[config][section][".type"] = typ
		}
		values, _ := m["values"].(map[string]any)
		for key, value := range values {
			c.configs[config][section][key] = value
		}
		return nil
	case "commit", "apply":
		return nil
	default:
		return fmt.Errorf("unexpected uci.%s", method)
	}
}

func piwnicaLike() *accessCaller {
	return &accessCaller{
		configs: map[string]map[string]map[string]any{
			"network": {
				"lan-bridge": {".type": "device", "name": "br-lan"},
				"vlan1":      {".type": "bridge-vlan", "device": "br-lan", "vlan": "1", "ports": []any{"lan1:u*", "lan2", "lan3"}},
				"oowrt_bv50": {".type": "bridge-vlan", "device": "br-lan", "vlan": "50", "oonfeewrt": "1", "ports": []any{"lan1:t"}},
				"oowrt_net_dom": {".type": "interface", "device": "br-lan.50", "proto": "none", "oonfeewrt": "1"},
				"mgmt":          {".type": "interface", "device": "@oowrt_net_dom", "proto": "static", "ipaddr": "192.168.50.3", "netmask": "255.255.255.0"},
			},
			"firewall": {
				"zone1": {".type": "zone", "name": "lan", "input": "ACCEPT", "network": []any{}},
			},
		},
		dump: map[string]any{"interface": []any{
			map[string]any{"interface": "lan", "up": true, "ipv4-address": []any{map[string]any{"address": "192.168.50.3"}}},
		}},
	}
}

func pietroLike() *accessCaller {
	c := piwnicaLike()
	c.configs["network"]["lan"] = map[string]any{
		".type": "interface", "device": "br-lan.1", "proto": "static",
		"ipaddr": "192.168.5.6", "netmask": "255.255.255.0",
	}
	c.configs["network"]["vlan1"]["ports"] = []any{"lan2", "lan3"}
	c.configs["network"]["oowrt_bv50"]["oonfeewrt_vlan1_ports"] = []any{"lan1:u*"}
	c.configs["firewall"]["zone1"]["network"] = []any{"lan"}
	return c
}

func ownedPiwnica() []Section {
	return []Section{{Config: "network", Section: "oowrt_bv50"}, {Config: "network", Section: "oowrt_net_dom"}}
}

func TestPreviewRequiresLANWhenOnlyManagedAddressDependsOnOwnedNetwork(t *testing.T) {
	preview, err := PreviewUnadoptAccess(context.Background(), piwnicaLike(), ownedPiwnica())
	if err != nil {
		t.Fatal(err)
	}
	if !preview.FormRequired || len(preview.Surviving) != 0 || len(preview.Lost) != 1 || preview.Lost[0].IPAddr != "192.168.50.3" {
		t.Fatalf("preview=%+v", preview)
	}
}

func TestPreviewKeepsExistingLANAndShowsPortsAfterRestore(t *testing.T) {
	preview, err := PreviewUnadoptAccess(context.Background(), pietroLike(), ownedPiwnica())
	if err != nil {
		t.Fatal(err)
	}
	if preview.FormRequired || len(preview.Surviving) != 1 || preview.Surviving[0].Interface != "lan" {
		t.Fatalf("preview=%+v", preview)
	}
	if !preview.Surviving[0].FirewallAllows {
		t.Fatal("lan firewall should already allow access")
	}
	if got := fmt.Sprint(preview.Ports); got != "[lan1 lan2 lan3]" {
		t.Fatalf("ports=%v", preview.Ports)
	}
}

func TestEnsureBlocksWhenNoAddressWouldRemain(t *testing.T) {
	_, err := EnsureUnadoptAccess(context.Background(), piwnicaLike(), ownedPiwnica(), Handoff{})
	if err == nil {
		t.Fatal("expected un-adopt to be blocked")
	}
}

func TestEnsureWritesLANAndOpensFirewallBeforeUnadopt(t *testing.T) {
	c := piwnicaLike()
	preview, err := EnsureUnadoptAccess(context.Background(), c, ownedPiwnica(), Handoff{
		IPAddr: "192.168.50.3", Netmask: "255.255.255.0", Gateway: "192.168.50.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	lan := c.configs["network"]["lan"]
	if lan["ipaddr"] != "192.168.50.3" || lan["device"] != "br-lan.1" || lan["oonfeewrt"] == "1" {
		t.Fatalf("lan=%v", lan)
	}
	if !preview.Surviving[0].FirewallAllows || preview.FormRequired {
		t.Fatalf("preview=%+v", preview)
	}
}

func TestEnsureOpensFirewallForSurvivingAddress(t *testing.T) {
	c := pietroLike()
	c.configs["firewall"]["zone1"]["network"] = []any{}
	preview, err := EnsureUnadoptAccess(context.Background(), c, ownedPiwnica(), Handoff{})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.Surviving[0].FirewallAllows {
		t.Fatalf("preview=%+v", preview)
	}
}
