// Package render turns the site model into per-device UCI documents.
//
// Pure functions, no I/O: the same inputs always produce the same document,
// which is what makes the "what will change on this device" preview honest and
// the test suite exhaustive.
//
// Two rules run through everything here:
//
//   - Sections we create are named oowrt_* and carry option oonfeewrt '1'. A
//     foreign section with a colliding name or function aborts the render. The
//     sole narrow exception is an explicit option-level IPv6 Patch to existing
//     LAN/WAN sections; it cannot create, claim, or delete those sections.
//   - Capability gates are absences, not errors. A WLAN asking for 6 GHz on a
//     device with no 6 GHz radio renders nothing for that band and says so in
//     the report; it does not fail the device.
package render

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// OwnershipTag marks every section we create.
const OwnershipTag = "oonfeewrt"

// VLAN1PortsTag records the exact VLAN 1 tokens removed for access ports.
const VLAN1PortsTag = OwnershipTag + "_vlan1_ports"

// NamePrefix distinguishes our sections at a glance in /etc/config, which
// matters when a human is reading the file over SSH wondering what touched it.
const NamePrefix = "oowrt"

// ListsKey is where a reader of the device records which of a section's
// options arrived as UCI *lists* rather than plain strings.
//
// It exists because that distinction is otherwise destroyed on the way in.
// reconcile.flatten renders a list space-joined — which is how `uci get`
// prints one — so `list ports 'lan1:t'` + `list ports 'lan2:t'` and
// `option ports 'lan1:t lan2:t'` arrive here as the identical Go string. The
// two are not the same config: netifd honours the first and silently ignores
// the second, and Section.Lists records that rendering a bridge-VLAN the
// second way took the LAN down after an apply had already been confirmed
// healthy.
//
// Without this, plan.matches compared the joined text, found it equal, and
// reported "already matches" — so a device holding the malformed form could
// never be corrected by the thing that wrote it.
//
// Dotted, like UCI's own .type and .name metadata, so it cannot collide with a
// real option name. Absent means "nobody recorded this", which is a third
// state and not "no lists": see StoredAsList.
const ListsKey = ".oowrt_lists"

// StoredAsList reports how the device holds one option, and whether that is
// known at all.
//
// Three-state on purpose. An Existing built by hand — every test fixture, and
// any future reader that does not record it — has no marker, and guessing
// there would either mask the malformed form or rewrite every correct list on
// every plan.
func StoredAsList(current map[string]string, option string) (isList, known bool) {
	raw, ok := current[ListsKey]
	if !ok {
		return false, false
	}
	for _, name := range strings.Fields(raw) {
		if name == option {
			return true, true
		}
	}
	return false, true
}

// Section is one UCI section we intend to exist.
type Section struct {
	Config string
	Type   string
	Name   string
	Values map[string]string

	// Lists are UCI *list* options, which are not the same thing as a string
	// with spaces in it.
	//
	// Writing `option ports 'lan1:u* lan2:u*'` where UCI wants
	// `list ports 'lan1:u*'` is accepted by uci.set without complaint, stored
	// without complaint, and then ignored by netifd. Measured: rendering a
	// bridge-VLAN's ports that way produced a config the device kept and did
	// not honour, VLAN filtering came on with no untagged membership, and the
	// LAN went down after the apply had already been confirmed as healthy.
	// There is no error anywhere in that chain — which is exactly why the
	// distinction is a separate field rather than a convention.
	Lists map[string][]string

	// Manages names every option this section controls, including the ones it
	// is NOT writing this time. Plan deletes any of them the device still holds
	// but this render did not produce.
	//
	// Needed because plan.matches compares only the keys we write, so an option
	// written under a condition and then no longer written is never compared
	// and never cleared. Measured on both reference devices: turning 802.11r
	// off produced ZERO operations — the preview said "already matches", and
	// `ieee80211r=1` and its mobility domain stayed on the device. On the
	// WRT3200ACM that is the setting §5an identified as wedging the radio 85
	// seconds after a roam, so the one remedy an operator would reach for could
	// not be applied and reported success.
	//
	// Most options avoid needing this by being written in BOTH directions —
	// see boolOpt. Manages covers the ones with no safe "off" value: maxassoc
	// is the reason it exists, because `maxassoc 0` is not "unlimited" to
	// hostapd and writing it would be a cap of zero clients.
	Manages []string
}

// Patch is an option-level update to a section the controller deliberately
// does not own.
//
// The management LAN is created by OpenWrt and is the path used to reach the
// device. IPv6 policy sometimes has to change a few options on that existing
// interface and its matching DHCP section, but adopting either whole section
// would make pruning or un-adopt capable of deleting the operator's LAN.
// Patches therefore cannot create or delete a section, never carry the
// ownership marker, and are excluded from ownership and drift bookkeeping.
//
// Lists is the same idea for a UCI list. Replacing bridge-vlan `ports`
// changes membership without adopting VLAN 1, which would let a later prune
// delete the management VLAN. device, vlan and local are not list keys a
// patch may write.
type Patch struct {
	Config  string
	Section string
	Values  map[string]string
	Lists   map[string][]string
	Deletes []string
}

// SectionRef identifies one UCI section: a config and a section name.
type SectionRef struct{ Config, Name string }

// Doc is everything we intend to exist on one device.
type Doc struct {
	DeviceID int64
	Sections []Section
	Patches  []Patch

	// Retain and Blind are how this document says "I did not decide about
	// that", and they exist because Prune cannot tell the difference on its
	// own.
	//
	// Prune deletes every section we own that the render did not produce. That
	// is right when the absence is a DECISION — the WLAN was deleted, the
	// device left the AP group, the role changed to one that does not
	// broadcast. It is catastrophic when the absence is IGNORANCE: a device
	// whose radio list could not be read renders no wireless at all, and a bare
	// Prune then deletes every interface we own on it, including the wireless
	// uplink that is its only path to the network. The apply reports success.
	//
	// That is this project's cardinal error — NotObservable collapsed into
	// Absent — committed at the point of deletion rather than at the point of
	// probing, which is why the capability package's care about it was not
	// enough on its own. Render already knew: it emits the
	// "hardware-unidentified" warning saying in as many words that the check
	// did not run, and then produced a plan to delete on the strength of it.
	// Worse, that warning's advice is "apply a WLAN and re-probe" — and the
	// apply was the thing doing the deleting, so the stated remedy could never
	// work.
	//
	// Retain names exact sections to leave alone; Blind names whole configs the
	// render could not see into, for when we cannot even name the sections
	// because naming them needs the radio we could not read.
	Retain []SectionRef
	Blind  []string
}

// Validate rejects document shapes that cannot be applied unambiguously.
func (d Doc) Validate() error {
	seen := make(map[SectionRef]struct{}, len(d.Sections))
	for _, section := range d.Sections {
		ref := SectionRef{Config: section.Config, Name: section.Name}
		if _, duplicate := seen[ref]; duplicate {
			return fmt.Errorf("duplicate desired section %s.%s", section.Config, section.Name)
		}
		seen[ref] = struct{}{}
	}
	return nil
}

// retained reports a section this render could not decide about.
func (d Doc) retained(config, name string) bool {
	for _, r := range d.Retain {
		if r.Config == config && r.Name == name {
			return true
		}
	}
	return false
}

// blind reports a config this render could not see into at all.
func (d Doc) blind(config string) bool {
	for _, c := range d.Blind {
		if c == config {
			return true
		}
	}
	return false
}

// Decided reports whether this render decided about a section: false for a
// section in Retain or any section of a config in Blind. A section it did not
// decide about is neither wanted nor stale. With an empty name it answers for
// the config as a whole.
func (d Doc) Decided(config, name string) bool {
	return !d.blind(config) && (name == "" || !d.retained(config, name))
}

// Configs lists the distinct UCI configs the document touches.
func (d Doc) Configs() []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range d.Sections {
		if !seen[s.Config] {
			seen[s.Config] = true
			out = append(out, s.Config)
		}
	}
	for _, p := range d.Patches {
		if !seen[p.Config] {
			seen[p.Config] = true
			out = append(out, p.Config)
		}
	}
	sort.Strings(out)
	return out
}

// OmissionKind separates the reasons a thing is not on the device, because
// they are not one reason and the screen was presenting them as one.
//
// The preview rendered every omission under "Left out on this device (not an
// error — the hardware or firmware cannot take it)". That sentence is true of
// roughly four of the nineteen. Two of the others are conditions an operator
// has to act on BEFORE applying — an unencrypted mesh anyone in range can join,
// and a wireless bridge that is a layer-2 loop if the device is also cabled —
// and both sat in muted grey under a heading calling them not an error. The
// rest are decisions (a role, an override, a VLAN we do not own) or things we
// could not determine, which is the opposite of a hardware limit.
type OmissionKind string

const (
	// KindUnclassified is the zero value, and it deliberately claims nothing.
	// An omission added without a kind gets a neutral heading rather than
	// inheriting an assertion about the hardware nobody checked.
	KindUnclassified OmissionKind = ""
	// KindCaution is rendered, and needs a human decision before the apply.
	KindCaution OmissionKind = "caution"
	// KindUndetermined is "we could not establish this", which includes every
	// section left in place because nothing could be decided about it.
	KindUndetermined OmissionKind = "undetermined"
)

// Omission records something the operator asked for that is not on the device,
// and why. These are shown in the diff preview: silently dropping a requested
// SSID is how a controller loses trust.
type Omission struct {
	WLAN   string
	Reason string
	Kind   OmissionKind
}

// Conflict is a foreign section we refuse to touch. Conflicts abort the render
// for the device — surfaced loudly, never resolved silently.
type Conflict struct {
	Config  string
	Section string
	Reason  string
}

// Warning is a setting this device WILL accept and will not honour, or will
// break on — a known defect in its wireless driver.
//
// Distinct from Omission, and the distinction is the point. An Omission is the
// controller declining to do something, so the operator knows it did not
// happen. A Warning is the controller doing exactly what was asked on hardware
// documented not to survive it. The config is rendered either way: this
// project does not silently rewrite a user's security settings, and a warning
// the operator can act on is more honest than a quiet downgrade.
type Warning struct {
	// WLAN is the SSID this applies to, or "" for a defect of the hardware
	// itself that no configuration triggers.
	WLAN     string
	DefectID string
	Summary  string
	Detail   string
	// Confidence is how well the defect is established — device documentation,
	// measured here, a filed bug, or forum anecdote. Carried through to the UI
	// so folklore is never shown with the authority of a maintainer statement.
	Confidence string
	Severity   string
	Mitigation string
	Source     string
}

// Report accompanies every render.
type Report struct {
	Omissions []Omission
	Conflicts []Conflict
	// Warnings are known driver defects this render would hit. They do NOT
	// block an apply — see Warning.
	Warnings []Warning
}

// addWarning records a warning once per defect per WLAN.
//
// Deduplicated because a WLAN fans out to every band the device has, so a
// defect triggered by one of its settings matches once per radio. Verified
// against the reference WRT3200ACM: the 802.11w warning arrived twice for one
// SSID, which reads as two problems and teaches an operator to skim.
func (r *Report) addWarning(w Warning) {
	for _, existing := range r.Warnings {
		if existing.DefectID == w.DefectID && existing.WLAN == w.WLAN {
			return
		}
	}
	r.Warnings = append(r.Warnings, w)
}

// warn converts a matched defect into an operator-facing warning.
func warn(ssid string, d capability.Defect) Warning {
	return Warning{
		WLAN: ssid, DefectID: d.ID, Summary: d.Summary, Detail: d.Detail,
		Confidence: string(d.Confidence), Severity: string(d.Severity),
		Mitigation: d.Mitigation, Source: d.Source,
	}
}

// HasConflicts reports whether the render must not proceed.
func (r Report) HasConflicts() bool { return len(r.Conflicts) > 0 }

// Existing describes what is already on the device, so the renderer can detect
// collisions with foreign config.
//
// Keyed by UCI config then section, because the render spans four of them —
// wireless, network, dhcp and firewall. It began as a bare map of wifi-ifaces
// and grew a config dimension when networks arrived; the alternative was four
// parallel maps and four nearly identical lookups.
type Existing struct {
	// Configs maps config name -> section name -> its values, including any
	// ownership tag.
	Configs map[string]map[string]map[string]string
}

// WifiIfaces is the wireless config's wifi-iface sections.
//
// Filtered by .type on purpose: a wifi-device (a radio) is not an AP interface,
// and the SSID-collision check below would otherwise be scanning sections that
// cannot hold an SSID. Callers that need every wireless section — the
// name-collision check does, since a foreign section could have our name and
// any type at all — use In("wireless") instead.
func (e Existing) WifiIfaces() map[string]map[string]string {
	out := map[string]map[string]string{}
	for name, vals := range e.In("wireless") {
		if vals[".type"] == "wifi-iface" {
			out[name] = vals
		}
	}
	return out
}

// In returns one config's sections, never nil, so callers can index freely.
func (e Existing) In(config string) map[string]map[string]string {
	if e.Configs == nil {
		return map[string]map[string]string{}
	}
	if c, ok := e.Configs[config]; ok {
		return c
	}
	return map[string]map[string]string{}
}

// WirelessOnly builds an Existing holding just the wireless config, for callers
// and tests that have read only that one.
func WirelessOnly(ifaces map[string]map[string]string) Existing {
	return Existing{Configs: map[string]map[string]map[string]string{"wireless": ifaces}}
}

// NewExisting builds an Existing from per-config section maps.
func NewExisting(configs map[string]map[string]map[string]string) Existing {
	return Existing{Configs: configs}
}

// Owned reports whether an existing wireless section carries our marker.
func (e Existing) Owned(section string) bool {
	return e.OwnedIn("wireless", section)
}

// OwnedIn reports whether a section in any config carries our marker.
//
// The marker is the whole ownership model: a section without it was written by
// a human and is not ours to change, however much its name looks like ours.
func (e Existing) OwnedIn(config, section string) bool {
	return e.In(config)[section][OwnershipTag] == "1"
}

// Render produces the UCI document for one device.
//
// caps gates what can be expressed. A nil Existing means "nothing known", which
// is only appropriate for previews — a real apply should pass the device's
// current wireless config so collisions are caught before staging.
func Render(site model.Site, dev model.Device, caps *capability.Registry, existing Existing) (Doc, Report, error) {
	var rep Report
	if dev.Functions != nil && len(dev.Functions) == 0 {
		return Doc{}, rep, fmt.Errorf("render: device function selection is invalid; refusing to infer responsibilities from its legacy role")
	}
	if errs := site.Validate(); len(errs) > 0 {
		return Doc{}, rep, fmt.Errorf("render: site model is invalid: %v", errs[0])
	}
	doc := Doc{DeviceID: dev.ID}

	// What this render could not see, recorded before anything is decided on
	// the strength of it. See Doc.Retain.
	//
	// The port layout is the wired half. A device that did not report it
	// renders no VLAN, no addressing, no DHCP and no firewall zone — which is
	// indistinguishable, to Prune, from an operator having deleted all of them.
	// Only counts while the site actually asks for a wired VLAN: with no such
	// network the render's silence is a decision about the model, not
	// ignorance about the device.
	//
	// An EMPTY bridge is the unreadable case, and it is the only one. A board
	// that reports a bridge and no switch ports has answered: probePorts sets
	// Bridge from lan.Device precisely for boards whose LAN is one interface
	// rather than a set of taggable ports. Treating that as blindness disabled
	// pruning across every such board — the safe direction, and still the same
	// conflation of "could not ask" with "asked and got an answer".
	//
	// Observed on the reference Archer C6, which reports bridge eth0.1, no LAN
	// ports, and DSA Absent: a swconfig board, read successfully.
	if wantsVLAN(site) && (caps == nil || caps.Ports.Bridge == "") {
		doc.Blind = append(doc.Blind, "network", "dhcp", "firewall")
	}

	// Networks first: a WLAN attaches to one, and a config file that declares
	// the interface before the wireless section referencing it reads the way a
	// human would write it.
	//
	// Port roles are decided once, before any bridge-vlan is written. A port
	// that cannot safely leave VLAN 1 stays a trunk in every section, instead
	// of being untagged on a panel VLAN and still untagged on VLAN 1.
	portDecision := decideLANPortRoles(site, dev, caps, existing)
	var members []zoneMember
	for _, n := range site.Networks {
		if n.Enabled && n.VLAN <= 1 && dev.EffectiveFunctions().Routes() {
			patches, conflicts := renderManagementIPv6(n, existing)
			rep.Conflicts = append(rep.Conflicts, conflicts...)
			for _, patch := range patches {
				addPatch(&doc, &rep, patch)
			}
		}
		secs, oms, m := renderNetwork(n, dev, caps, existing, portDecision.Access)
		for _, sec := range secs {
			if sec.Config == "network" && sec.Type == "bridge-vlan" {
				sec.Manages = append(sec.Manages, VLAN1PortsTag)
				for _, port := range sortedRecordPorts(portDecision.Records) {
					token := portDecision.Records[port]
					target, access := portDecision.Access[port]
					if (access && target == n.ID) || (!access && portPresent(tokenizePorts(strings.Fields(existing.In("network")[sec.Name][VLAN1PortsTag])), port)) {
						sec.Lists[VLAN1PortsTag] = append(sec.Lists[VLAN1PortsTag], token)
					}
				}
				rep.Conflicts = append(rep.Conflicts,
					foreignBridgeVLANConflicts(sec, existing)...)
			}
			addOwned(&doc, &rep, existing, sec)
			if sec.Config == "network" && sec.Type == "interface" {
				rep.Conflicts = append(rep.Conflicts,
					foreignDHCPConflicts(n, sec.Name, m.iface != "" && m.dhcpSection, existing)...)
			}
		}
		rep.Omissions = append(rep.Omissions, oms...)
		if m.iface != "" {
			members = append(members, m)
		}
	}
	rep.Omissions = append(rep.Omissions, portDecision.Omissions...)
	if portDecision.Patch != nil {
		addPatch(&doc, &rep, *portDecision.Patch)
	}
	// Firewall zones last, and once per zone rather than once per network. See
	// renderZones: a zone is identified by its name, so two networks sharing
	// one are two sections with the same name of which the device keeps one.
	zoneSecs, zoneConflicts := renderZones(members, site.EffectiveZonePolicies(), existing)
	rep.Conflicts = append(rep.Conflicts, zoneConflicts...)
	for _, sec := range zoneSecs {
		addOwned(&doc, &rep, existing, sec)
	}
	policySecs, policyOmissions, policyConflicts := renderPolicies(site, dev, caps, existing, doc)
	rep.Omissions = append(rep.Omissions, policyOmissions...)
	rep.Conflicts = append(rep.Conflicts, policyConflicts...)
	for _, sec := range policySecs {
		addOwned(&doc, &rep, existing, sec)
	}

	// A role that does not publish WLANs gets none, even where the hardware
	// could carry them and the site model asks for them.
	//
	// This is the point of the role rather than an edge case. An old router
	// repurposed as a switch almost always still has radios, and "has radios"
	// is not "should be broadcasting". Before roles were a closed vocabulary
	// this branch did not exist: a device adopted as a switch was an access
	// point in every respect that mattered, silently.
	functions := dev.EffectiveFunctions()
	if !functions.Wireless() {
		for _, w := range site.WLANsFor(dev.ID) {
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN: w.SSID,
				Reason: fmt.Sprintf("this device's selected functions (%s) do not "+
					"include access point, so it does not publish WLANs. Add the AP "+
					"function, or take it out of the AP group, depending on which "+
					"one is wrong", functions.Describe()),
			})
		}
		return doc, rep, nil
	}
	if err := validateRadioTargets(caps); err != nil {
		return Doc{}, rep, err
	}

	// An access point that no WLAN targets broadcasts nothing, and says so
	// nowhere.
	//
	// Preview reports "already matches — nothing to do", which is true and
	// useless: the device genuinely matches a model that asks nothing of it.
	// The likeliest cause is group membership, and the likeliest cause of THAT
	// is a re-adoption — un-adopt deletes the device row, its group membership
	// goes with it by cascade, and the new row has a new id that is in no
	// group. Observed for real: a device came back adopted, healthy, polling,
	// and silently off the air, with a preview that said everything was fine.
	//
	// Only when the site HAS WLANs. On a fresh install with none, "no WLAN
	// targets this device" is a description of the whole site rather than a
	// problem with the device, and saying it per device is noise.
	if len(site.WLANs) > 0 && len(site.WLANsFor(dev.ID)) == 0 {
		rep.Omissions = append(rep.Omissions, Omission{
			WLAN: "(none)",
			Reason: "no WLAN targets this device, so it will broadcast nothing. " +
				"It is not a member of any AP group that a WLAN is published to " +
				"— check its membership under AP groups. A device that was " +
				"un-adopted and adopted again is a new entry and keeps none of " +
				"its old group memberships",
		})
	}

	radios := radiosByBand(caps)
	// The wireless half. An empty radio map has two causes that look identical
	// from here and could not be further apart: a device with no radios, and a
	// device whose radio list the ACL refused. capability records the second as
	// FeatSurvey NotObservable with no radios, which is exactly the pair to
	// test for — Absent with no radios really is a device without wireless.
	radiosUnknown := caps == nil || (len(caps.Radios) == 0 &&
		!caps.State(capability.FeatSurvey).Decided())
	if radiosUnknown {
		doc.Blind = append(doc.Blind, "wireless")
	}
	// Said once, in the words that are true. "device has no 2.4 GHz radio" is
	// a claim about hardware, and making it from a refused call is the same
	// mistake tools/probe.py made about DSA.
	noRadio := func(band model.Band) string {
		if radiosUnknown {
			return fmt.Sprintf("this device's radio list could not be read, so "+
				"whether it has a %s radio is unknown and nothing is rendered "+
				"for that band. This is not a statement that the radio is "+
				"absent — it means the check did not run", band)
		}
		return fmt.Sprintf("device has no %s radio", band)
	}
	for _, base := range site.WLANsFor(dev.ID) {
		// Per-device overrides are folded in here, on a copy. Mutating the site
		// model would leak one device's overrides into the next device rendered.
		w, published := site.Overrides.Apply(dev.ID, base)
		if !published {
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN:   base.SSID,
				Reason: "not published on this device (per-device override)",
			})
			continue
		}
		net, _ := site.NetworkByID(w.NetworkID)
		if !networkAttachmentAvailable(doc, net) {
			reason := networkAttachmentOmission(net, "broadcast this WLAN")
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN: w.SSID, Reason: reason,
			})
			if doc.blind("network") {
				for _, band := range orderedBands(w.Bands) {
					if radio, ok := radios[band]; ok {
						doc.retain(&rep, existing, ifaceName(w.ID, radio),
							"the existing WLAN was left in place because the controller "+
								"could not observe the wired network well enough to decide "+
								"whether its VLAN attachment is usable")
					}
				}
			}
			continue
		}
		rendered := 0
		for _, band := range orderedBands(w.Bands) {
			radio, ok := radios[band]
			if !ok {
				rep.Omissions = append(rep.Omissions, Omission{
					WLAN: w.SSID, Reason: noRadio(band),
					Kind: radioKind(radiosUnknown),
				})
				continue
			}
			name := ifaceName(w.ID, radio)
			// Every wireless section, not only the ifaces: a foreign section
			// could carry our name with any type, and we would still collide.
			if vals, exists := existing.In("wireless")[name]; exists && vals[OwnershipTag] != "1" {
				rep.Conflicts = append(rep.Conflicts, Conflict{
					Config: "wireless", Section: name,
					Reason: "a section named " + name + " already exists in " +
						"wireless without oonfeeWRT's ownership marker (option " +
						OwnershipTag + " '1'), so it was written by hand or by an " +
						"older install — and oonfeeWRT never overwrites config it " +
						"did not write. To unblock this apply, either rename or " +
						"delete that section on the device, or, if it really is " +
						"ours from a previous install, add `option " + OwnershipTag +
						" '1'` to it so the controller adopts it.",
				})
				continue
			}
			if other, clash := foreignSSIDOnRadio(existing, radio, w.SSID, name); clash {
				rep.Conflicts = append(rep.Conflicts, Conflict{
					Config: "wireless", Section: other,
					Reason: fmt.Sprintf("SSID %q is already published on %s by "+
						"wireless.%s, which oonfeeWRT did not write — and it never "+
						"edits config it did not write, so nothing is applied to "+
						"this device until that is settled. Two APs answering for "+
						"one SSID with different keys fails in a way nobody enjoys "+
						"debugging. To unblock it: delete or rename that section on "+
						"the device, or change this WLAN's SSID here.",
						w.SSID, radio, other),
				})
				continue
			}
			sec, omissions := renderWifiIface(site, w, net, radio, caps)
			// Checked on the RENDERED values rather than on the model, so it
			// catches settings the renderer derives rather than only the ones
			// the operator typed. WPA3 forcing PMF on is exactly such a case,
			// and on this hardware it is the dangerous one.
			for _, d := range capability.TriggeredByOn(caps, sec.Values,
				radioBySection(caps, radio)) {
				rep.addWarning(warn(w.SSID, d))
			}
			// A radio switched off swallows the WLAN silently. The section we
			// write is correct, the apply succeeds, and nothing broadcasts —
			// then the health check fails looking for an SSID that was never
			// going to appear, for a reason no screen could explain.
			//
			// Read from the device's own config rather than from the capability
			// record, because the record is a snapshot from adoption and a
			// radio can be switched off in LuCI any time after it.
			if radioIsDisabled(existing, radio) {
				rep.addWarning(Warning{
					WLAN:     w.SSID,
					DefectID: "radio-disabled",
					Summary: fmt.Sprintf("radio %s is switched off on this device, "+
						"so this network will not go on the air there", radio),
					Detail: "The wireless section will be written correctly and the " +
						"apply will report success. Nothing will broadcast, and the " +
						"health check will then fail looking for an SSID that was " +
						"never going to appear. oonfeeWRT does not switch radios on: " +
						"it only changes config it wrote, and this radio is not that.",
					Confidence: string(capability.ConfMeasuredHere),
					Severity:   string(capability.SevSilentlyIgnored),
					Mitigation: fmt.Sprintf("Enable it on the device: "+
						"`uci set wireless.%s.disabled='0'; uci commit wireless; "+
						"wifi reload`", radio),
				})
			}
			doc.Sections = append(doc.Sections, sec)
			rep.Omissions = append(rep.Omissions, omissions...)
			rendered++
		}
		if rendered == 0 && len(rep.Conflicts) == 0 && !radiosUnknown {
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN:   w.SSID,
				Reason: "no radio on this device matches the selected bands",
			})
		}
	}

	// The station half of a wireless uplink, if this device has one.
	//
	// Rendered before the meshes and the APs for one reason worth keeping: a
	// device with a wireless uplink has no other path to the network, so if the
	// list is ever trimmed or an apply is ever made partial, the interface the
	// device NEEDS should not be the one that gets dropped.
	if u, ok := site.UplinkFor(dev.ID); ok {
		if w, found := site.WLANByID(u.WLANID); found {
			net, _ := site.NetworkByID(w.NetworkID)
			if !networkAttachmentAvailable(doc, net) {
				rep.Omissions = append(rep.Omissions, Omission{
					WLAN:   w.SSID,
					Reason: networkAttachmentOmission(net, "join this wireless uplink"),
				})
				if doc.blind("network") {
					if radio, ok := radios[u.Band]; ok {
						doc.retain(&rep, existing, uplinkIfaceName(u.ID, radio),
							"the existing wireless uplink was left in place because the "+
								"controller could not observe its wired VLAN attachment")
					}
				}
			} else {
				radio, hasRadio := radios[u.Band]
				switch {
				case !hasRadio:
					rep.Omissions = append(rep.Omissions, Omission{
						WLAN: w.SSID,
						Reason: fmt.Sprintf("this device has no %s radio, so it cannot "+
							"join %s over the air on that band", u.Band, w.SSID),
					})
				default:
					sec, oms := renderUplink(u, w, net, radio, caps)
					rep.Omissions = append(rep.Omissions, oms...)
					switch {
					case sec.Name != "":
						doc.Sections = append(doc.Sections, sec)
					case undetermined(caps, capability.FeatWirelessUplink):
						// The gate could not read the package list, so it does not
						// know whether this device can join a network over the air.
						// Deleting the station interface on the strength of that
						// would cut off a device whose only path to the network is
						// the very link we could not verify.
						doc.retain(&rep, existing, uplinkIfaceName(u.ID, radio),
							fmt.Sprintf("the existing wireless uplink section for %s "+
								"is left exactly as it is: this render could not "+
								"establish whether the device supports one, and "+
								"removing the link the controller reaches it through "+
								"on the strength of a check that did not run is not "+
								"something oonfeeWRT will do", w.SSID))
					}
				}
			}
		}
	}

	// Mesh backhauls, alongside the APs rather than instead of them: a node
	// carrying a mesh while still serving clients is the intended arrangement.
	for _, m := range site.MeshesFor(dev.ID) {
		net, _ := site.NetworkByID(m.NetworkID)
		if !networkAttachmentAvailable(doc, net) {
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN:   m.MeshID,
				Reason: networkAttachmentOmission(net, "carry this mesh"),
			})
			if doc.blind("network") {
				if radio, ok := radios[m.Band]; ok {
					doc.retain(&rep, existing, meshIfaceName(m.ID, radio),
						"the existing mesh was left in place because the controller "+
							"could not observe its wired VLAN attachment")
				}
			}
			continue
		}
		radio, ok := radios[m.Band]
		if !ok {
			rep.Omissions = append(rep.Omissions, Omission{
				WLAN: m.MeshID,
				Reason: fmt.Sprintf("device has no %s radio, and mesh nodes peer "+
					"only with nodes on the same band — so this one cannot join "+
					"that mesh", m.Band),
			})
			continue
		}
		name := meshIfaceName(m.ID, radio)
		if vals, exists := existing.In("wireless")[name]; exists && vals[OwnershipTag] != "1" {
			rep.Conflicts = append(rep.Conflicts, Conflict{
				Config: "wireless", Section: name,
				Reason: "a section named " + name + " already exists in wireless " +
					"without oonfeeWRT's ownership marker (option " + OwnershipTag +
					" '1'), so it was written by hand or by an older install — and " +
					"oonfeeWRT never overwrites config it did not write. To unblock " +
					"this apply, rename or delete that section on the device, or add " +
					"`option " + OwnershipTag + " '1'` to it if it really is ours " +
					"from a previous install.",
			})
			continue
		}
		sec, omissions := renderMesh(m, net, radio, caps)
		rep.Omissions = append(rep.Omissions, omissions...)
		switch {
		case sec.Name != "":
			doc.Sections = append(doc.Sections, sec)
		case undetermined(caps, capability.FeatMesh):
			doc.retain(&rep, existing, name,
				fmt.Sprintf("the existing mesh section for %s is left exactly as "+
					"it is: this render could not establish whether the device "+
					"supports 802.11s, and a backhaul that is carrying traffic "+
					"must not be deleted because a check did not run", m.MeshID))
		}
	}

	// Defects of the hardware itself, reported once against the device. Kept
	// separate from the per-WLAN ones because nothing the operator changes will
	// make them go away, and repeating them on every SSID would bury the
	// warnings they can actually act on.
	for _, d := range capability.DefectsFor(caps) {
		if !d.Configured() {
			rep.addWarning(warn("", d))
		}
	}
	// Defects triggered by the radio's CURRENT state rather than by anything we
	// write — a DFS channel, say. The controller does not manage channels, so
	// these can only be found by looking at the device.
	for _, d := range capability.TriggeredByRadios(withLiveChannels(caps, existing)) {
		rep.addWarning(warn("", d))
	}
	// And when nothing could be checked at all, say so. Silence here would be a
	// clean bill of health from a check that never ran: the hardware name comes
	// from iwinfo, iwinfo only answers for a radio with an interface, and stock
	// OpenWrt ships with its default wifi-iface disabled, so nothing on a fresh
	// router is broadcasting. A freshly adopted router is therefore
	// the case most likely to look defect-free and the case where the operator
	// is choosing the settings this exists to warn about.
	// Fires when the radio list is EMPTY too, not only when radios exist and
	// cannot be named.
	//
	// probeRadios returns early with no radios and the wireless features
	// NotObservable when iwinfo.devices is refused, so gating this on there
	// being radios made it silent in the case where the least is known — the
	// same collapse of "could not ask" into "nothing there" that this warning
	// exists to prevent. FeatSurvey separates the two, which is how roleFit
	// already tells them apart.
	unreadable := caps != nil &&
		((len(caps.Radios) > 0 && !capability.HardwareIdentified(caps)) ||
			(len(caps.Radios) == 0 && !caps.State(capability.FeatSurvey).Decided()))
	reportBlind(&doc, &rep, existing)
	if unreadable {
		rep.addWarning(Warning{
			DefectID: "hardware-unidentified",
			Summary: "this device's radios could not be checked against the " +
				"known-defect list",
			Detail: "Either no radio reported a hardware name, or the radio list " +
				"itself could not be read. The name comes from iwinfo, which only " +
				"answers for a radio that has an interface, and the list itself is " +
				"refused outright by some access-control files. This is not a clean " +
				"bill of health — it means the check did not run.",
			Confidence: string(capability.ConfMeasuredHere),
			Severity:   string(capability.SevSilentlyIgnored),
			Mitigation: unreadableFix(caps),
		})
	}
	return doc, rep, nil
}

// addPatch rejects two desired networks trying to update the same foreign
// section. Silently merging them would make the winner depend on render order.
func addPatch(doc *Doc, rep *Report, patch Patch) {
	for _, wanted := range doc.Patches {
		if wanted.Config != patch.Config || wanted.Section != patch.Section {
			continue
		}
		rep.Conflicts = append(rep.Conflicts, Conflict{
			Config: patch.Config, Section: patch.Section,
			Reason: "more than one desired network targets the existing " +
				patch.Config + "." + patch.Section + " section for IPv6 policy. " +
				"oonfeeWRT will not choose which policy overwrites the other; give " +
				"the management networks distinct interface targets",
		})
		return
	}
	doc.Patches = append(doc.Patches, patch)
}

func networkAttachmentAvailable(doc Doc, n model.Network) bool {
	if !n.Enabled {
		return false
	}
	if n.VLAN <= 1 {
		return true
	}
	want := networkAttachmentName(n)
	for _, section := range doc.Sections {
		if section.Config == "network" && section.Type == "interface" &&
			section.Name == want {
			return true
		}
	}
	return false
}

func networkAttachmentOmission(n model.Network, action string) string {
	if !n.Enabled {
		return fmt.Sprintf("network %q is disabled, so this device cannot %s", n.Name, action)
	}
	return fmt.Sprintf("network %q uses VLAN %d, but this device has no usable "+
		"interface for that VLAN, so it will not %s. See the wired-network "+
		"omission for the missing bridge or port prerequisite. Rendering the "+
		"wireless section anyway would create a BSS that can appear on air while "+
		"being isolated from the intended network", n.Name, n.VLAN, action)
}

// renderWifiIface builds one wifi-iface section.
func renderWifiIface(site model.Site, w model.WLAN, net model.Network,
	radio string, caps *capability.Registry) (Section, []Omission) {

	var omissions []Omission
	v := map[string]string{
		"device":  radio,
		"mode":    "ap",
		"ssid":    w.SSID,
		"network": networkAttachmentName(net),
	}

	// Security
	v["encryption"] = string(w.Security.Mode)
	if w.Security.Mode.NeedsKey() {
		v["key"] = w.Security.Key
	}
	// Protected management frames, constrained by what the security mode can
	// actually carry.
	//
	// The stored value is not trusted on its own. Every new WLAN is created
	// with pmf="1" and the editor hides the control for modes that cannot use
	// it, so a WLAN switched to Open keeps a PMF setting nobody chose and
	// nobody can clear — and it was rendered onto the device, where it is
	// meaningless without RSN and, on a Marvell radio, triggered a driver
	// warning the operator had no control to act on.
	switch w.Security.Mode {
	case model.SecNone:
		// No RSN, so no protected management frames. Written as an explicit
		// zero rather than omitted: a WLAN switched from WPA2 to Open would
		// otherwise keep whatever ieee80211w the last apply left on the device.
		v["ieee80211w"] = "0"
	case model.SecSAE, model.SecOWE:
		// Both mandate PMF. Rendering either without it produces an AP that
		// clients reject for reasons nobody enjoys debugging.
		v["ieee80211w"] = string(model.PMFRequired)
	case model.SecSAEMixed:
		// The WPA3 half needs it at least optional. "Disabled" here silently
		// removes SAE from a network still advertising it.
		if w.Security.PMF == model.PMFDisabled || w.Security.PMF == "" {
			v["ieee80211w"] = string(model.PMFOptional)
		} else {
			v["ieee80211w"] = string(w.Security.PMF)
		}
	default:
		if w.Security.PMF != "" {
			v["ieee80211w"] = string(w.Security.PMF)
		} else {
			v["ieee80211w"] = "0"
		}
	}

	// Roaming. The mobility domain is derived, not configured — that is the
	// whole point: every AP in the group computes the same value from the site
	// UUID and WLAN id, with no coordination between them.
	ft := w.Roaming.FT
	if ft && w.Security.Mode == model.SecPSK2 && !w.Roaming.FTWithPSK2 {
		omissions = append(omissions, Omission{WLAN: w.SSID,
			Reason: "802.11r not rendered: it breaks some older clients on " +
				"WPA2-PSK and the compatibility warning was not accepted"})
		ft = false
	}
	// Written whether it is on or off, like wds below and for the same reason,
	// which turned out to matter far more here. Rendering nothing when the flag
	// is off left `ieee80211r=1` on the device with the UI showing it disabled
	// and the preview reporting no changes at all — measured on both reference
	// devices. On Marvell that is the setting that wedges the radio after a
	// roam (§5an), so the remedy could be chosen, applied, confirmed, and have
	// no effect.
	v["ieee80211r"] = boolOpt(ft)
	v["ft_over_ds"] = boolOpt(w.Roaming.FTOverDS)
	v["mobility_domain"] = MobilityDomain(site.UUID, w.ID)
	v["reassociation_deadline"] = "20000"

	kv := boolOpt(w.Roaming.KV)
	v["ieee80211k"] = kv
	v["rrm_neighbor_report"] = kv
	v["rrm_beacon_report"] = kv
	v["bss_transition"] = kv
	v["wnm_sleep_mode"] = kv

	// Options, both directions again.
	v["hidden"] = boolOpt(w.Options.Hidden)
	// `isolate` asks hostapd for intra-BSS isolation. `bridge_isolate` marks an
	// isolated BSS's bridge port too, closing the same-AP, cross-radio path.
	// Omit bridge_isolate when off: older wifi-scripts reject the unknown option
	// even when its value is zero. It remains in Manages so a prior 1 is deleted.
	// Neither option isolates clients attached to different APs; that needs
	// additional switch/bridge policy which is not currently implemented.
	v["isolate"] = boolOpt(w.Options.Isolate)
	if w.Options.Isolate {
		v["bridge_isolate"] = "1"
	}
	// maxassoc is the exception, and the reason Section.Manages exists.
	// `maxassoc 0` is not "no limit" to hostapd, so there is no safe value to
	// write for "unset" — the option has to go away instead.
	if w.Options.MaxAssoc > 0 {
		v["maxassoc"] = strconv.Itoa(w.Options.MaxAssoc)
	}
	// The AP half of a wireless uplink. The half people forget: configure the
	// joining device and not this, and the station associates as an ordinary
	// client while everything behind it stays dark — a failure that looks like
	// a driver refusing 4-address frames and is not.
	//
	// Written explicitly in BOTH directions, like ft_over_ds above, and for a
	// reason measured on hardware. A plan compares only the keys it writes
	// (plan.go), so omitting the option when the flag is off leaves whatever
	// was last applied sitting on the device — an access point still accepting
	// 4-address frames after an operator turned that off, with the UI showing
	// it off. This option decides what an AP accepts from the air, so a stale
	// one is a security posture nobody chose.
	if w.Options.AllowUplink {
		v["wds"] = "1"
	} else {
		v["wds"] = "0"
	}

	v[OwnershipTag] = "1"
	return Section{
		Config: "wireless", Type: "wifi-iface",
		Name: ifaceName(w.ID, radio), Values: v,
		Manages: wifiIfaceOptions,
	}, omissions
}

// wifiIfaceOptions is every option renderWifiIface may write.
//
// Kept beside it so the two are read together: an option added above and not
// added here is one the controller can turn on and cannot turn off.
var wifiIfaceOptions = []string{
	"device", "mode", "ssid", "network", "encryption", "key", "ieee80211w",
	"ieee80211r", "ft_over_ds", "mobility_domain", "reassociation_deadline",
	"ieee80211k", "rrm_neighbor_report", "rrm_beacon_report", "bss_transition",
	"wnm_sleep_mode", "hidden", "isolate", "bridge_isolate", "maxassoc", "wds",
}

// boolOpt renders a flag as UCI sees it, in both directions.
//
// The whole point is that there IS a false rendering. An option omitted when
// its flag is off is not "off" on the device — it is whatever the last apply
// left there, and nothing afterwards compares it.
func boolOpt(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// ifaceName is deterministic so a re-render targets the same section rather
// than accumulating duplicates.
func ifaceName(wlanID int, radio string) string {
	return fmt.Sprintf("%s_wlan%d_%s", NamePrefix, wlanID, radio)
}

// foreignSSIDOnRadio finds a section we do not own already publishing this SSID
// on this radio. Two APs answering for one SSID with different keys is a
// genuinely confusing failure, so it is a conflict rather than a silent
// duplicate.
func foreignSSIDOnRadio(e Existing, radio, ssid, ours string) (string, bool) {
	// Every wireless section, not only those typed wifi-iface. A section with a
	// device and an ssid is publishing that SSID whatever its .type says, and a
	// conflict check that can be dodged by a missing metadata key fails open on
	// exactly the case it exists to catch.
	ifaces := e.In("wireless")
	names := make([]string, 0, len(ifaces))
	for name := range ifaces {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic conflict reporting
	for _, name := range names {
		if name == ours {
			continue
		}
		vals := ifaces[name]
		if vals[OwnershipTag] == "1" {
			continue
		}
		if vals["ssid"] == ssid && vals["device"] == radio {
			return name, true
		}
	}
	return "", false
}

// radiosByBand maps each band this device can serve to its radio name.
//
// Capability reports radios with frequencies; the site model speaks in bands.
// A device with two 5 GHz radios keeps the first in stable order, so repeated
// renders do not shuffle SSIDs between radios.
func radiosByBand(caps *capability.Registry) map[model.Band]string {
	out := map[model.Band]string{}
	if caps == nil {
		return out
	}
	radios := append([]capability.Radio(nil), caps.Radios...)
	sort.Slice(radios, func(i, j int) bool { return radios[i].Device < radios[j].Device })
	for _, r := range radios {
		// Frequency first, because it is what the radio is actually doing.
		// Falling back to the CONFIGURED band matters for a radio that has no
		// interface: iwinfo reports no frequency for one, and skipping it made
		// the renderer announce "device has no 5 GHz radio" about hardware that
		// was sitting right there — which no apply could ever fix, since the
		// radio needed an interface to become visible and could not be given
		// one.
		band, ok := model.BandForFrequency(r.Frequency)
		if !ok && r.Band != "" {
			band, ok = model.Band(r.Band), true
		}
		if !ok {
			continue
		}
		if _, taken := out[band]; !taken {
			out[band] = radioSection(r)
		}
	}
	return out
}

// RadioBands is radiosByBand inverted: the band each radio section serves
// WLANs on, decided by the same rule the render uses, so a screen naming the
// band of a rendered wifi-iface cannot disagree with where it was written.
func RadioBands(caps *capability.Registry) map[string]model.Band {
	byBand := radiosByBand(caps)
	out := make(map[string]model.Band, len(byBand))
	for band, section := range byBand {
		out[section] = band
	}
	return out
}

// radioSection is the UCI wifi-device name a wifi-iface must reference.
//
// Section is the authoritative configured UCI identity. PHY-number inference
// remains only for compatibility with legacy or unresolved capability records.
func radioSection(r capability.Radio) string {
	if r.Section != "" {
		return r.Section
	}
	phy := r.Phy
	if phy == "" {
		return r.Device
	}
	// phy0 -> radio0
	if len(phy) > 3 && phy[:3] == "phy" {
		return "radio" + phy[3:]
	}
	return phy
}

func validateRadioTargets(caps *capability.Registry) error {
	if caps == nil {
		return nil
	}
	seen := make(map[string]int, len(caps.Radios))
	for i, radio := range caps.Radios {
		target := radioSection(radio)
		if !validUCIIdentifier(target) {
			return fmt.Errorf("render: capability radio %d resolves to invalid UCI wifi-device section %q; Re-probe capabilities before Preview or Apply", i+1, target)
		}
		if previous, duplicate := seen[target]; duplicate {
			return fmt.Errorf("render: capability radios %d and %d both resolve to UCI wifi-device section %q; radio targets are ambiguous. Re-probe capabilities before Preview or Apply", previous+1, i+1, target)
		}
		seen[target] = i
	}
	return nil
}

func validUCIIdentifier(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') &&
			(c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// orderedBands returns the requested bands in a stable order, so section
// ordering in the diff preview does not churn between renders.
func orderedBands(bands []model.Band) []model.Band {
	order := map[model.Band]int{model.Band2G: 0, model.Band5G: 1, model.Band6G: 2}
	out := append([]model.Band(nil), bands...)
	sort.Slice(out, func(i, j int) bool { return order[out[i]] < order[out[j]] })
	return out
}

// radioIsDisabled reports a radio the device has switched off.
//
// Only an explicit "1" counts. An absent option means enabled — that is UCI's
// own default and what every healthy device in the lab reports — and a radio we
// could not read anything about must not be accused of being off, because the
// warning tells an operator to go and change something.
func radioIsDisabled(existing Existing, radio string) bool {
	sec, ok := existing.In("wireless")[radio]
	if !ok {
		return false
	}
	return sec["disabled"] == "1"
}

// radioBySection finds the capability record for a UCI radio section, or nil
// when the section matches none. Nil means "we do not know which radio", which
// callers must treat as "could be any of them" rather than as "none".
func radioBySection(caps *capability.Registry, section string) *capability.Radio {
	if caps == nil {
		return nil
	}
	for i := range caps.Radios {
		if radioSection(caps.Radios[i]) == section {
			return &caps.Radios[i]
		}
	}
	return nil
}

// withLiveChannels overlays each radio's channel from the device's own wireless
// config, keeping the capability record's value as the fallback.
//
// Defects that key on the channel judge a number frozen at adoption otherwise.
// The controller does not manage channels, so that number can only change
// behind its back — and it then fails in both directions: silent when the
// operator moves a radio ONTO a DFS channel after adoption, and crying wolf
// forever after they move it off.
//
// The snapshot is kept as the fallback rather than replaced. A radio set to
// `channel auto` has no numeric value in UCI at all, and the probe's iwinfo
// reading is then the only evidence of what the radio actually picked —
// dropping it would go silent on an ACS-selected DFS channel, which is the
// case the warning is most for.
func withLiveChannels(caps *capability.Registry, existing Existing) *capability.Registry {
	if caps == nil {
		return nil
	}
	wireless := existing.In("wireless")
	if len(wireless) == 0 {
		return caps
	}
	out := *caps
	out.Radios = append([]capability.Radio(nil), caps.Radios...)
	for i := range out.Radios {
		sec, ok := wireless[radioSection(out.Radios[i])]
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(sec["channel"])); err == nil && n > 0 {
			out.Radios[i].Channel = n
		}
	}
	return &out
}

// undetermined reports a feature whose state could not be established.
//
// The whole reason Retain exists: Absent and NotObservable both render
// nothing, and only one of them is a decision.
func undetermined(caps *capability.Registry, f capability.Feature) bool {
	return caps != nil && !caps.State(f).Decided()
}

// retain marks a section Prune must not delete, and tells the operator when
// that actually protected something.
//
// The message is emitted only when the section is really there and really
// ours. A note saying "the existing X was left alone" about a device that has
// no X is the kind of reassurance that teaches people to stop reading these.
func (d *Doc) retain(rep *Report, existing Existing, name, reason string) {
	d.Retain = append(d.Retain, SectionRef{Config: "wireless", Name: name})
	if existing.OwnedIn("wireless", name) {
		rep.Omissions = append(rep.Omissions, Omission{
			WLAN: name, Reason: reason, Kind: KindUndetermined})
	}
}

// reportBlind says which of our sections survive only because this render
// could not see well enough to decide about them.
//
// Without it the preview reads "no changes" for a device whose config we can no
// longer account for, which is a clean bill of health from a check that did not
// run — the same silence the hardware-unidentified warning exists to break.
func reportBlind(doc *Doc, rep *Report, existing Existing) {
	wanted := map[SectionRef]bool{}
	for _, s := range doc.Sections {
		wanted[SectionRef{s.Config, s.Name}] = true
	}
	for _, config := range doc.Blind {
		var kept []string
		for name := range existing.In(config) {
			if !wanted[SectionRef{config, name}] && existing.OwnedIn(config, name) {
				kept = append(kept, name)
			}
		}
		if len(kept) == 0 {
			continue
		}
		sort.Strings(kept)
		rep.Omissions = append(rep.Omissions, Omission{
			WLAN: config, Kind: KindUndetermined,
			Reason: fmt.Sprintf("%s configuration on this device could not be "+
				"determined, so these sections we own are left exactly as they "+
				"are rather than removed: %s. Nothing here is a statement that "+
				"they are unwanted — it means the check that would have decided "+
				"never ran", config, strings.Join(kept, ", ")),
		})
	}
}

// wantsVLAN reports whether the site asks for any wired VLAN at all.
//
// Blindness about the port layout only matters when something needed it. With
// no VLAN network in the model, rendering nothing into network/dhcp/firewall
// is a decision about the model rather than ignorance about the device, and
// pruning our stale sections there stays correct.
func wantsVLAN(site model.Site) bool {
	for _, n := range site.Networks {
		if n.Enabled && n.VLAN > 1 {
			return true
		}
	}
	return false
}

// addOwned appends a section unless the device already has one with that name
// that we did not write.
//
// The ownership rule, in the one place all the wired sections pass through: a
// section with our name that is not ours aborts rather than being overwritten.
func addOwned(doc *Doc, rep *Report, existing Existing, sec Section) {
	for _, wanted := range doc.Sections {
		if wanted.Config != sec.Config || wanted.Name != sec.Name {
			continue
		}
		rep.Conflicts = append(rep.Conflicts, Conflict{
			Config: sec.Config, Section: sec.Name,
			Reason: "the desired site state renders " + sec.Config + "." + sec.Name +
				" more than once. Distinct site names can collapse to the same UCI " +
				"section after normalization; applying either copy would silently let " +
				"one claim overwrite the other. Rename the colliding site objects so " +
				"they remain distinct after lowercasing, mapping hyphens and spaces to " +
				"underscores, and removing other punctuation.",
		})
		return
	}
	if vals, exists := existing.In(sec.Config)[sec.Name]; exists && vals[OwnershipTag] != "1" {
		rep.Conflicts = append(rep.Conflicts, Conflict{
			Config: sec.Config, Section: sec.Name,
			Reason: "a section named " + sec.Name + " already exists in " +
				sec.Config + " without oonfeeWRT's ownership marker (option " +
				OwnershipTag + " '1'), so it was written by hand or by an older " +
				"install — and oonfeeWRT never overwrites config it did not " +
				"write. To unblock this apply, rename or delete that section on " +
				"the device, or add `option " + OwnershipTag + " '1'` to it if it " +
				"really is ours from a previous install.",
		})
		return
	}
	doc.Sections = append(doc.Sections, sec)
}

// gateKind classifies a refused gate by whether it decided anything.
func gateKind(caps *capability.Registry, f capability.Feature) OmissionKind {
	if undetermined(caps, f) {
		return KindUndetermined
	}
	return KindUnclassified
}

// radioKind classifies a missing band by whether we know it is missing.
func radioKind(radiosUnknown bool) OmissionKind {
	if radiosUnknown {
		return KindUndetermined
	}
	return KindUnclassified
}

// unreadableFix is the remedy for hardware-unidentified, which has two causes
// and only ever offered the remedy for one.
//
// The warning fires when radios exist and none reported a hardware name, OR
// when the radio list itself could not be read. It said "apply a WLAN and
// re-probe" for both — and in the second case that is impossible: the same
// condition makes radiosByBand return an empty map, every band lookup misses,
// and NO wifi-iface is rendered, so there is no WLAN to apply. Re-probing then
// reads the same refused list.
//
// STATUS §6 records this exact string as the lesson about advice that cannot
// work. §5as fixed the DELETION it caused and left the sentence standing.
func unreadableFix(caps *capability.Registry) string {
	if caps != nil && len(caps.Radios) == 0 {
		return "This device's radio list could not be read at all, so no WLAN " +
			"can be rendered here and applying one will not change that — there " +
			"is nothing to apply. The list comes from luci-rpc.getWirelessDevices " +
			"and iwinfo.devices, both of which the device's access-control file " +
			"must grant. Re-adopt the device from the Devices screen: adoption " +
			"rewrites that file, and the current one grants both. Then re-probe."
	}
	return "Apply a WLAN and re-probe; once a radio is broadcasting it reports " +
		"what it is."
}

// readoptFix is the action behind every "the controller could not read this"
// message, said once so the four that share it cannot drift apart.
//
// Each of them stopped at the diagnosis. That is the honest half — a refused
// check is not a missing capability — but an operator reading "the check could
// not run" and nothing else has been told they have a problem and not what
// moves it. The ACL the controller ships grants every one of these calls, and
// adoption is what writes it.
const readoptFix = "Re-adopt this device from the Devices screen — adoption " +
	"rewrites its access-control file, and the one the controller ships grants " +
	"this — then re-probe from the device's screen."

// exampleCIDR is a plausible address for a VLAN, for use in an error about a
// malformed one. Concrete beats "in CIDR form".
func exampleCIDR(vlan int) string {
	if vlan < 1 || vlan > 254 {
		return "192.168.20.1/24"
	}
	return fmt.Sprintf("192.168.%d.1/24", vlan)
}
