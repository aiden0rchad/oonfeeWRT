package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/render"
)

// 802.11r/k/v status per SSID: desired, read back, runtime.
//
// # Where each column comes from
//
//   - Desired: render.Render over the site model and the stored capability
//     record, with no device state. It is what the site settings ask for. It
//     is not a promise that an apply writes it: the real apply also checks
//     the device's configuration (a foreign section, an SSID collision) and
//     can hold a section back, which this report does not repeat.
//   - Read back: the ieee80211r, ieee80211k and bss_transition options of each
//     wifi-iface in luci-rpc.getWirelessDevices, already fetched on the
//     15-minute rediscovery cadence and after every apply. Configuration
//     evidence only. That reply is netifd's wireless status, which leaves out
//     a disabled section, so a section missing from it is never read as a
//     section missing from UCI.
//   - Runtime: hostapd get_status, already the baseline call for every BSS.
//     Stock OpenWrt carries no field that states whether r, k or v is on. The
//     one counter that proves anything is rrm.neighbor_report_tx, which
//     hostapd increments only after checking rrm_neighbor_report, so a count
//     that rose between two close polls of the same BSS proves k was on then.
//     Nothing in the reply proves r or v, and nothing proves any of them off.
//
// No device request is added: every input is already collected.

// neighbourReportFresh is how long one observed rise of the neighbour report
// counter keeps runtime k at "on", counted from the poll that saw it.
//
// A rise proves k was on at that moment, not that it still is. A change of k
// in the read-back clears the evidence (an apply may reload the BSS in place
// and keep the counter), but a change made on the device outside the
// controller is only seen on the next read-back, so the evidence also ages
// out. After this window the reading falls back to unknown.
const neighbourReportFresh = time.Hour

// neighbourReportMaxGap is the longest interval between two get_status
// answers across which a rise of the counter counts. Over a longer gap the
// rise could have happened near its start, or the BSS could have restarted and
// climbed past the old count, so the rise would date evidence wrongly. It is
// twice the collector's longest automatic poll interval.
const neighbourReportMaxGap = 2 * collector.DefaultMaxInterval

// bssRoaming is the runtime half for one running BSS, bound to the identity it
// was observed under: a change of BSSID, broadcast SSID, UCI section or radio
// starts a new counting run.
type bssRoaming struct {
	bssid   string
	ssid    string
	section string
	radio   string
	at      time.Time
	rrm     *collector.RRMCounters
	wnm     *collector.WNMCounters
	// roseFrom and roseAt bound the last observed rise of
	// rrm.neighbor_report_tx: the poll before it and the poll that saw it.
	// Zero when no rise has been seen in this run.
	roseFrom, roseAt time.Time
}

// roamingFacts is the poll-derived input for one device, kept in RAM for the
// same reason meshFacts is: it describes right now.
type roamingFacts struct {
	// readBack is keyed by wifi-iface section; nil until a reply decoded.
	readBack   map[string]collector.RoamingConfig
	readBackAt time.Time
	// sections and radios map running interfaces to their section and radio,
	// from the same reply; an interface two radios claim is in neither.
	sections map[string]string
	radios   map[string]string
	bss      map[string]bssRoaming
	// bootAt is when the device last booted by the last poll's uptime, and
	// uptime that reading; zero when the last successful poll reported none.
	bootAt time.Time
	uptime int64
}

type roamingStore struct {
	mu   sync.Mutex
	byID map[int64]roamingFacts
}

// rebootSlack absorbs the poll's own duration and clock jitter when two
// uptime readings are turned into boot times.
const rebootSlack = 30 * time.Second

// uptimeSlop covers what the latest possible boot time does not see in a
// poll's own timing: uptime is whole seconds (Linux rounds it up), and the
// batch carrying system.info leaves a moment after the poll's At. Larger only
// ends more runs.
const uptimeSlop = 2 * time.Second

func (m *roamingStore) put(s collector.Snapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byID == nil {
		m.byID = map[int64]roamingFacts{}
	}
	f := m.byID[s.DeviceID]
	// A section whose configured neighbour-report gate changed may have been
	// reloaded in place with its counter kept, so its whole run ends: the
	// first answer at or after the change is the new baseline, and no rise is
	// counted from a sample taken before it.
	kChanged := map[string]bool{}
	// The configuration rides the slow cadence; a poll without it carries the
	// last answer forward rather than erasing it.
	if s.WirelessRoaming != nil {
		for sec, cfg := range s.WirelessRoaming {
			if old, ok := f.readBack[sec]; ok && (old.RRM != cfg.RRM || old.NeighborReport != cfg.NeighborReport) {
				kChanged[sec] = true
			}
		}
		f.readBack, f.readBackAt = s.WirelessRoaming, s.At
		// An interface two radios claim has no radio in IfaceRadios (the
		// decoder drops the disputed claim) but keeps a section: drop it here
		// too, so neither claim's hostapd answer is filed under a section.
		sections := make(map[string]string, len(s.IfaceSections))
		for iface, sec := range s.IfaceSections {
			if _, claimed := s.IfaceRadios[iface]; claimed {
				sections[iface] = sec
			}
		}
		f.sections, f.radios = sections, s.IfaceRadios
	}
	// A reboot restarts every counter, and one that climbs back past its old
	// value would read as a rise: a run is kept only while the uptime proves
	// the device booted before the last poll began, which is before that
	// poll's counters were read. system.info answered within this poll's
	// batch, so no later than AnsweredBy (the batch's return, which unlike
	// At+Duration counts the time spent before the batch was sent); the
	// latest boot its uptime allows is that less the uptime (plus the slop).
	// A reboot just after the last sample cannot pass this however high the
	// new uptime has climbed. The boot time must also match the last one
	// (within the slack), with the uptime not lower than before. A successful
	// poll without uptime, or without the time its batch returned, cannot
	// rule a reboot out: it ends every run and keeps nothing as a baseline,
	// so the next poll with both starts again.
	rebooted, unproven := false, false
	if s.OK() {
		if s.UptimeUnknown || s.AnsweredBy.IsZero() {
			rebooted, unproven = true, true
			f.bootAt, f.uptime = time.Time{}, 0
		} else {
			up := time.Duration(s.Uptime) * time.Second
			bootAt := s.At.Add(-up)
			if !f.bootAt.IsZero() {
				lastPoll := f.bootAt.Add(time.Duration(f.uptime) * time.Second)
				latestBoot := s.AnsweredBy.Add(uptimeSlop - up)
				rebooted = !latestBoot.Before(lastPoll) || bootAt.Sub(f.bootAt) > rebootSlack || s.Uptime < f.uptime
			}
			f.bootAt, f.uptime = bootAt, s.Uptime
		}
	}
	bss := map[string]bssRoaming{}
	if s.OK() && !rebooted {
		// A failed poll is a break in the evidence: every run ends and the
		// next answer starts again. The read-back above is configuration
		// and is kept.
		for iface, b := range f.bss {
			if !kChanged[b.section] {
				bss[iface] = b
			}
		}
	}
	// A get_status that failed or did not decode ends that BSS's run, whether
	// or not get_clients answered for it.
	for _, deg := range s.Degraded {
		if iface, ok := strings.CutPrefix(deg.Object, "hostapd."); ok && deg.Method == "get_status" {
			delete(bss, iface)
		}
	}
	answered := map[string]bool{}
	for _, ap := range s.APs {
		if ap.BSSID == "" {
			// BSSID is set by get_status alone: this BSS was asked on this
			// poll (get_clients answered for it) and get_status did not
			// answer. The next answer starts a new run.
			delete(bss, ap.Iface)
			continue
		}
		answered[ap.Iface] = true
		prev, seen := bss[ap.Iface]
		next := bssRoaming{bssid: ap.BSSID, ssid: ap.SSID, section: f.sections[ap.Iface], radio: f.radios[ap.Iface],
			at: s.At, rrm: ap.RRM, wnm: ap.WNM}
		sameRun := seen && prev.bssid == next.bssid && prev.ssid == next.ssid && prev.section == next.section &&
			prev.radio == next.radio &&
			prev.rrm != nil && ap.RRM != nil && ap.RRM.NeighborReportTx >= prev.rrm.NeighborReportTx &&
			s.At.Sub(prev.at) <= neighbourReportMaxGap
		if sameRun {
			next.roseFrom, next.roseAt = prev.roseFrom, prev.roseAt
			if ap.RRM.NeighborReportTx > prev.rrm.NeighborReportTx {
				next.roseFrom, next.roseAt = prev.at, s.At
			}
		}
		// Anything else (a new BSSID, SSID or section, a counter that went
		// down, appeared or vanished, a gap too long to date a rise) is a
		// different counting run, and the old run's evidence says nothing.
		bss[ap.Iface] = next
	}
	if s.APsFresh {
		// Every BSS the device runs answered on this poll, so one that did
		// not appear is not running any more.
		for iface := range bss {
			if !answered[iface] {
				delete(bss, iface)
			}
		}
	}
	if unproven {
		bss = nil
	}
	f.bss = bss
	m.byID[s.DeviceID] = f
}

func (m *roamingStore) get(deviceID int64) roamingFacts {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byID[deviceID]
}

func (m *roamingStore) forget(deviceID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, deviceID)
}

const (
	flagOn      = "on"
	flagOff     = "off"
	flagUnknown = "unknown"
	flagMixed   = "mixed"

	driftYes     = "yes"
	driftNo      = "no"
	driftUnknown = "unknown"
)

// RoamingStatusReport is the per-SSID roaming status of the whole site.
//
// Reads nothing from any device.
func (d *Daemon) RoamingStatusReport(ctx context.Context) (*api.RoamingStatusResult, error) {
	site, err := d.Store.Site(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := d.Store.Devices(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := &api.RoamingStatusResult{SSIDs: []api.RoamingSSID{}, Skipped: []api.RoamingSkip{}}
	rows := map[int][]api.RoamingAP{}
	notCompared := map[int][]api.RoamingSkip{}
	// orphanSSID names WLANs deleted from the settings by the SSID a device
	// still reports for their section.
	orphanSSID := map[int]string{}
	wlanByID := map[int]model.WLAN{}
	for _, w := range site.WLANs {
		wlanByID[w.ID] = w
	}
	for _, dev := range devices {
		if !dev.Adopted() || !deviceFunctions(dev).Wireless() {
			continue
		}
		owned, err := d.Store.OwnedSections(ctx, dev.ID)
		if err != nil {
			return nil, err
		}
		// WLAN sections the controller wrote to this device and still owns:
		// the ones an apply would prune if the render no longer wants them.
		ownedWLAN := map[string]int{}
		for _, o := range owned {
			if o.Config != "wireless" {
				continue
			}
			if id, ok := wlanIDFromSection(o.Section); ok {
				ownedWLAN[o.Section] = id
			}
		}
		wanted := site.WLANsFor(dev.ID)
		if len(wanted) == 0 && len(ownedWLAN) == 0 {
			continue
		}
		// Every WLAN this device carries or may still carry: the ones the
		// settings put on it and the ones it holds sections for.
		affected := map[int]bool{}
		for _, w := range wanted {
			affected[w.ID] = true
		}
		for _, id := range ownedWLAN {
			affected[id] = true
		}
		incomplete := func(id int, reason string) {
			for _, n := range notCompared[id] {
				if n.DeviceID == dev.ID {
					return
				}
			}
			notCompared[id] = append(notCompared[id], api.RoamingSkip{DeviceID: dev.ID, DeviceName: dev.Name, Reason: reason})
		}
		skip := func(reason string) {
			out.Skipped = append(out.Skipped, api.RoamingSkip{DeviceID: dev.ID, DeviceName: dev.Name, Reason: reason})
			for id := range affected {
				incomplete(id, reason)
			}
		}
		if !dev.Configurable() {
			// A monitor-only device has no desired configuration to compare.
			out.Skipped = append(out.Skipped, api.RoamingSkip{DeviceID: dev.ID, DeviceName: dev.Name,
				Reason: "monitor-only: the controller writes nothing to it, so there is no desired configuration"})
			continue
		}
		caps, err := deviceCaps(dev)
		if err != nil {
			skip(err.Error())
			continue
		}
		doc, _, err := render.Render(site, renderDevice(dev), caps, render.Existing{})
		if err != nil {
			skip(err.Error())
			continue
		}
		if !doc.Decided("wireless", "") {
			skip("its radios could not be read, so the controller cannot say what it would want on them")
			continue
		}
		bands := render.RadioBands(caps)
		facts := d.roaming.get(dev.ID)
		add := func(id int, row api.RoamingAP) {
			row.DeviceID, row.DeviceName = dev.ID, dev.Name
			row.Band = string(bands[row.Radio])
			rows[id] = append(rows[id], row)
		}
		rendered := map[string]bool{}
		for _, sec := range doc.Sections {
			if sec.Config != "wireless" || sec.Type != "wifi-iface" {
				continue
			}
			id, ok := wlanIDFromSection(sec.Name)
			if !ok {
				continue
			}
			rendered[sec.Name] = true
			add(id, roamingRow(sec, facts, now))
		}
		// A section the render could not decide about (its VLAN attachment
		// could not be observed) has no desired value: this device's
		// comparison for that WLAN is incomplete.
		for _, r := range doc.Retain {
			if r.Config != "wireless" {
				continue
			}
			if id, ok := wlanIDFromSection(r.Name); ok {
				incomplete(id, "the controller could not observe the wired network well enough to decide whether "+
					"this SSID's VLAN attachment is usable there, so it has no desired value for section "+r.Name)
			}
		}
		// A section the controller owns and the render no longer produces
		// (the WLAN was deleted, left this device's group, was disabled, or
		// was overridden off here) can still broadcast until an apply prunes
		// it. One the read-back shows is listed; one it does not show may be
		// gone, disabled or unnamed, so that WLAN's comparison here is
		// incomplete rather than clean.
		for name, id := range ownedWLAN {
			if rendered[name] || !doc.Decided("wireless", name) {
				continue
			}
			cfg, onDevice := facts.readBack[name]
			if !onDevice {
				incomplete(id, "the controller owns section "+name+" there, which the device's wireless status does "+
					"not list: it may be gone, disabled or unnamed")
				continue
			}
			if _, known := wlanByID[id]; !known && orphanSSID[id] == "" {
				orphanSSID[id] = cfg.SSID
			}
			add(id, pendingRemovalRow(name, cfg, facts, now))
		}
	}
	emit := func(w model.WLAN) {
		aps := rows[w.ID]
		if len(aps) == 0 && len(notCompared[w.ID]) == 0 {
			return
		}
		s := roamingSSID(w, aps)
		if nc := notCompared[w.ID]; len(nc) > 0 {
			sort.Slice(nc, func(i, j int) bool { return nc[i].DeviceName < nc[j].DeviceName })
			s.NotCompared = nc
			if s.Drift == driftNo {
				s.Drift = driftUnknown
			}
		}
		if _, known := wlanByID[w.ID]; !known {
			s.DesiredNote = "This WLAN is no longer in the site settings. The name shown is the SSID the device " +
				"reported for it."
		}
		out.SSIDs = append(out.SSIDs, s)
	}
	for _, w := range site.WLANs {
		emit(w)
	}
	// WLANs deleted from the settings whose sections a device still shows,
	// and ones whose only devices could not be compared: those are still
	// listed, under the name a device reported or their ID.
	for id := range notCompared {
		if _, known := wlanByID[id]; !known {
			if _, listed := orphanSSID[id]; !listed {
				orphanSSID[id] = ""
			}
		}
	}
	orphans := make([]int, 0, len(orphanSSID))
	for id := range orphanSSID {
		orphans = append(orphans, id)
	}
	sort.Ints(orphans)
	for _, id := range orphans {
		name := orphanSSID[id]
		if name == "" {
			name = fmt.Sprintf("Deleted WLAN %d", id)
		}
		emit(model.WLAN{ID: id, SSID: name})
	}
	return out, nil
}

// pendingRemovalRow is an owned section the render no longer wants, read
// under the SSID and radio the device reported for it.
func pendingRemovalRow(name string, cfg collector.RoamingConfig, f roamingFacts, now time.Time) api.RoamingAP {
	row := roamingRow(render.Section{Config: "wireless", Type: "wifi-iface", Name: name,
		Values: map[string]string{"device": cfg.Radio, "ssid": cfg.SSID}}, f, now)
	row.PendingRemoval = true
	if cfg.Owned {
		row.Drift = driftYes
		row.DriftReason = "The site settings no longer put this SSID on this radio, but the device still has the " +
			"section, with the controller's ownership marker. An apply removes it."
		return row
	}
	// The controller recorded writing this section, but the read-back does
	// not show the marker that lets an apply remove it: it may have been
	// replaced by hand under the same name, or the reply leaves the option
	// out. Unverified ownership is not drift.
	row.Drift = driftUnknown
	row.DriftReason = "The site settings no longer put this SSID on this radio, and the controller once wrote " +
		"this section. The read back does not show its ownership marker, so whether it is still the controller's " +
		"(and an apply would remove it) is not known."
	return row
}

// roamingRow is one rendered wifi-iface against what the device showed.
func roamingRow(sec render.Section, f roamingFacts, now time.Time) api.RoamingAP {
	row := api.RoamingAP{
		Section: sec.Name, Radio: sec.Values["device"],
		Desired: api.RoamingFlags{
			R: desiredFlag(sec.Values["ieee80211r"]),
			K: desiredFlag(sec.Values["ieee80211k"]),
			V: desiredFlag(sec.Values["bss_transition"]),
		},
		ReadBack: api.RoamingFlags{R: flagUnknown, K: flagUnknown, V: flagUnknown},
		Runtime:  api.RoamingFlags{R: flagUnknown, K: flagUnknown, V: flagUnknown},
	}
	var ifaces []string
	for iface, section := range f.sections {
		if section == sec.Name {
			ifaces = append(ifaces, iface)
		}
	}
	sort.Strings(ifaces)
	if len(ifaces) == 1 {
		row.Iface = ifaces[0]
	}

	// Read back.
	cfg, present := f.readBack[sec.Name]
	switch {
	case f.readBack == nil:
		row.ReadBackNote = "The device's wireless configuration has not been read since the controller started."
	case present:
		at := f.readBackAt.Unix()
		row.ReadBackAt = &at
		read := api.RoamingFlags{R: readBackFlag(cfg.FT), K: readBackFlag(cfg.RRM), V: readBackFlag(cfg.BTM)}
		if other, _, _ := readBackIdentity(cfg, sec.Values["device"], sec.Values["ssid"]); other != "" {
			// The section is another network: its values stay out of this
			// SSID's read back (and its fold) and are named as that network's.
			row.ReadBackNote = fmt.Sprintf("The device's section is %s, with r %s, k %s and v %s; those values "+
				"belong to it and are not shown as this SSID's.", other, read.R, read.K, read.V)
			break
		}
		row.ReadBack = read
		row.ReadBackNote = readBackNote(cfg)
	default:
		at := f.readBackAt.Unix()
		row.ReadBackAt = &at
		row.ReadBackNote = "Section " + sec.Name + " is not in the wireless status the device reported. That list " +
			"leaves out a disabled section and one the device did not name, so the section may be missing, " +
			"disabled or unnamed."
	}
	row.Drift, row.DriftReason = roamingDrift(row, cfg, present, sec)

	// Runtime.
	const rv = "hostapd reports no field that says whether 802.11r or 802.11v is on."
	row.RuntimeNote = rv
	want := sec.Values["ssid"]
	b, seen := f.bss[row.Iface]
	switch {
	case len(ifaces) > 1:
		row.RuntimeNote = "The device maps more than one running interface (" + strings.Join(ifaces, ", ") +
			") to this section, so neither hostapd answer can be attributed to it. " + rv
		return row
	case row.Iface == "":
		row.RuntimeNote = "No running interface is mapped to this section, so hostapd could not be read for it. " + rv
		return row
	case !seen:
		row.RuntimeNote = "hostapd has not answered for " + row.Iface + " since the controller started or since " +
			"its last missed answer. " + rv
		return row
	case b.section != sec.Name:
		row.RuntimeNote = "hostapd's last answer for " + row.Iface + " came while it belonged to another section, " +
			"so it is not used here. " + rv
		return row
	case sec.Values["device"] != "" && b.radio != sec.Values["device"]:
		row.RuntimeNote = fmt.Sprintf("hostapd's answer for %s came from a BSS on %s, not on %s where this row "+
			"belongs, so it is not used here. %s", row.Iface, radioOrUnknown(b.radio), sec.Values["device"], rv)
		return row
	case want != "" && b.ssid != want:
		row.RuntimeNote = fmt.Sprintf("hostapd is broadcasting %q on %s, not %q, so its counters belong to the "+
			"other name. %s", b.ssid, row.Iface, want, rv)
		return row
	}
	at := b.at.Unix()
	row.RuntimeAt = &at
	if b.wnm != nil {
		row.Transition = &api.RoamingTransitionCounts{
			QueriesReceived: b.wnm.BSSTransitionQueryRx, RequestsSent: b.wnm.BSSTransitionRequestTx,
			ResponsesReceived: b.wnm.BSSTransitionResponseRx,
		}
	}
	if b.rrm == nil {
		row.RuntimeNote = "This hostapd does not report the neighbour report counter. " + rv
		return row
	}
	counted := b.rrm.NeighborReportTx
	row.NeighbourReportsCounted = &counted
	if !b.roseAt.IsZero() {
		from, to := b.roseFrom.Unix(), b.roseAt.Unix()
		row.NeighbourReportRoseFrom, row.NeighbourReportRoseAt = &from, &to
	}
	switch {
	case !b.roseAt.IsZero() && now.Sub(b.roseAt) <= neighbourReportFresh:
		row.Runtime.K = flagOn
		row.RuntimeNote = "k was observed on: hostapd's neighbour report counter rose between two polls, and " +
			"hostapd counts a report only while rrm_neighbor_report is on. " + rv
	case !b.roseAt.IsZero():
		// The wording assumes neighbourReportFresh is an hour.
		row.RuntimeNote = "k is unknown: the last rise of the neighbour report counter is more than an hour " +
			"old. " + rv
	default:
		row.RuntimeNote = "k is unknown: the neighbour report counter has not risen between two polls. It stays " +
			"still when k is off and also when no client asks. " + rv
	}
	return row
}

func desiredFlag(v string) string {
	switch v {
	case "1":
		return flagOn
	case "0":
		return flagOff
	}
	return flagUnknown
}

func readBackFlag(f collector.ConfigFlag) string {
	switch f {
	case collector.FlagOn:
		return flagOn
	case collector.FlagOff:
		return flagOff
	}
	return flagUnknown
}

func readBackNote(c collector.RoamingConfig) string {
	var notSet, odd []string
	for _, o := range []struct {
		name string
		flag collector.ConfigFlag
	}{{"ieee80211r", c.FT}, {"ieee80211k", c.RRM}, {"bss_transition", c.BTM}} {
		switch o.flag {
		case collector.FlagNotSet:
			notSet = append(notSet, o.name)
		case collector.FlagUnrecognised:
			odd = append(odd, o.name)
		}
	}
	note := ""
	if len(notSet) > 0 {
		note = "Not set on the device, so its OpenWrt default applies, which the controller does not assume: " +
			strings.Join(notSet, ", ") + "."
	}
	if len(odd) > 0 {
		if note != "" {
			note += " "
		}
		note += "Set to a value that is not a UCI boolean: " + strings.Join(odd, ", ") + "."
	}
	return note
}

func radioOrUnknown(radio string) string {
	if radio == "" {
		return "a radio the device did not name"
	}
	return radio
}

// readBackIdentity checks that a read-back section is the desired network:
// listed once, as an access point, with the desired configured SSID on the
// desired radio. When it is not, other describes what the section is, and
// drift and reason are the verdict: "yes" where the section is known to be
// something else, "unknown" where it cannot be tied to anything.
func readBackIdentity(cfg collector.RoamingConfig, wantRadio, wantSSID string) (other, drift, reason string) {
	switch {
	case cfg.Ambiguous:
		return "listed under more than one radio", driftUnknown,
			"The device lists this section under more than one radio, so which entry it is cannot be told."
	case cfg.Radio != "" && wantRadio != "" && cfg.Radio != wantRadio:
		return fmt.Sprintf("on %s", cfg.Radio), driftYes,
			fmt.Sprintf("The device has this section on %s; desired puts it on %s.", cfg.Radio, wantRadio)
	case cfg.Mode == "":
		return "listed with no mode", driftUnknown,
			"The read back carries no mode for this section, so it cannot be tied to this access point."
	case cfg.Mode != "ap":
		return fmt.Sprintf("configured as %s", cfg.Mode), driftYes,
			fmt.Sprintf("The device has this section configured as %s, not as an access point.", cfg.Mode)
	case cfg.SSID == "":
		return "listed with no SSID", driftUnknown,
			"The read back carries no SSID for this section, so its values cannot be tied to this network."
	case wantSSID != "" && cfg.SSID != wantSSID:
		return fmt.Sprintf("configured with SSID %q", cfg.SSID), driftYes,
			fmt.Sprintf("The device's section is configured with SSID %q; desired is %q. Its r, k and v belong to "+
				"that name, so they are not compared.", cfg.SSID, wantSSID)
	}
	return "", "", ""
}

// neighbourReportFlag is the effective rrm_neighbor_report: the explicit
// option, or ieee80211k when it is not set (the wifi scripts' default).
func neighbourReportFlag(cfg collector.RoamingConfig) string {
	if cfg.NeighborReport == collector.FlagNotSet {
		return readBackFlag(cfg.RRM)
	}
	return readBackFlag(cfg.NeighborReport)
}

// roamingDrift compares desired with read back, letter by letter, and the
// renderer's explicit rrm_neighbor_report beside k (it can turn neighbour
// reports off under ieee80211k=1). Runtime is never part of it: a runtime
// "unknown" is not a disagreement. A section the read-back does not list is
// not compared: see the read-back note. Nothing is compared until the
// section is known to be the desired network.
func roamingDrift(row api.RoamingAP, cfg collector.RoamingConfig, present bool, sec render.Section) (string, string) {
	if !present {
		return driftUnknown, ""
	}
	if other, drift, reason := readBackIdentity(cfg, sec.Values["device"], sec.Values["ssid"]); other != "" {
		return drift, reason
	}
	var got, want []string
	known := true
	for _, l := range []struct{ name, want, got string }{
		{"r", row.Desired.R, row.ReadBack.R},
		{"k", row.Desired.K, row.ReadBack.K},
		{"v", row.Desired.V, row.ReadBack.V},
		{"rrm_neighbor_report", desiredFlag(sec.Values["rrm_neighbor_report"]), neighbourReportFlag(cfg)},
	} {
		if l.name == "rrm_neighbor_report" && (l.want == flagUnknown || cfg.NeighborReport == collector.FlagNotSet) {
			// Not managed by the render here, or not set on the device and
			// so following ieee80211k, which k already compares.
			continue
		}
		if l.want == flagUnknown || l.got == flagUnknown {
			known = false
			continue
		}
		if l.want != l.got {
			got = append(got, l.name+" "+l.got)
			want = append(want, l.name+" "+l.want)
		}
	}
	switch {
	case len(got) > 0:
		return driftYes, "Read back has " + strings.Join(got, " and ") + "; desired has " + strings.Join(want, " and ") + "."
	case known:
		return driftNo, ""
	}
	return driftUnknown, "Not every value could be compared."
}

// foldLetter is one letter of the SSID row: the value every radio agrees on,
// "mixed" where some are on and others off, and otherwise the one known value
// with how many radios showed it (the rest are unknown).
func foldLetter(values []string) (string, int) {
	n := map[string]int{}
	for _, v := range values {
		n[v]++
	}
	switch {
	case n[flagOn] > 0 && n[flagOff] > 0:
		return flagMixed, 0
	case n[flagOn] > 0:
		return flagOn, n[flagOn]
	case n[flagOff] > 0:
		return flagOff, n[flagOff]
	}
	return flagUnknown, len(values)
}

func foldFlags(rows []api.RoamingAP, get func(api.RoamingAP) api.RoamingFlags) (api.RoamingFlags, api.RoamingTally) {
	var r, k, v []string
	for _, a := range rows {
		f := get(a)
		r, k, v = append(r, f.R), append(k, f.K), append(v, f.V)
	}
	var flags api.RoamingFlags
	tally := api.RoamingTally{Of: len(rows)}
	flags.R, tally.R = foldLetter(r)
	flags.K, tally.K = foldLetter(k)
	flags.V, tally.V = foldLetter(v)
	return flags, tally
}

// roamingSSID folds one WLAN's rows into its row on the screen.
func roamingSSID(w model.WLAN, aps []api.RoamingAP) api.RoamingSSID {
	sort.SliceStable(aps, func(i, j int) bool {
		if aps[i].DeviceName != aps[j].DeviceName {
			return aps[i].DeviceName < aps[j].DeviceName
		}
		return aps[i].Radio < aps[j].Radio
	})
	if aps == nil {
		aps = []api.RoamingAP{}
	}
	out := api.RoamingSSID{WLANID: w.ID, SSID: w.SSID, APs: aps}
	var wanted []api.RoamingAP
	for _, a := range aps {
		if !a.PendingRemoval {
			wanted = append(wanted, a)
		}
	}
	out.Desired, out.DesiredTally = foldFlags(wanted, func(a api.RoamingAP) api.RoamingFlags { return a.Desired })
	out.ReadBack, out.ReadBackTally = foldFlags(aps, func(a api.RoamingAP) api.RoamingFlags { return a.ReadBack })
	out.Runtime, out.RuntimeTally = foldFlags(aps, func(a api.RoamingAP) api.RoamingFlags { return a.Runtime })
	if w.Roaming.FT && out.Desired.R == flagOff {
		out.DesiredNote = "802.11r is on for this WLAN but is not written: it is WPA2-PSK and the " +
			"compatibility warning was not accepted."
	}
	out.Drift = driftNo
	if len(aps) == 0 {
		out.Drift = driftUnknown
	}
	for _, a := range aps {
		switch a.Drift {
		case driftYes:
			out.DriftCount++
		case driftUnknown:
			if out.Drift == driftNo {
				out.Drift = driftUnknown
			}
		}
	}
	if out.DriftCount > 0 {
		out.Drift = driftYes
	}
	return out
}
