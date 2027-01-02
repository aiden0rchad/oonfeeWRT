package adoption

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/render"
)

// Handoff is the optional LAN address written before un-adopt deletes the
// controller's networks. Empty means "keep an address that already survives".
type Handoff struct {
	IPAddr  string
	Netmask string
	Gateway string
}

// AccessPath is one address that can still reach the device after un-adopt.
type AccessPath struct {
	IPAddr         string   `json:"ipaddr"`
	Interface      string   `json:"interface"`
	Device         string   `json:"device"`
	Ports          []string `json:"ports"`
	FirewallAllows bool     `json:"firewall_allows"`
}

// UnadoptPreview tells the screen what disappears and what remains.
type UnadoptPreview struct {
	Surviving    []AccessPath `json:"surviving"`
	Lost         []AccessPath `json:"lost"`
	Ports        []string     `json:"ports"`
	FormRequired bool         `json:"form_required"`
	LANDevice    string       `json:"lan_device"`
}

type uciValues struct {
	Values map[string]map[string]any `json:"values"`
}

// PreviewUnadoptAccess reads the device and reports which addresses survive.
func PreviewUnadoptAccess(ctx context.Context, c configCaller, owned []Section) (*UnadoptPreview, error) {
	network, firewall, err := readAccessConfigs(ctx, c)
	if err != nil {
		return nil, err
	}
	return analyzeAccess(network, firewall, owned), nil
}

// EnsureUnadoptAccess writes lan when asked, opens the firewall for every
// address that will remain, and refuses un-adopt when nothing would remain.
func EnsureUnadoptAccess(ctx context.Context, c configCaller, owned []Section, handoff Handoff) (*UnadoptPreview, error) {
	if c == nil {
		return nil, fmt.Errorf("adoption: cannot check remaining access without a controller session")
	}
	network, firewall, err := readAccessConfigs(ctx, c)
	if err != nil {
		return nil, err
	}
	preview := analyzeAccess(network, firewall, owned)
	filled, err := handoff.filled()
	if err != nil {
		return preview, err
	}
	changedNetwork, changedFirewall := false, false
	if filled {
		if err := writeLAN(ctx, c, preview.LANDevice, handoff); err != nil {
			return preview, err
		}
		changedNetwork = true
		if err := allowInterface(ctx, c, firewall, "lan"); err != nil {
			return preview, err
		}
		changedFirewall = true
	} else if preview.FormRequired {
		return preview, fmt.Errorf("adoption: un-adopt is blocked until lan has an address, mask and gateway that remain after the controller networks are removed")
	} else {
		for _, path := range preview.Surviving {
			if path.FirewallAllows {
				continue
			}
			if err := allowInterface(ctx, c, firewall, path.Interface); err != nil {
				return preview, err
			}
			changedFirewall = true
		}
	}
	if changedNetwork {
		if err := commitAndApply(ctx, c, "network"); err != nil {
			return preview, err
		}
	}
	if changedFirewall {
		if err := commitAndApply(ctx, c, "firewall"); err != nil {
			return preview, err
		}
	}
	network, firewall, err = readAccessConfigs(ctx, c)
	if err != nil {
		return preview, err
	}
	preview = analyzeAccess(network, firewall, owned)
	if preview.FormRequired {
		return preview, fmt.Errorf("adoption: un-adopt is blocked because no remaining address was proved")
	}
	for _, path := range preview.Surviving {
		if !path.FirewallAllows {
			return preview, fmt.Errorf("adoption: firewall still blocks access to %s on %s", path.IPAddr, path.Interface)
		}
	}
	if filled {
		if err := verifyLAN(ctx, c, handoff.IPAddr); err != nil {
			return preview, err
		}
	}
	return preview, nil
}

func (h Handoff) filled() (bool, error) {
	ip, mask, gw := strings.TrimSpace(h.IPAddr), strings.TrimSpace(h.Netmask), strings.TrimSpace(h.Gateway)
	if ip == "" && mask == "" && gw == "" {
		return false, nil
	}
	if ip == "" || mask == "" || gw == "" {
		return false, fmt.Errorf("adoption: lan address, mask and gateway are all required")
	}
	if parsed := net.ParseIP(ip); parsed == nil || parsed.To4() == nil {
		return false, fmt.Errorf("adoption: lan address %q is not an IPv4 address", ip)
	}
	if parsed := net.ParseIP(mask); parsed == nil || parsed.To4() == nil || net.IPMask(parsed.To4()) == nil {
		return false, fmt.Errorf("adoption: lan mask %q is not an IPv4 mask", mask)
	}
	if parsed := net.ParseIP(gw); parsed == nil || parsed.To4() == nil {
		return false, fmt.Errorf("adoption: lan gateway %q is not an IPv4 address", gw)
	}
	return true, nil
}

func readAccessConfigs(ctx context.Context, c configCaller) (map[string]map[string]any, map[string]map[string]any, error) {
	var network, firewall uciValues
	if err := c.Call(ctx, "uci", "get", map[string]any{"config": "network"}, &network); err != nil {
		return nil, nil, fmt.Errorf("adoption: read network: %w", err)
	}
	if err := c.Call(ctx, "uci", "get", map[string]any{"config": "firewall"}, &firewall); err != nil {
		return nil, nil, fmt.Errorf("adoption: read firewall: %w", err)
	}
	if network.Values == nil {
		network.Values = map[string]map[string]any{}
	}
	if firewall.Values == nil {
		firewall.Values = map[string]map[string]any{}
	}
	return network.Values, firewall.Values, nil
}

func analyzeAccess(network, firewall map[string]map[string]any, owned []Section) *UnadoptPreview {
	ownedNet := map[string]bool{}
	for _, section := range owned {
		if section.Config == "network" {
			ownedNet[section.Section] = true
		}
	}
	ports := vlan1PortsAfter(network, ownedNet)
	preview := &UnadoptPreview{Ports: ports, LANDevice: lanDevice(network)}
	var names []string
	for name := range network {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		vals := network[name]
		if text(vals[".type"]) != "interface" || name == "loopback" || name == "wan" || name == "wan6" {
			continue
		}
		ip := hostAddress(text(vals["ipaddr"]))
		if ip == "" {
			continue
		}
		path := AccessPath{
			IPAddr: ip, Interface: name, Device: resolveDevice(network, name, map[string]bool{}),
			Ports: ports, FirewallAllows: firewallAllows(firewall, name),
		}
		if addressSurvives(network, ownedNet, name, map[string]bool{}) {
			preview.Surviving = append(preview.Surviving, path)
		} else {
			preview.Lost = append(preview.Lost, path)
		}
	}
	preview.FormRequired = len(preview.Surviving) == 0
	return preview
}

func addressSurvives(network map[string]map[string]any, owned map[string]bool, name string, seen map[string]bool) bool {
	if owned[name] || seen[name] {
		return false
	}
	seen[name] = true
	vals := network[name]
	if vals == nil {
		return false
	}
	device := text(vals["device"])
	if strings.HasPrefix(device, "@") {
		return addressSurvives(network, owned, strings.TrimPrefix(device, "@"), seen)
	}
	return deviceSurvives(network, owned, device)
}

func deviceSurvives(network map[string]map[string]any, owned map[string]bool, device string) bool {
	if device == "" {
		return false
	}
	bridge, vlan, tagged := strings.Cut(device, ".")
	if !tagged {
		return true
	}
	vid, err := strconv.Atoi(vlan)
	if err != nil {
		return true
	}
	if vid == 1 {
		return true
	}
	for name, vals := range network {
		if text(vals[".type"]) != "bridge-vlan" || text(vals["device"]) != bridge || text(vals["vlan"]) != vlan {
			continue
		}
		if owned[name] || text(vals[render.OwnershipTag]) == "1" {
			return false
		}
		return true
	}
	return false
}

func resolveDevice(network map[string]map[string]any, name string, seen map[string]bool) string {
	if seen[name] {
		return ""
	}
	seen[name] = true
	device := text(network[name]["device"])
	if strings.HasPrefix(device, "@") {
		return resolveDevice(network, strings.TrimPrefix(device, "@"), seen)
	}
	return device
}

func lanDevice(network map[string]map[string]any) string {
	if device := text(network["lan"]["device"]); device != "" {
		return device
	}
	for _, vals := range network {
		if text(vals[".type"]) == "bridge-vlan" && text(vals["vlan"]) == "1" {
			bridge := text(vals["device"])
			if bridge == "" {
				bridge = "br-lan"
			}
			return bridge + ".1"
		}
	}
	return "br-lan"
}

func vlan1PortsAfter(network map[string]map[string]any, owned map[string]bool) []string {
	seen := map[string]bool{}
	var ports []string
	add := func(token string) {
		port, _, _ := strings.Cut(token, ":")
		if port == "" || seen[port] {
			return
		}
		seen[port] = true
		ports = append(ports, port)
	}
	for _, vals := range network {
		if text(vals[".type"]) != "bridge-vlan" || text(vals["vlan"]) != "1" {
			continue
		}
		for _, token := range list(vals["ports"]) {
			add(token)
		}
	}
	for name := range owned {
		vals := network[name]
		if text(vals[".type"]) != "bridge-vlan" {
			continue
		}
		for _, token := range list(vals[render.VLAN1PortsTag]) {
			add(token)
		}
	}
	sort.Strings(ports)
	return ports
}

func firewallAllows(firewall map[string]map[string]any, iface string) bool {
	for _, vals := range firewall {
		if text(vals[".type"]) != "zone" || text(vals["input"]) != "ACCEPT" {
			continue
		}
		for _, member := range list(vals["network"]) {
			if member == iface {
				return true
			}
		}
	}
	return false
}

func writeLAN(ctx context.Context, c configCaller, device string, handoff Handoff) error {
	if device == "" {
		device = "br-lan"
	}
	return c.Call(ctx, "uci", "set", map[string]any{
		"config": "network", "section": "lan", "type": "interface",
		"values": map[string]any{
			"proto": "static", "device": device,
			"ipaddr": strings.TrimSpace(handoff.IPAddr),
			"netmask": strings.TrimSpace(handoff.Netmask),
			"gateway": strings.TrimSpace(handoff.Gateway),
		},
	}, nil)
}

func allowInterface(ctx context.Context, c configCaller, firewall map[string]map[string]any, iface string) error {
	section, vals := lanZone(firewall)
	members := []string{}
	if vals != nil {
		members = append(members, list(vals["network"])...)
	}
	found := false
	for _, member := range members {
		if member == iface {
			found = true
			break
		}
	}
	if !found {
		members = append(members, iface)
	}
	if section == "" {
		section = "lan"
	}
	return c.Call(ctx, "uci", "set", map[string]any{
		"config": "firewall", "section": section, "type": "zone",
		"values": map[string]any{
			"name": "lan", "input": "ACCEPT", "output": "ACCEPT", "forward": "ACCEPT",
			"network": members,
		},
	}, nil)
}

func lanZone(firewall map[string]map[string]any) (string, map[string]any) {
	var names []string
	for name := range firewall {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		vals := firewall[name]
		if text(vals[".type"]) == "zone" && text(vals["name"]) == "lan" {
			return name, vals
		}
	}
	return "", nil
}

func commitAndApply(ctx context.Context, c configCaller, config string) error {
	if err := c.Call(ctx, "uci", "commit", map[string]any{"config": config}, nil); err != nil {
		return fmt.Errorf("adoption: commit %s: %w", config, err)
	}
	if err := c.Call(ctx, "uci", "apply", map[string]any{"rollback": false, "timeout": 0}, nil); err != nil {
		return fmt.Errorf("adoption: apply %s: %w", config, err)
	}
	return nil
}

func verifyLAN(ctx context.Context, c configCaller, want string) error {
	var dump struct {
		Interface []struct {
			Name      string `json:"interface"`
			Up        bool   `json:"up"`
			Addresses []struct {
				Address string `json:"address"`
			} `json:"ipv4-address"`
		} `json:"interface"`
	}
	if err := c.Call(ctx, "network.interface", "dump", map[string]any{}, &dump); err != nil {
		return fmt.Errorf("adoption: cannot prove lan came up: %w", err)
	}
	for _, iface := range dump.Interface {
		if iface.Name != "lan" {
			continue
		}
		for _, addr := range iface.Addresses {
			if addr.Address == want && iface.Up {
				return nil
			}
		}
		return fmt.Errorf("adoption: lan did not come up with %s", want)
	}
	return fmt.Errorf("adoption: lan did not come up with %s", want)
}

func hostAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	host, _, _ := strings.Cut(raw, "/")
	if net.ParseIP(host) == nil {
		return ""
	}
	return host
}

func text(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case fmt.Stringer:
		return value.String()
	default:
		return ""
	}
}

func list(v any) []string {
	switch value := v.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return nil
		}
		return strings.Fields(value)
	case []any:
		var out []string
		for _, item := range value {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string(nil), value...)
	default:
		return nil
	}
}
