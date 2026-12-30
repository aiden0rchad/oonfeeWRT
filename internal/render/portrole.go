package render

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// LAN port roles, and the one foreign edit they are allowed to make.
//
// netifd's config parser (bridge_vlan_port_flags_parse) starts each member at
// BRVLAN_F_UNTAGGED. A '*' in the suffix sets BRVLAN_F_PVID. A 't' clears
// UNTAGGED. The letter 'u' is not read on the config path — only the hotplug
// parser treats it — so `lan2:u` and a bare `lan2` are both untagged, and
// `lan2:u*` is untagged with an explicit PVID. A port has one PVID: the last
// VLAN that marked it, otherwise the first VLAN where it is untagged.
//
// An access port of a VLAN above 1 is therefore written as `port:u*` on that
// VLAN and removed from every other panel VLAN. `:u` would drop the explicit
// PVID, and the next untagged membership (VLAN 1, if we failed to remove it)
// would own ingress. The token is always `:u*` so the access VLAN stays the
// PVID after we replace the list.
//
// VLAN 1 is not our section. The patch replaces only its ports list. It does
// not set vlan_filtering, does not move interface lan, and does not adopt the
// section. Only tokens recorded when removing a port may be restored.

type lanPortDecision struct {
	// Records maps a port to the exact VLAN 1 token removed for its access role.
	Records map[string]string
	// Access maps a LAN port to the site network it joins untagged. Ports
	// absent from the map are trunks and are tagged on every panel VLAN.
	Access map[string]int
	// Patch changes only the existing VLAN 1 membership, when it is editable.
	Patch *Patch
	// Omissions includes refused roles, deferred releases and movement cautions.
	Omissions []Omission
}

// bridgeVLANPorts is the ports list for one of our bridge-vlan sections.
//
// WAN is never a member, even if a board description also listed it under LAN.
// A nil access map is the default trunk: every LAN port is tagged.
func bridgeVLANPorts(caps *capability.Registry, access map[string]int, networkID int) []string {
	if caps == nil {
		return nil
	}
	out := make([]string, 0, len(caps.Ports.LAN))
	for _, port := range caps.Ports.LAN {
		if port == "" || port == caps.Ports.WAN {
			continue
		}
		if target, ok := access[port]; ok {
			if target != networkID {
				continue
			}
			out = append(out, port+":u*")
			continue
		}
		out = append(out, port+":t")
	}
	return out
}

func decideLANPortRoles(
	site model.Site, dev model.Device, caps *capability.Registry, existing Existing,
) lanPortDecision {
	decision := lanPortDecision{Access: map[string]int{}, Records: map[string]string{}}
	roles := portRolesFor(site, dev.ID)
	if caps == nil || caps.Ports.Bridge == "" {
		decision.Omissions = omittedPortRoles(roles, site, caps)
		return decision
	}
	bridge := caps.Ports.Bridge
	names := make([]string, 0, len(existing.In("network")))
	for name := range existing.In("network") {
		names = append(names, name)
	}
	sort.Strings(names)
	decision.Records = readLANRemovalRecords(existing, bridge, names)
	desired, omissions := applicableLANPortRoles(site, roles, caps, existing, names)
	decision.Omissions = omissions
	sections := vlan1SectionNames(existing, bridge)
	current, why := editableVLAN1Ports(caps, existing, sections)
	if why != "" {
		decision.keepAppliedLANPortRoles(roles, desired, existing, bridge, names, sections, why)
		return decision
	}
	tokens := tokenizePorts(current)
	tokens = decision.releaseLANPorts(tokens, desired, caps, existing, names)
	tokens = decision.moveLANAccessPorts(tokens, roles, desired, caps)
	if strings.Join(portTokens(tokens), " ") != strings.Join(current, " ") {
		decision.Patch = &Patch{
			Config: "network", Section: sections[0],
			Lists: map[string][]string{"ports": portTokens(tokens)},
		}
	}
	return decision
}

// Read all owned sections so records follow a port across network/VLAN moves.
func readLANRemovalRecords(existing Existing, bridge string, names []string) map[string]string {
	records := map[string]string{}
	for _, name := range names {
		vals := existing.In("network")[name]
		if vals[".type"] != "bridge-vlan" || vals["device"] != bridge || vals[OwnershipTag] != "1" {
			continue
		}
		if listed, _ := StoredAsList(vals, VLAN1PortsTag); !listed {
			continue
		}
		for _, token := range tokenizePorts(strings.Fields(vals[VLAN1PortsTag])) {
			if _, ok := records[token.name]; !ok {
				records[token.name] = token.raw
			}
		}
	}
	return records
}

func applicableLANPortRoles(
	site model.Site, roles []model.PortRole, caps *capability.Registry, existing Existing, names []string,
) (map[string]model.Network, []Omission) {
	bridge := caps.Ports.Bridge
	var omissions []Omission
	desired := map[string]model.Network{}
	for _, role := range roles {
		if role.Mode != model.PortRoleAccess {
			continue
		}
		net, ok := site.NetworkByID(role.NetworkID)
		if !ok || !net.Enabled || net.VLAN <= 1 {
			omissions = append(omissions, Omission{WLAN: role.Port,
				Reason: fmt.Sprintf("port %s was not made an access port: its network is missing, "+
					"disabled, or on VLAN 1. "+
					"It is treated as a trunk; VLAN 1 is restored only if a removal was recorded", role.Port)})
			continue
		}
		if !lanPortKnown(caps, role.Port) {
			omissions = append(omissions, Omission{WLAN: role.Port,
				Reason: fmt.Sprintf("port %q is not one of this device's known LAN ports. "+
					"WAN is never assigned here. Clear this role by choosing Trunk", role.Port)})
			continue
		}
		foreign := false
		for _, name := range names {
			vals := existing.In("network")[name]
			vid, _ := strconv.Atoi(strings.TrimSpace(vals["vlan"]))
			if vals[".type"] != "bridge-vlan" || vals["device"] != bridge || vals[OwnershipTag] == "1" || vid == 1 {
				continue
			}
			if portPresent(tokenizePorts(strings.Fields(vals["ports"])), role.Port) {
				omissions = append(omissions, Omission{WLAN: net.Name,
					Reason: fmt.Sprintf("port %s was not made an access port%s: "+
						"it belongs to operator-owned section %s "+
						"(VLAN %s). Remove that membership by hand first",
						role.Port, networkClause(net), name, vals["vlan"])})
				foreign = true
				break
			}
		}
		if foreign {
			continue
		}
		desired[role.Port] = net
	}
	return desired, omissions
}

func editableVLAN1Ports(
	caps *capability.Registry, existing Existing, sections []string,
) ([]string, string) {
	var current []string
	why := ""
	if !bridgeIsVLANAware(caps, existing) {
		why = "has no VLAN-aware LAN bridge this controller can edit"
	} else if len(sections) != 1 {
		why = "needs exactly one VLAN 1 bridge-vlan section, and this device has " + itoa(len(sections))
	} else {
		var listed bool
		current, listed = portsList(existing.In("network")[sections[0]])
		if !listed {
			// An option-shaped value is ignored by netifd. Do not turn ambiguous
			// management configuration into a working list as a side effect.
			why = "has a VLAN 1 bridge-vlan whose ports option is not a UCI list"
		}
	}
	return current, why
}

func (decision *lanPortDecision) keepAppliedLANPortRoles(
	roles []model.PortRole, desired map[string]model.Network, existing Existing,
	bridge string, names, sections []string, why string,
) {
	for _, role := range roles {
		net, ok := desired[role.Port]
		if !ok {
			continue
		}
		present, applied := false, false
		for _, name := range sections {
			ports := strings.Fields(existing.In("network")[name]["ports"])
			present = present || portPresent(tokenizePorts(ports), role.Port)
		}
		for _, name := range names {
			vals := existing.In("network")[name]
			if vals[".type"] != "bridge-vlan" || vals["device"] != bridge || vals[OwnershipTag] != "1" {
				continue
			}
			ports, listed := portsList(vals)
			for _, token := range tokenizePorts(ports) {
				applied = applied || (listed && token.name == role.Port && token.untagged)
			}
		}
		if !present && applied {
			decision.Access[role.Port] = net.ID
			continue
		}
		decision.Omissions = append(decision.Omissions, Omission{WLAN: net.Name,
			Reason: fmt.Sprintf("port %s was not made an access port%s: %s %s. No VLAN 1 patch was staged",
				role.Port, networkClause(net), bridge, why)})
	}
	for _, port := range sortedRecordPorts(decision.Records) {
		if _, ok := desired[port]; !ok {
			decision.Omissions = append(decision.Omissions, Omission{WLAN: port,
				Reason: fmt.Sprintf("port %s was not put back in VLAN 1: %s %s. "+
					"Restore its recorded token %s by hand if needed", port, bridge, why, decision.Records[port])})
		}
	}
}

func (decision *lanPortDecision) releaseLANPorts(
	tokens []bridgePort, desired map[string]model.Network, caps *capability.Registry, existing Existing, names []string,
) []bridgePort {
	bridge := caps.Ports.Bridge
	// Releases run first: a restored management member can make an access move safe.
	for _, port := range sortedRecordPorts(decision.Records) {
		if _, ok := desired[port]; ok {
			continue
		}
		record := tokenizePorts([]string{decision.Records[port]})[0]
		if section, vlan := foreignUntaggedLANPort(existing, bridge, port, names); record.untagged && section != "" {
			decision.Omissions = append(decision.Omissions, Omission{WLAN: port,
				Reason: fmt.Sprintf("port %s with recorded token %s is untagged in operator-owned "+
					"section %s (VLAN %s). VLAN 1 was left alone and the removal record was dropped",
					port, record.raw, section, vlan)})
			delete(decision.Records, port)
			continue
		}
		// A port the board no longer lists, or lists as WAN, is not put back: in
		// VLAN 1 it would pass for a management member on the next render. The
		// record waits for the port to return, or for un-adopt.
		if !portPresent(tokens, port) && !lanPortKnown(caps, port) {
			decision.Omissions = append(decision.Omissions, Omission{WLAN: port,
				Reason: fmt.Sprintf("port %s was not put back in VLAN 1: the device does not report it as a "+
					"LAN port. Its recorded token %s is kept", port, record.raw)})
			continue
		}
		if !portPresent(tokens, port) {
			tokens = append(tokens, record)
			source := "its access VLAN"
			for _, name := range names {
				vals := existing.In("network")[name]
				if vals[".type"] == "bridge-vlan" && vals["device"] == bridge && vals[OwnershipTag] == "1" &&
					portPresent(tokenizePorts(strings.Fields(vals[VLAN1PortsTag])), port) {
					source = "VLAN " + vals["vlan"]
					break
				}
			}
			decision.Omissions = append(decision.Omissions, Omission{Kind: KindCaution, WLAN: port,
				Reason: fmt.Sprintf("port %s leaves %s and joins VLAN 1 with its original token %s",
					port, source, decision.Records[port])})
		}
		delete(decision.Records, port)
	}
	return tokens
}

func (decision *lanPortDecision) moveLANAccessPorts(
	tokens []bridgePort, roles []model.PortRole, desired map[string]model.Network, caps *capability.Registry,
) []bridgePort {
	for _, role := range roles {
		port := role.Port
		net, ok := desired[port]
		if !ok {
			continue
		}

		if portPresent(tokens, port) {
			next := withoutPort(tokens, port)
			if countUntagged(next, caps) == 0 {
				decision.Omissions = append(decision.Omissions, Omission{WLAN: net.Name,
					Reason: fmt.Sprintf("port %s was not made an access port%s: it would leave VLAN 1, the "+
						"management LAN, with no untagged port that this device reports. "+
						"Leave another LAN port untagged on VLAN 1 first", port, networkClause(net))})
				delete(decision.Records, port)
				continue
			}
			for _, token := range tokens {
				if token.name == port {
					decision.Records[port] = token.raw
					break
				}
			}
			tokens = next
			decision.Omissions = append(decision.Omissions, Omission{Kind: KindCaution, WLAN: port,
				Reason: fmt.Sprintf("port %s leaves VLAN 1 and joins %s (VLAN %d). "+
					"If this port is this device's own uplink or leads to another managed device, "+
					"that device loses its management connection", port, net.Name, net.VLAN)})
		}
		decision.Access[port] = net.ID
	}
	return tokens
}

func foreignUntaggedLANPort(existing Existing, bridge, port string, names []string) (string, string) {
	for _, name := range names {
		vals := existing.In("network")[name]
		vid, _ := strconv.Atoi(strings.TrimSpace(vals["vlan"]))
		if vals[".type"] != "bridge-vlan" || vals["device"] != bridge || vals[OwnershipTag] == "1" || vid == 1 {
			continue
		}
		// netifd ignores an option-shaped ports value, so it is no membership.
		members, _ := portsList(vals)
		for _, member := range tokenizePorts(members) {
			if member.name == port && member.untagged {
				return name, vals["vlan"]
			}
		}
	}
	return "", ""
}

// A deferred release must outlive renames and network removal. Keep its record
// on one emitted section, or keep the old carrier until the port can go back.
func (decision *lanPortDecision) preserveRecords(doc *Doc, existing Existing, caps *capability.Registry) {
	var names []string
	for name, vals := range existing.In("network") {
		if vals[".type"] == "bridge-vlan" && vals[OwnershipTag] == "1" {
			if _, ok := vals[VLAN1PortsTag]; ok {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	bridge := ""
	if caps != nil {
		bridge = caps.Ports.Bridge
	}
	emitted := map[string]bool{}
	for _, sec := range doc.Sections {
		emitted[sec.Config+"."+sec.Name] = true
	}
	for _, name := range names {
		vals := existing.In("network")[name]
		if emitted["network."+name] && vals["device"] != bridge {
			decision.Omissions = append(decision.Omissions, Omission{WLAN: name, Kind: KindCaution,
				Reason: fmt.Sprintf("network.%s moves from bridge %s to %s and loses its VLAN 1 removal records. "+
					"Put these entries back in VLAN 1 of %s by hand: %s",
					name, vals["device"], bridge, vals["device"], vals[VLAN1PortsTag])})
		} else if bridge == "" || vals["device"] != bridge {
			doc.Retain = append(doc.Retain, SectionRef{Config: "network", Name: name})
			decision.Omissions = append(decision.Omissions, Omission{WLAN: name, Kind: KindUndetermined,
				Reason: fmt.Sprintf("this device does not report bridge %s as its LAN bridge; network.%s was "+
					"retained to preserve its VLAN 1 removal records: %s", vals["device"], name, vals[VLAN1PortsTag])})
		}
	}
	if bridge == "" || len(decision.Records) == 0 {
		return
	}
	carrier := -1
	for i, sec := range doc.Sections {
		if sec.Config == "network" && sec.Type == "bridge-vlan" && sec.Values[OwnershipTag] == "1" &&
			sec.Values["device"] == bridge &&
			(carrier < 0 || sec.Name < doc.Sections[carrier].Name) {
			carrier = i
		}
	}
	if carrier >= 0 {
		sec := &doc.Sections[carrier]
		for _, port := range sortedRecordPorts(decision.Records) {
			sec.Lists[VLAN1PortsTag] = append(sec.Lists[VLAN1PortsTag], decision.Records[port])
		}
		return
	}
	// No VLAN of ours is left to carry them. Keep each old section, but only
	// with the ports still waiting: one that went back to VLAN 1 must leave.
	for _, name := range names {
		vals := existing.In("network")[name]
		if vals["device"] != bridge {
			continue
		}
		lists := map[string][]string{}
		for _, token := range tokenizePorts(strings.Fields(vals[VLAN1PortsTag])) {
			if _, pending := decision.Records[token.name]; pending {
				lists[VLAN1PortsTag] = append(lists[VLAN1PortsTag], token.raw)
				delete(decision.Records, token.name)
			}
		}
		if len(lists) == 0 {
			continue
		}
		members, _ := portsList(vals)
		for _, member := range tokenizePorts(members) {
			if portPresent(tokenizePorts(lists[VLAN1PortsTag]), member.name) {
				lists["ports"] = append(lists["ports"], member.raw)
			}
		}
		doc.Sections = append(doc.Sections, Section{
			Config: "network", Type: "bridge-vlan", Name: name,
			Values: map[string]string{
				"device": bridge, "vlan": vals["vlan"], "local": "1", OwnershipTag: "1",
			},
			Lists: lists, Manages: []string{"ports"},
		})
	}
}

func sortedRecordPorts(records map[string]string) []string {
	ports := make([]string, 0, len(records))
	for port := range records {
		ports = append(ports, port)
	}
	sort.Strings(ports)
	return ports
}

func portRolesFor(site model.Site, deviceID int64) []model.PortRole {
	var out []model.PortRole
	for _, role := range site.PortRoles {
		if role.DeviceID == deviceID {
			out = append(out, role)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

func lanPortsOf(caps *capability.Registry) []string {
	if caps == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, port := range caps.Ports.LAN {
		if port == "" || port == caps.Ports.WAN || seen[port] {
			continue
		}
		seen[port] = true
		out = append(out, port)
	}
	return out
}

func lanPortKnown(caps *capability.Registry, port string) bool {
	for _, lan := range lanPortsOf(caps) {
		if lan == port {
			return true
		}
	}
	return false
}

func vlan1SectionNames(existing Existing, bridge string) []string {
	var names []string
	for name, vals := range existing.In("network") {
		if vals[".type"] != "bridge-vlan" || vals["device"] != bridge {
			continue
		}
		vid, err := strconv.Atoi(strings.TrimSpace(vals["vlan"]))
		if err != nil || vid != 1 {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// portsList returns the ports list only when the device recorded it as a UCI
// list. An option-shaped value flattens to the same text and netifd ignores it.
func portsList(vals map[string]string) ([]string, bool) {
	isList, known := StoredAsList(vals, "ports")
	if !known || !isList {
		return nil, false
	}
	raw := strings.TrimSpace(vals["ports"])
	if raw == "" {
		return []string{}, true
	}
	return strings.Fields(raw), true
}

type bridgePort struct {
	raw      string
	name     string
	untagged bool
}

func tokenizePorts(raws []string) []bridgePort {
	out := make([]bridgePort, 0, len(raws))
	for _, raw := range raws {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		name, flags, _ := strings.Cut(raw, ":")
		if name == "" {
			continue
		}
		// 't' is the only config-path flag that clears untagged. Anything we
		// cannot classify stays untagged so it still counts as a management
		// member and is harder to delete by accident.
		out = append(out, bridgePort{
			raw: raw, name: name, untagged: !strings.Contains(flags, "t"),
		})
	}
	return out
}

func portPresent(tokens []bridgePort, name string) bool {
	for _, token := range tokens {
		if token.name == name {
			return true
		}
	}
	return false
}

func withoutPort(tokens []bridgePort, name string) []bridgePort {
	out := make([]bridgePort, 0, len(tokens))
	for _, token := range tokens {
		if token.name == name {
			continue
		}
		out = append(out, token)
	}
	return out
}

// countUntagged counts the untagged members the board reports, its WAN port
// included: an access point's uplink may be in the LAN bridge. Another name may
// be a port the device no longer has, so it does not vouch for management.
func countUntagged(tokens []bridgePort, caps *capability.Registry) int {
	n := 0
	for _, token := range tokens {
		if token.untagged && (token.name == caps.Ports.WAN || lanPortKnown(caps, token.name)) {
			n++
		}
	}
	return n
}

func portTokens(tokens []bridgePort) []string {
	out := make([]string, 0, len(tokens))
	for _, token := range tokens {
		out = append(out, token.raw)
	}
	return out
}

func omittedPortRoles(roles []model.PortRole, site model.Site, caps *capability.Registry) []Omission {
	bridge := "its bridge"
	if caps != nil && caps.Ports.Bridge != "" {
		bridge = caps.Ports.Bridge
	}
	var out []Omission
	for _, role := range roles {
		if role.Mode != model.PortRoleAccess {
			continue
		}
		net, _ := site.NetworkByID(role.NetworkID)
		out = append(out, Omission{
			WLAN: portRoleLabel(net, role.Port),
			Reason: fmt.Sprintf("port %s was not made an access port%s: this device has no VLAN-aware "+
				"LAN bridge this controller can edit without turning filtering on or inventing port names. "+
				"The port stays a trunk and nothing was staged for this role",
				role.Port, networkClause(net)),
		})
	}
	if len(out) == 0 && bridge != "" {
		return nil
	}
	return out
}

func portRoleLabel(net model.Network, port string) string {
	if net.Name != "" {
		return net.Name
	}
	return port
}

func networkClause(net model.Network) string {
	if net.Name == "" {
		return ""
	}
	if net.VLAN > 0 {
		return fmt.Sprintf(" of %s (VLAN %d)", net.Name, net.VLAN)
	}
	return fmt.Sprintf(" of %s", net.Name)
}
