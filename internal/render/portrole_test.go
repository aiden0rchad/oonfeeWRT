package render

import (
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

func vlan1WithPorts(ports string) Existing {
	existing := vlanAware()
	existing.Configs["network"]["their_bv1"]["ports"] = ports
	existing.Configs["network"]["their_bv1"][ListsKey] = "ports"
	return existing
}

func accessSite(roles ...model.PortRole) model.Site {
	return model.Site{
		UUID: "abc",
		Networks: []model.Network{
			{ID: 1, Name: "Dom", VLAN: 50, CIDR: "192.168.50.1/24", Zone: "dom", Enabled: true},
			{ID: 2, Name: "Internal", VLAN: 60, CIDR: "192.168.60.1/24", Zone: "internal", Enabled: true},
		},
		PortRoles: roles,
	}
}

func gateway() model.Device { return model.Device{ID: 7, Role: model.RoleGateway} }

func TestDefaultTrunkDoesNotRewriteVLAN1(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2 lan3")
	doc, rep, err := Render(accessSite(), gateway(), netCaps(), existing)
	if err != nil || rep.HasConflicts() {
		t.Fatalf("render: %v conflicts=%+v", err, rep.Conflicts)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:t lan3:t lan4:t" {
		t.Fatalf("Dom ports = %q, want every LAN port tagged", got)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("default trunk edited VLAN 1: %+v", doc.Patches)
	}
	for _, op := range doc.Plan(existing).Ops {
		if op.Section == "their_bv1" || op.Section == "lan" || op.Values["vlan_filtering"] != "" {
			t.Fatalf("default trunk produced %s %s %+v", op.Kind, op.Section, op.Values)
		}
	}
}

func TestAccessPortIsUntaggedOnItsVLANOnly(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2 lan3")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), existing)
	if err != nil || rep.HasConflicts() || len(rep.Omissions) != 1 || rep.Omissions[0].Kind != KindCaution {
		t.Fatalf("render: %v conflicts=%+v omissions=%+v", err, rep.Conflicts, rep.Omissions)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:u* lan3:t lan4:t" {
		t.Fatalf("Dom ports = %q, want lan2 untagged and primary", got)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv60"].Lists["ports"], " "); got != "lan1:t lan3:t lan4:t" {
		t.Fatalf("Internal ports = %q, want lan2 absent", got)
	}
	if doc.Patches == nil || len(doc.Patches) != 1 {
		t.Fatalf("patches = %+v", doc.Patches)
	}
	patch := doc.Patches[0]
	if patch.Config != "network" || patch.Section != "their_bv1" || len(patch.Values) != 0 {
		t.Fatalf("VLAN 1 patch rewrote more than membership: %+v", patch)
	}
	if got := strings.Join(patch.Lists["ports"], " "); got != "lan1:u* lan3" {
		t.Fatalf("VLAN 1 ports = %q, want lan2 removed and the other tokens kept", got)
	}
	var staged bool
	for _, op := range doc.Plan(existing).Ops {
		if op.Config == "network" && op.Section == "lan" {
			t.Fatal("access role moved or edited interface lan")
		}
		// Owned bridge-vlan sections set device and local. The foreign patch
		// must not: those options identify VLAN 1 and the CPU port.
		if op.Patch && (op.Values["vlan_filtering"] != "" || op.Values["device"] != "" || op.Values["local"] != "") {
			t.Fatalf("access role wrote %s %s %+v", op.Section, op.Option, op.Values)
		}
		if op.Section == "their_bv1" && op.Kind == applyengine.OpSet && op.Patch {
			if got := strings.Join(op.Lists["ports"], " "); got != "lan1:u* lan3" {
				t.Fatalf("staged VLAN 1 ports = %q", got)
			}
			if op.Values[OwnershipTag] != "" || len(op.Values) != 0 {
				t.Fatalf("VLAN 1 patch claimed the section: %+v", op.Values)
			}
			staged = true
		}
	}
	if !staged {
		t.Fatal("VLAN 1 membership change was not staged")
	}
}

func TestAccessOnAnotherDeviceDoesNotChangeThisOne(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2 lan3")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 8, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), existing)
	if err != nil || len(rep.Omissions) != 0 || len(doc.Patches) != 0 {
		t.Fatalf("err=%v omissions=%+v patches=%+v", err, rep.Omissions, doc.Patches)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:t lan3:t lan4:t" {
		t.Fatalf("ports = %q", got)
	}
}

func TestAccessRefusesToRemoveLastUntaggedVLAN1Port(t *testing.T) {
	existing := vlan1WithPorts("lan2")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), existing)
	if err != nil || rep.HasConflicts() {
		t.Fatalf("render: %v %+v", err, rep.Conflicts)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("refused role still edited VLAN 1: %+v", doc.Patches)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:t lan3:t lan4:t" {
		t.Fatalf("refused access still untagged the port: %q", got)
	}
	if len(rep.Omissions) != 1 || !strings.Contains(rep.Omissions[0].Reason, "with no untagged port") {
		t.Fatalf("omissions = %+v", rep.Omissions)
	}
}

func TestAccessKeepsEarlierPortsWhenALaterOneWouldEmptyVLAN1(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2")
	doc, rep, err := Render(accessSite(
		model.PortRole{DeviceID: 7, Port: "lan1", Mode: model.PortRoleAccess, NetworkID: 1},
		model.PortRole{DeviceID: 7, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 2},
	), gateway(), netCaps(), existing)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(doc.Patches[0].Lists["ports"], " "); got != "lan2" {
		t.Fatalf("VLAN 1 ports = %q, want lan1 removed and lan2 kept", got)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); !strings.Contains(got, "lan1:u*") || strings.Contains(got, "lan2:u*") {
		t.Fatalf("Dom ports = %q", got)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv60"].Lists["ports"], " "); strings.Contains(got, "lan2:u*") || !strings.Contains(got, "lan2:t") {
		t.Fatalf("Internal ports = %q, want lan2 still tagged", got)
	}
	if len(rep.Omissions) != 2 || rep.Omissions[0].Kind != KindCaution || !strings.Contains(rep.Omissions[1].Reason, "lan2") {
		t.Fatalf("omissions = %+v", rep.Omissions)
	}
}

func TestTrunkNeverAddsAnUnrecordedVLAN1Member(t *testing.T) {
	existing := vlan1WithPorts("lan1:u*")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleTrunk,
	}), gateway(), netCaps(), existing)
	if err != nil || len(rep.Omissions) != 0 {
		t.Fatalf("err=%v omissions=%+v", err, rep.Omissions)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("unrecorded trunk changed VLAN 1: %+v", doc.Patches)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:t lan3:t lan4:t" {
		t.Fatalf("trunk port was not tagged on the panel VLAN: %q", got)
	}
}

func TestExplicitTrunkDoesNotRewriteAnExistingUntaggedToken(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2 lan3")
	doc, _, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleTrunk,
	}), gateway(), netCaps(), existing)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("explicit trunk rewrote VLAN 1: %+v", doc.Patches)
	}
}

func TestAccessIsOmittedWhenVLAN1PortsAreNotAList(t *testing.T) {
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), vlanAware())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("unknown ports shape was still patched: %+v", doc.Patches)
	}
	if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); got != "lan1:t lan2:t lan3:t lan4:t" {
		t.Fatalf("ports = %q", got)
	}
	if len(rep.Omissions) != 1 || !strings.Contains(rep.Omissions[0].Reason, "not a UCI list") {
		t.Fatalf("omissions = %+v", rep.Omissions)
	}
}

func TestWANPortRoleIsNeverApplied(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2 lan3")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "wan", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), existing)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Patches) != 0 {
		t.Fatalf("WAN role edited VLAN 1: %+v", doc.Patches)
	}
	if len(rep.Omissions) != 1 || !strings.Contains(rep.Omissions[0].Reason, "WAN") {
		t.Fatalf("omissions = %+v", rep.Omissions)
	}
}

func TestTaggedVLAN1MemberCanLeaveWithoutCountingAsManagement(t *testing.T) {
	existing := vlan1WithPorts("lan1:u* lan2:t")
	doc, rep, err := Render(accessSite(model.PortRole{
		DeviceID: 7, Port: "lan2", Mode: model.PortRoleAccess, NetworkID: 1,
	}), gateway(), netCaps(), existing)
	if err != nil || len(rep.Omissions) != 1 || rep.Omissions[0].Kind != KindCaution {
		t.Fatalf("err=%v omissions=%+v", err, rep.Omissions)
	}
	if got := strings.Join(doc.Patches[0].Lists["ports"], " "); got != "lan1:u*" {
		t.Fatalf("VLAN 1 ports = %q", got)
	}
}

func renderPorts(t *testing.T, site model.Site, existing Existing) (Doc, Report) {
	t.Helper()
	doc, rep, err := Render(site, gateway(), netCaps(), existing)
	if err != nil || rep.HasConflicts() {
		t.Fatalf("render: %v conflicts=%+v", err, rep.Conflicts)
	}
	return doc, rep
}

func appliedPorts(existing Existing, doc Doc) Existing {
	existing = materializeDoc(existing, doc)
	for _, patch := range doc.Patches {
		for key, list := range patch.Lists {
			existing.Configs[patch.Config][patch.Section][key] = strings.Join(list, " ")
			existing.Configs[patch.Config][patch.Section][ListsKey] = key
		}
	}
	return existing
}

func TestAccessReleaseRestoresOnlyTheExactRecordedToken(t *testing.T) {
	for _, token := range []string{"lan4:u*", "lan4:t", "lan4"} {
		t.Run(token, func(t *testing.T) {
			site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
			existing := vlan1WithPorts("lan1 " + token)
			doc, rep := renderPorts(t, site, existing)
			if len(rep.Omissions) != 1 || rep.Omissions[0].Kind != KindCaution || !strings.Contains(rep.Omissions[0].Reason, "loses its management connection") {
				t.Fatalf("caution=%+v", rep.Omissions)
			}
			if got := sectionsIn(doc, "network")["oowrt_bv50"].Lists[VLAN1PortsTag]; len(got) != 1 || got[0] != token {
				t.Fatalf("record=%v", got)
			}
			existing = appliedPorts(existing, doc)
			doc, rep = renderPorts(t, site, existing)
			if ops := doc.Plan(existing).Ops; len(ops) != 0 {
				t.Fatalf("second render=%+v", ops)
			}
			if len(rep.Omissions) != 0 {
				t.Fatalf("unchanged render cautions=%+v", rep.Omissions)
			}
			site.PortRoles = nil
			doc, rep = renderPorts(t, site, existing)
			if got := strings.Join(doc.Patches[0].Lists["ports"], " "); got != "lan1 "+token {
				t.Fatalf("restored=%q", got)
			}
			if len(rep.Omissions) != 1 || rep.Omissions[0].Kind != KindCaution {
				t.Fatalf("release=%+v", rep.Omissions)
			}
			foundDelete := false
			for _, op := range doc.Plan(existing).Ops {
				if op.Section == "oowrt_bv50" && op.Option == VLAN1PortsTag && op.Kind == applyengine.OpDelete {
					foundDelete = true
				}
			}
			if !foundDelete {
				t.Fatal("stale list record was not deleted")
			}
			existing = appliedPorts(existing, doc)
			doc, _ = renderPorts(t, site, existing)
			if len(doc.Plan(existing).Ops) != 0 {
				t.Fatal("release was not idempotent")
			}
		})
	}
}

func TestAccessWithoutVLAN1MembershipHasNoRecord(t *testing.T) {
	site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
	existing := vlan1WithPorts("lan1")
	doc, rep := renderPorts(t, site, existing)
	if len(doc.Patches) != 0 || len(rep.Omissions) != 0 || len(sectionsIn(doc, "network")["oowrt_bv50"].Lists[VLAN1PortsTag]) != 0 {
		t.Fatalf("unexpected edits: %+v %+v", doc.Patches, rep.Omissions)
	}
	existing = appliedPorts(existing, doc)
	site.PortRoles = []model.PortRole{{DeviceID: 7, Port: "lan4", Mode: model.PortRoleTrunk}}
	doc, _ = renderPorts(t, site, existing)
	if len(doc.Patches) != 0 {
		t.Fatalf("unrecorded release=%+v", doc.Patches)
	}
}

func TestRemovalRecordFollowsNetworkAndVLANChanges(t *testing.T) {
	for _, changeVLAN := range []bool{false, true} {
		t.Run(map[bool]string{false: "move network", true: "change VLAN"}[changeVLAN], func(t *testing.T) {
			site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
			existing := vlan1WithPorts("lan1 lan4:t")
			doc, _ := renderPorts(t, site, existing)
			existing = appliedPorts(existing, doc)
			if changeVLAN {
				site.Networks = site.Networks[:1]
				site.Networks[0].VLAN = 60
			} else {
				site.PortRoles[0].NetworkID = 2
			}
			doc, _ = renderPorts(t, site, existing)
			got := sectionsIn(doc, "network")["oowrt_bv60"].Lists[VLAN1PortsTag]
			if len(got) != 1 || got[0] != "lan4:t" {
				t.Fatalf("record=%v", got)
			}
			existing = appliedPorts(existing, doc)
			// Plan application deletes the old section when the VLAN number changes.
			if changeVLAN {
				delete(existing.Configs["network"], "oowrt_bv50")
			}
			site.PortRoles = nil
			doc, _ = renderPorts(t, site, existing)
			if got := strings.Join(doc.Patches[0].Lists["ports"], " "); got != "lan1 lan4:t" {
				t.Fatalf("release=%s", got)
			}
		})
	}
}

func TestAccessRefusesForeignMembershipAndAllTaggedManagement(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		existing := vlan1WithPorts("lan1:t lan4:t")
		reason := "with no untagged port"
		if foreign {
			existing = vlan1WithPorts("lan1 lan4")
			existing.Configs["network"]["guest_manual"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "10", "ports": "lan4:t", ListsKey: "ports"}
			reason = "guest_manual (VLAN 10)"
		}
		site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
		doc, rep := renderPorts(t, site, existing)
		if len(doc.Patches) != 0 || len(rep.Omissions) != 1 || !strings.Contains(rep.Omissions[0].Reason, reason) {
			t.Fatalf("patch=%+v omission=%+v", doc.Patches, rep.Omissions)
		}
	}
}

func TestAppliedAccessSurvivesUneditableVLAN1(t *testing.T) {
	for _, shape := range []string{"zero", "two", "option"} {
		t.Run(shape, func(t *testing.T) {
			site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
			existing := vlan1WithPorts("lan1 lan4")
			doc, _ := renderPorts(t, site, existing)
			existing = appliedPorts(existing, doc)
			switch shape {
			case "zero":
				delete(existing.Configs["network"], "their_bv1")
			case "two":
				existing.Configs["network"]["another_bv1"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "1", "ports": "lan2", ListsKey: "ports"}
			case "option":
				delete(existing.Configs["network"]["their_bv1"], ListsKey)
			}
			doc, rep := renderPorts(t, site, existing)
			if len(doc.Patches) != 0 || len(rep.Omissions) != 0 {
				t.Fatalf("patches=%+v omissions=%+v", doc.Patches, rep.Omissions)
			}
			if got := strings.Join(sectionsIn(doc, "network")["oowrt_bv50"].Lists["ports"], " "); !strings.Contains(got, "lan4:u*") {
				t.Fatalf("access retagged: %s", got)
			}
			site.PortRoles = nil
			doc, rep = renderPorts(t, site, existing)
			if len(doc.Patches) != 0 || len(rep.Omissions) != 1 || !strings.Contains(rep.Omissions[0].Reason, "not put back") {
				t.Fatalf("release=%+v %+v", doc.Patches, rep.Omissions)
			}
		})
	}
}

func TestReleaseRunsBeforeLastUntaggedCheck(t *testing.T) {
	existing := vlan1WithPorts("lan1")
	existing.Configs["network"]["oowrt_bv50"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "50", OwnershipTag: "1", "ports": "lan3:u*", VLAN1PortsTag: "lan3", ListsKey: "ports " + VLAN1PortsTag}
	site := accessSite(model.PortRole{DeviceID: 7, Port: "lan1", Mode: model.PortRoleAccess, NetworkID: 1})
	doc, rep := renderPorts(t, site, existing)
	if len(doc.Patches) != 1 || strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan3" || len(rep.Omissions) != 2 {
		t.Fatalf("patch=%+v omissions=%+v", doc.Patches, rep.Omissions)
	}
}

func TestInvalidAccessNetworkReleasesRecordedPort(t *testing.T) {
	for _, invalid := range []string{"missing", "disabled", "VLAN 1"} {
		t.Run(invalid, func(t *testing.T) {
			site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
			existing := vlan1WithPorts("lan1 lan4:t")
			doc, _ := renderPorts(t, site, existing)
			existing = appliedPorts(existing, doc)
			switch invalid {
			case "missing":
				site.Networks = site.Networks[1:]
			case "disabled":
				site.Networks[0].Enabled = false
			case "VLAN 1":
				site.Networks[0].VLAN = 1
			}
			decision := decideLANPortRoles(site, gateway(), netCaps(), existing)
			if decision.Patch == nil || strings.Join(decision.Patch.Lists["ports"], " ") != "lan1 lan4:t" || len(decision.Access) != 0 {
				t.Fatalf("decision=%+v", decision)
			}
			if len(decision.Omissions) != 2 || decision.Omissions[1].Kind != KindCaution {
				t.Fatalf("omissions=%+v", decision.Omissions)
			}
			for _, omission := range decision.Omissions {
				if strings.Contains(omission.Reason, "Nothing was staged") {
					t.Fatalf("false omission: %+v", omission)
				}
			}
		})
	}
}

func TestRefusedAccessReleasesItsRemovalRecord(t *testing.T) {
	site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
	existing := vlan1WithPorts("lan1 lan4")
	doc, _ := renderPorts(t, site, existing)
	existing = appliedPorts(existing, doc)
	existing.Configs["network"]["manual10"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "10", "ports": "lan4:t", ListsKey: "ports"}
	doc, rep := renderPorts(t, site, existing)
	if len(doc.Patches) != 1 || strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1 lan4" || len(rep.Omissions) != 2 {
		t.Fatalf("patch=%+v omissions=%+v", doc.Patches, rep.Omissions)
	}
}

func TestNetworkWithoutWiredPortsConvergesThroughPlan(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "stale"}[stale], func(t *testing.T) {
			existing := vlan1WithPorts("wan lan1 lan2 lan3 lan4") // an access point with its uplink in the bridge
			site := accessSite()
			if stale {
				doc, _ := renderPorts(t, site, existing)
				existing = applyOps(existing, doc.Plan(existing).Ops)
			}
			for _, port := range lanPortsOf(netCaps()) {
				site.PortRoles = append(site.PortRoles, model.PortRole{
					DeviceID: 7, Port: port, Mode: model.PortRoleAccess, NetworkID: 1,
				})
			}
			doc, rep := renderPorts(t, site, existing)
			plan := doc.Plan(existing)
			deleted := false
			for _, op := range plan.Ops {
				for option, list := range op.Lists {
					if len(list) == 0 {
						t.Fatalf("empty list in plan: %s %+v", option, op)
					}
				}
				deleted = deleted || (op.Section == "oowrt_bv60" && op.Option == "ports" &&
					op.Kind == applyengine.OpDelete)
			}
			if stale && !deleted {
				t.Fatal("stale ports list was not deleted")
			}
			sawOmission := false
			for _, omission := range rep.Omissions {
				sawOmission = sawOmission || (omission.WLAN == "Internal" &&
					strings.Contains(omission.Reason, "no wired port"))
			}
			if !sawOmission {
				t.Fatalf("omissions=%+v", rep.Omissions)
			}
			existing = applyOps(existing, plan.Ops)
			doc, _ = renderPorts(t, site, existing)
			if ops := doc.Plan(existing).Ops; len(ops) != 0 {
				t.Fatalf("second plan=%+v", ops)
			}
		})
	}
}

func TestReleaseRespectsForeignUntaggedUse(t *testing.T) {
	for _, record := range []string{"lan4", "lan4:u*", "lan4:t"} {
		for _, membership := range []string{"lan4:u*", "lan4:t"} {
			for _, saved := range []bool{false, true} {
				name := record + "/" + membership + "/" + map[bool]string{false: "cleared", true: "saved"}[saved]
				t.Run(name, func(t *testing.T) {
					site := accessSite(model.PortRole{
						DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1,
					})
					existing := vlan1WithPorts("lan1 " + record)
					doc, _ := renderPorts(t, site, existing)
					existing = applyOps(existing, doc.Plan(existing).Ops)
					existing.Configs["network"]["manual10"] = map[string]string{
						".type": "bridge-vlan", "device": "br-lan", "vlan": "10",
						"ports": membership, ListsKey: "ports",
					}
					if !saved {
						site.PortRoles = nil
					}
					doc, rep := renderPorts(t, site, existing)
					leaveAlone := record != "lan4:t" && membership != "lan4:t"
					if leaveAlone {
						if len(doc.Patches) != 0 {
							t.Fatalf("foreign untagged port joined VLAN 1: %+v", doc.Patches)
						}
						sawNote := false
						for _, omission := range rep.Omissions {
							sawNote = sawNote || (strings.Contains(omission.Reason, "VLAN 1 was left alone") &&
								strings.Contains(omission.Reason, record) &&
								strings.Contains(omission.Reason, "manual10 (VLAN 10)"))
						}
						if !sawNote {
							t.Fatalf("omissions=%+v", rep.Omissions)
						}
					} else if len(doc.Patches) != 1 ||
						strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1 "+record {
						t.Fatalf("safe release=%+v", doc.Patches)
					}
					existing = applyOps(existing, doc.Plan(existing).Ops)
					for _, vals := range existing.In("network") {
						if strings.Contains(vals[VLAN1PortsTag], "lan4") {
							t.Fatalf("released record remains: %v", vals)
						}
					}
				})
			}
		}
	}
}

func TestDeferredRemovalRecordSurvivesNetworkChanges(t *testing.T) {
	for _, change := range []string{"renumber", "delete", "disable", "none"} {
		t.Run(change, func(t *testing.T) {
			site := accessSite(model.PortRole{
				DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1,
			})
			existing := vlan1WithPorts("lan1 lan4:u*")
			doc, _ := renderPorts(t, site, existing)
			existing = applyOps(existing, doc.Plan(existing).Ops)
			delete(existing.Configs["network"]["their_bv1"], ListsKey)
			site.PortRoles = nil
			switch change {
			case "renumber":
				site.Networks[0].VLAN = 70
			case "delete":
				site.Networks = site.Networks[1:]
			case "disable":
				site.Networks[0].Enabled = false
			case "none":
				site.Networks = nil
			}
			doc, rep := renderPorts(t, site, existing)
			if len(doc.Patches) != 0 {
				t.Fatal("uneditable VLAN 1 was patched")
			}
			sawOmission := false
			for _, omission := range rep.Omissions {
				sawOmission = sawOmission || strings.Contains(omission.Reason, "not put back")
			}
			if !sawOmission {
				t.Fatalf("omissions=%+v", rep.Omissions)
			}
			ops := append(doc.Plan(existing).Ops, doc.Prune(existing)...)
			existing = applyOps(existing, ops)
			carriers := 0
			for name, vals := range existing.In("network") {
				if vals[VLAN1PortsTag] == "lan4:u*" {
					carriers++
					want := "oowrt_bv60"
					if change == "none" {
						want = "oowrt_bv50"
					}
					if name != want {
						t.Fatalf("carrier=%s, want %s", name, want)
					}
				}
			}
			if carriers != 1 {
				t.Fatalf("record carriers=%d", carriers)
			}
			existing.Configs["network"]["their_bv1"][ListsKey] = "ports"
			doc, _ = renderPorts(t, site, existing)
			if len(doc.Patches) != 1 ||
				strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1 lan4:u*" {
				t.Fatalf("deferred release=%+v", doc.Patches)
			}
		})
	}
}

func TestUnknownBridgeRetainsRemovalRecordsWithoutDesiredNetworks(t *testing.T) {
	for _, noCaps := range []bool{false, true} {
		existing := vlan1WithPorts("lan1")
		existing.Configs["network"]["oowrt_bv50"] = map[string]string{
			".type": "bridge-vlan", "device": "br-lan", "vlan": "50", OwnershipTag: "1",
			"ports": "lan4:u*", VLAN1PortsTag: "lan4:u*", ListsKey: "ports " + VLAN1PortsTag,
		}
		caps := netCaps()
		caps.Ports.Bridge = ""
		if noCaps {
			caps = nil
		}
		doc, rep, err := Render(model.Site{UUID: "abc"}, gateway(), caps, existing)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range doc.Prune(existing) {
			if op.Section == "oowrt_bv50" {
				t.Fatal("unknown bridge lost its removal record")
			}
		}
		sawOmission := false
		for _, omission := range rep.Omissions {
			sawOmission = sawOmission || (strings.Contains(omission.Reason, "does not report bridge") &&
				strings.Contains(omission.Reason, "lan4:u*"))
		}
		if !sawOmission {
			t.Fatalf("omissions=%+v", rep.Omissions)
		}
	}
}

// A port the board stopped listing is not put back, on this render or a later
// one: in VLAN 1 it would pass for the untagged member that lets the last real
// port leave. Its record waits until the port returns.
func TestRecordOfAnUnlistedPortWaitsForThePort(t *testing.T) {
	for _, test := range []struct {
		name string
		wan  string
	}{{name: "gone"}, {name: "now WAN", wan: "lan3"}} {
		t.Run(test.name, func(t *testing.T) {
			site := accessSite(model.PortRole{DeviceID: 7, Port: "lan3", Mode: model.PortRoleAccess, NetworkID: 1})
			render := func(caps *capability.Registry, existing Existing) (Doc, Report) {
				t.Helper()
				doc, rep, err := Render(site, gateway(), caps, existing)
				if err != nil || rep.HasConflicts() {
					t.Fatalf("render: %v %+v", err, rep.Conflicts)
				}
				return doc, rep
			}
			existing := vlan1WithPorts("lan1:u* lan3:u*")
			doc, _ := render(netCaps(), existing)
			existing = appliedPorts(existing, doc)

			caps := netCaps()
			caps.Ports.LAN = []string{"lan1"}
			if test.wan != "" {
				caps.Ports.WAN = test.wan
			}
			site.PortRoles = []model.PortRole{{DeviceID: 7, Port: "lan1", Mode: model.PortRoleAccess, NetworkID: 1}}
			for i := range 2 {
				doc, rep := render(caps, existing)
				if len(doc.Patches) != 0 {
					t.Fatalf("render %d changed VLAN 1: %+v", i, doc.Patches)
				}
				if i == 1 && len(doc.Plan(existing).Ops) != 0 {
					t.Fatalf("second render=%+v", doc.Plan(existing).Ops)
				}
				named := false
				for _, omission := range rep.Omissions {
					named = named || strings.Contains(omission.Reason, "lan3:u*")
				}
				if !named {
					t.Fatalf("render %d does not name the kept token: %+v", i, rep.Omissions)
				}
				existing = appliedPorts(existing, doc)
			}
			site.PortRoles = nil
			doc, _ = render(netCaps(), existing)
			if len(doc.Patches) != 1 || strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1:u* lan3:u*" {
				t.Fatalf("returned port was not restored: %+v", doc.Patches)
			}
		})
	}
}

func TestOptionShapedForeignPortsAreNoMembership(t *testing.T) {
	site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
	existing := vlan1WithPorts("lan1:u* lan4:u*")
	doc, _ := renderPorts(t, site, existing)
	existing = appliedPorts(existing, doc)
	existing.Configs["network"]["manual10"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "10", "ports": "lan4"}
	site.PortRoles = nil
	doc, _ = renderPorts(t, site, existing)
	if len(doc.Patches) != 1 || strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1:u* lan4:u*" {
		t.Fatalf("patches=%+v, want the port back: netifd ignores that option", doc.Patches)
	}
}

func TestRecordsOnAnotherBridgeAreNotDroppedUnread(t *testing.T) {
	existing := vlan1WithPorts("lan1:u*")
	for _, vid := range []string{"50", "99"} {
		existing.Configs["network"]["oowrt_bv"+vid] = map[string]string{".type": "bridge-vlan", "device": "br-old", "vlan": vid,
			OwnershipTag: "1", "ports": "lan4:u*", VLAN1PortsTag: "lan4:t", ListsKey: "ports " + VLAN1PortsTag}
	}
	doc, rep := renderPorts(t, accessSite(), existing)
	if len(doc.Retain) != 1 || doc.Retain[0].Name != "oowrt_bv99" {
		t.Fatalf("retain=%+v, want only the section this render does not write", doc.Retain)
	}
	said := map[string]bool{}
	for _, omission := range rep.Omissions {
		said[omission.WLAN] = strings.Contains(omission.Reason, "lan4:t")
	}
	if !said["oowrt_bv50"] || !said["oowrt_bv99"] {
		t.Fatalf("omissions=%+v, want both sections and the token named", rep.Omissions)
	}
}

// A name the board does not report may be a port that is gone, so it does not
// let the last reported port leave. A bridged WAN port is a real way in.
func TestOnlyReportedPortsCountAsManagementMembers(t *testing.T) {
	for other, leaves := range map[string]bool{"old_lan2": false, "wan": true, "lan2": true, "lan2:t": false} {
		site := accessSite(model.PortRole{DeviceID: 7, Port: "lan4", Mode: model.PortRoleAccess, NetworkID: 1})
		doc, _ := renderPorts(t, site, vlan1WithPorts(other+" lan4"))
		if (len(doc.Patches) == 1) != leaves {
			t.Errorf("VLAN 1 %q: patches=%+v, want lan4 to leave: %v", other+" lan4", doc.Patches, leaves)
		}
	}
}

// With no VLAN section left to write, a kept section holds only the port that
// still waits. The one that went back to VLAN 1 must not stay in it.
func TestKeptSectionDropsAPortThatWentBack(t *testing.T) {
	existing := vlan1WithPorts("lan1:u*")
	existing.Configs["network"]["oowrt_bv50"] = map[string]string{".type": "bridge-vlan", "device": "br-lan", "vlan": "50",
		OwnershipTag: "1", "ports": "lan2:t lan3:u* old_lan4:u*", VLAN1PortsTag: "lan3:u* old_lan4:u*", ListsKey: "ports " + VLAN1PortsTag}
	site := accessSite()
	site.Networks = nil
	doc, _ := renderPorts(t, site, existing)
	kept := sectionsIn(doc, "network")["oowrt_bv50"]
	if got := strings.Join(kept.Lists["ports"], " ") + "|" + strings.Join(kept.Lists[VLAN1PortsTag], " "); got != "old_lan4:u*|old_lan4:u*" {
		t.Fatalf("kept section=%q", got)
	}
	if len(doc.Patches) != 1 || strings.Join(doc.Patches[0].Lists["ports"], " ") != "lan1:u* lan3:u*" {
		t.Fatalf("patches=%+v", doc.Patches)
	}
}
