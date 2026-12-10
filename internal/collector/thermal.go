package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// Device temperature, read from the kernel's thermal zones through rpcd's
// file plugin inside the poll's own batch: no request of its own.
//
// What the sources say (pinned under phase-32/refs, SOURCES.md):
//
//   - A thermal zone is a parentless class device named thermal_zoneN, so its
//     real directory is /sys/devices/virtual/thermal/thermal_zoneN on every
//     board, with /sys/class/thermal/thermal_zoneN only a symlink to it
//     (kernel v5.15, v6.6, v6.12: thermal_core.c and drivers/base/core.c).
//   - Its temp file is a signed integer in millidegrees Celsius; type is the
//     zone's name. THERMAL_TEMP_INVALID is -274000.
//   - rpcd 25.12 and later re-check the ACL against the symlink-resolved path;
//     23.05 and 24.10 check only the request. The collector lists and reads
//     the real directory, so no symlink is followed on any release and the
//     ACL grants only that directory, not the /sys/class alias.
//   - No ubus object the ACL already grants (system.info, system.board,
//     luci-rpc, luci, iwinfo) carries a temperature.
//
// hwmon is not read: the pinned sources give it no single narrow,
// board-independent path to grant.
//
// The zone list (file.list of thermalDir) is taken on the slow rediscovery
// cadence and whenever a zone disappears; each full poll reads temp for every
// zone the last list named, and the poll that lists also re-reads every
// zone's type, so a reused zone number never keeps an old name.

const (
	thermalDir = "/sys/devices/virtual/thermal"
	// thermalMaxZones bounds the reads one poll adds (a zone's temp, and its
	// type on a listing poll: about 330 request bytes per zone), so the
	// batch stays far below the 48 KiB split. A board listing more zones
	// than this has its temperature unavailable with the reason; no zone is
	// read and no partial maximum is published.
	thermalMaxZones = 32
	// Valid readings, in millidegrees. The kernel's own invalid marker is
	// -274000; anything outside this range is not a router temperature.
	thermalMinMilli = -40_000
	thermalMaxMilli = 150_000
	// thermalTypeMax is THERMAL_NAME_LENGTH (20) less its terminator.
	thermalTypeMax = 19
)

// Exactly the names the ACL grants: thermal_zone0 to thermal_zone99, no
// leading zero, nothing after. Every one listed is read (up to
// thermalMaxZones), so the reading is the hottest of all of them.
var thermalZoneName = regexp.MustCompile(`^thermal_zone(0|[1-9][0-9]?)$`)

// Any zone the kernel can name; one this matches and thermalZoneName does
// not (thermal_zone100 and up) is a zone the grant does not cover.
var thermalAnyZoneName = regexp.MustCompile(`^thermal_zone[0-9]+$`)

// TempState says whether a poll produced a temperature and, if not, which
// kind of "no".
type TempState string

const (
	// TempNotRead: this snapshot carries no temperature reading at all.
	TempNotRead TempState = ""
	// TempMeasured: MilliC holds the hottest valid zone.
	TempMeasured TempState = "measured"
	// TempWaiting: the zones were listed on this poll, and their first
	// reading follows on the next.
	TempWaiting TempState = "waiting"
	// TempUnavailable: no sensor, a refused or failed read, or no zone gave a
	// usable value. Reason says which.
	TempUnavailable TempState = "unavailable"
)

// ZoneTemp is one thermal zone's reading.
type ZoneTemp struct {
	Zone   string // "thermal_zone0"
	Type   string // the zone's name, empty when not read
	MilliC int64
	Known  bool
	// Reason says why Known is false, in words for a person.
	Reason string
}

// TempReading is one poll's device temperature, or the reason it has none.
type TempReading struct {
	State  TempState
	Reason string
	// MilliC is the hottest valid zone, in millidegrees. Set only when
	// State is TempMeasured.
	MilliC int64
	// Sensor names the zone MilliC came from: its type, or its zone name.
	Sensor string
	// Zones lists every zone read this poll, in index order.
	Zones []ZoneTemp
}

// Measured reports the device temperature in degrees Celsius when there is one.
func (r TempReading) Measured() (float64, bool) {
	return float64(r.MilliC) / 1000, r.State == TempMeasured
}

const thermalAccessReason = "the router's access list does not let the controller read its thermal zones; " +
	"refreshing controller access on this device installs the current list, which grants it"

const thermalUncoveredReason = "the router has thermal zones numbered 100 or above, which the controller's access " +
	"does not cover, so its hottest zone is not known; no partial figure is shown"

// ThermalNoGrantReason is held when the stored capability probe found the
// read refused: the poll does not ask until access is refreshed.
const ThermalNoGrantReason = thermalAccessReason

func thermalZonePath(zone, file string) string { return thermalDir + "/" + zone + "/" + file }

func thermalListCall() call {
	return call{
		inv:      ubus.Invocation{Object: "file", Method: "list", Args: map[string]any{"path": thermalDir}},
		decode:   decodeThermalList,
		optional: true,
		thermal:  thermalList,
	}
}

func thermalReadCall(zone, file string) call {
	part := thermalTemp
	if file == "type" {
		part = thermalType
	}
	return call{
		inv: ubus.Invocation{Object: "file", Method: "read",
			Args: map[string]any{"path": thermalZonePath(zone, file)}},
		decode: func(raw json.RawMessage, s *Snapshot) error {
			data, err := fileData(raw)
			if err != nil {
				return err
			}
			if part == thermalType {
				s.thermalTypeRead(zone, data)
				return nil
			}
			s.thermalTempRead(zone, data)
			return nil
		},
		optional:    true,
		thermal:     part,
		thermalZone: zone,
	}
}

// Parts of the temperature read, carried on each call.
const (
	thermalList = "list"
	thermalTemp = "temp"
	thermalType = "type"
)

func fileData(raw json.RawMessage) (string, error) {
	var v struct {
		Data *string `json:"data"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Data == nil {
		return "", errors.New("file.read did not answer with a data field")
	}
	return *v.Data, nil
}

func decodeThermalList(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Entries *[]struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || v.Entries == nil {
		return errors.New("file.list did not answer with an entries list")
	}
	zones := []string{}
	uncovered := false
	for _, e := range *v.Entries {
		switch {
		case thermalZoneName.MatchString(e.Name):
			zones = append(zones, e.Name)
		case thermalAnyZoneName.MatchString(e.Name):
			uncovered = true
		}
	}
	sort.Slice(zones, func(i, j int) bool { return thermalIndex(zones[i]) < thermalIndex(zones[j]) })
	s.thermal.listed = true
	s.thermal.zones = zones
	s.thermal.uncovered = uncovered
	return nil
}

func thermalIndex(zone string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(zone, "thermal_zone"))
	return n
}

// parseThermalTemp reads one temp file. Errors are controller-written text:
// the router's bytes never reach a reason.
func parseThermalTemp(data string) (int64, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(data), 10, 64)
	if err != nil {
		return 0, errors.New("the sensor's reading is not a whole number of millidegrees")
	}
	if v == -274000 {
		return 0, errors.New("the sensor reports no valid temperature (the kernel's invalid-reading marker)")
	}
	if v < thermalMinMilli || v > thermalMaxMilli {
		return 0, errors.New("the sensor's reading is outside -40 to 150 °C, so it is not used")
	}
	return v, nil
}

func (s *Snapshot) thermalTempRead(zone, data string) {
	z := s.thermalZone(zone)
	if v, err := parseThermalTemp(data); err != nil {
		z.Reason = err.Error()
	} else {
		z.MilliC, z.Known = v, true
	}
}

// thermalTypeRead keeps a zone's name only when it is printable ASCII of
// at most THERMAL_NAME_LENGTH-1 bytes, as the kernel writes it; anything else
// leaves the zone named by its index.
func (s *Snapshot) thermalTypeRead(zone, data string) {
	name := strings.TrimSpace(data)
	if name == "" || len(name) > thermalTypeMax {
		return
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x21 || name[i] > 0x7e {
			return
		}
	}
	if s.thermal.types == nil {
		s.thermal.types = map[string]string{}
	}
	s.thermal.types[zone] = name
}

func (s *Snapshot) thermalZone(zone string) *ZoneTemp {
	if s.thermal.read == nil {
		s.thermal.read = map[string]*ZoneTemp{}
	}
	z := s.thermal.read[zone]
	if z == nil {
		z = &ZoneTemp{Zone: zone}
		s.thermal.read[zone] = z
	}
	return z
}

// thermalPoll is one poll's raw temperature evidence; settleThermal turns it
// into Snapshot.Temp.
type thermalPoll struct {
	asked   bool // the poll carried any temperature call
	listDue bool // the poll asked for the zone list
	listed  bool // the list answered and decoded
	missing bool // the list answered NOT_FOUND: no thermalDir
	// uncovered: the list named a zone the grant does not cover (100 and up)
	uncovered bool
	zones     []string // the list's zone names, index order
	reads     []string // zones whose temp this poll asked for
	types     map[string]string
	read      map[string]*ZoneTemp
	gone      []string // zones whose temp read answered NOT_FOUND
	failed    string   // why the list failed, when it did and no other reason holds
	// unchecked: why the first zone read that failed did (no answer in time,
	// an answer that did not decode, an unexpected status), as opposed to the
	// sensor's own answer (an invalid value, or the driver's error). That zone
	// could be the hottest, so no maximum is published. Empty when none failed.
	unchecked string
}

func (t *thermalPoll) markUnchecked(reason string) {
	if t.unchecked == "" {
		t.unchecked = reason
	}
}

// thermalFailed records a failed temperature call. It reports whether the
// failure is a finding rather than a degradation: a board with no
// thermalDir, or a zone that went away between list and read.
func (p *poller) thermalFailed(snap *Snapshot, spec call, status ubus.Status, cause DegradationCause, permanent bool) bool {
	if cause == CausePermission {
		snap.Temp = TempReading{State: TempUnavailable, Reason: thermalAccessReason}
		if permanent {
			p.mu.Lock()
			if p.cpuCycleGen == p.cpuGen {
				p.thermalDeniedAt = p.c.now()
			}
			p.mu.Unlock()
		}
		return false
	}
	switch spec.thermal {
	case thermalList:
		if status == ubus.StatusNotFound {
			snap.thermal.missing = true
			return true
		}
		snap.thermal.failed = thermalFailureReason("list its thermal zones", status, cause)
	case thermalTemp:
		z := snap.thermalZone(spec.thermalZone)
		switch status {
		case ubus.StatusNotFound:
			snap.thermal.gone = append(snap.thermal.gone, spec.thermalZone)
			z.Reason = "the zone was not there when read; the zones are listed again on the next poll"
			return true
		case ubus.StatusNoData:
			z.Reason = "the sensor driver returned an error instead of a reading"
		default:
			z.Reason = thermalFailureReason("read this zone", status, cause)
			snap.thermal.markUnchecked(z.Reason)
		}
	case thermalType:
		// A zone without its name is still a reading; it is named by index.
	}
	return false
}

func thermalFailureReason(what string, status ubus.Status, cause DegradationCause) string {
	switch {
	case cause == CauseTransport:
		return "the router did not answer in time when asked to " + what
	case cause == CauseDecode:
		return "the router's answer when asked to " + what + " could not be read"
	}
	return fmt.Sprintf("the router could not %s (status %d)", what, status)
}

// thermalDecodeFailed records an answer that did not decode.
func (snap *Snapshot) thermalDecodeFailed(spec call) {
	switch spec.thermal {
	case thermalList:
		snap.thermal.failed = thermalFailureReason("list its thermal zones", 0, CauseDecode)
	case thermalTemp:
		snap.thermalZone(spec.thermalZone).Reason = thermalFailureReason("read this zone", 0, CauseDecode)
		snap.thermal.markUnchecked(snap.thermalZone(spec.thermalZone).Reason)
	}
}

// takeThermal adds this poll's temperature calls to calls. With no grant
// (the stored probe found the read refused), or a refusal held from an
// earlier poll, nothing is asked and the snapshot says why.
func (p *poller) takeThermal(target Target, snap *Snapshot, calls []call) []call {
	if target.ThermalNoGrant {
		snap.Temp = TempReading{State: TempUnavailable, Reason: ThermalNoGrantReason}
		return calls
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.c.now()
	if !p.thermalDeniedAt.IsZero() {
		if now.Sub(p.thermalDeniedAt) < rediscoverInterval {
			snap.Temp = TempReading{State: TempUnavailable, Reason: thermalAccessReason}
			return calls
		}
		p.thermalDeniedAt = time.Time{}
	}
	snap.thermal.asked = true
	if p.thermalListAt.IsZero() || now.Sub(p.thermalListAt) >= rediscoverInterval {
		p.thermalListAt = now
		snap.thermal.listDue = true
		calls = append(calls, thermalListCall())
	}
	for _, zone := range p.thermalZones {
		snap.thermal.reads = append(snap.thermal.reads, zone)
		calls = append(calls, thermalReadCall(zone, "temp"))
		// The listing poll re-reads every name: a zone number the kernel
		// reused for another sensor must not keep the old one's.
		if _, ok := p.thermalTypes[zone]; !ok || snap.thermal.listDue {
			calls = append(calls, thermalReadCall(zone, "type"))
		}
	}
	return calls
}

// readsCover reports whether this poll read every zone the last list named:
// a zone listed but not yet read could be the hottest.
func readsCover(reads, zones []string) bool {
	for _, zone := range zones {
		if !slices.Contains(reads, zone) {
			return false
		}
	}
	return true
}

// resetThermalLocked forgets everything learned about the zones, so the next
// poll lists them afresh: after an access refresh or a target replacement.
func (p *poller) resetThermalLocked() {
	p.thermalZones, p.thermalTypes = nil, nil
	p.thermalListAt, p.thermalDeniedAt = time.Time{}, time.Time{}
	p.thermalListed, p.thermalMissing, p.thermalBlocked = false, false, ""
}

// mergeThermalTypesLocked keeps the names read on a poll that did not list.
func (p *poller) mergeThermalTypesLocked(types map[string]string) {
	for zone, name := range types {
		if p.thermalTypes == nil {
			p.thermalTypes = map[string]string{}
		}
		p.thermalTypes[zone] = name
	}
}

// thermalUnanswered handles a poll whose batch got no usable answer: a list
// it asked for did not happen, so the next poll asks again rather than
// reading the old zone set for another rediscoverInterval.
func (p *poller) thermalUnanswered(snap *Snapshot) {
	if !snap.thermal.listDue {
		return
	}
	p.mu.Lock()
	p.thermalListAt = time.Time{}
	p.mu.Unlock()
}

// settleThermal keeps what this poll learned about the zones and turns its
// reads into a reading. Called once per answered full poll, after decoding.
func (p *poller) settleThermal(snap *Snapshot) {
	t := &snap.thermal
	if !t.asked || snap.Temp.State == TempUnavailable {
		return
	}
	p.mu.Lock()
	if p.cpuCycleGen != p.cpuGen {
		// The target was replaced mid-poll: nothing here is the new router's.
		p.mu.Unlock()
		snap.Temp = TempReading{State: TempWaiting,
			Reason: "the device's connection changed during this poll; the temperature follows on the next poll"}
		return
	}
	switch {
	case t.listed:
		p.thermalListed, p.thermalMissing, p.thermalBlocked = true, false, ""
		switch {
		case t.uncovered:
			p.thermalBlocked = thermalUncoveredReason
		case len(t.zones) > thermalMaxZones:
			p.thermalBlocked = fmt.Sprintf("the router lists %d thermal zones, more than the %d one poll reads, "+
				"so its hottest zone is not known; no partial figure is shown", len(t.zones), thermalMaxZones)
		}
		p.thermalZones = t.zones
		if p.thermalBlocked != "" {
			// Nothing is read while the figure could only be partial.
			p.thermalZones = nil
		}
		// Only names read on this listing poll are kept; a zone still
		// without one is asked again on the next poll.
		fresh := make(map[string]string, len(p.thermalZones))
		for _, zone := range p.thermalZones {
			if name, ok := t.types[zone]; ok {
				fresh[zone] = name
			}
		}
		p.thermalTypes = fresh
	case t.missing:
		p.thermalListed, p.thermalMissing, p.thermalBlocked = true, true, ""
		p.thermalZones, p.thermalTypes = nil, nil
	case t.listDue:
		// The list was asked for and did not answer usably: ask again next poll.
		p.thermalListAt = time.Time{}
		p.mergeThermalTypesLocked(t.types)
	default:
		p.mergeThermalTypesLocked(t.types)
	}
	// A zone not there when read is listed again, unless this poll's own list
	// already left it out.
	for _, zone := range t.gone {
		if slices.Contains(p.thermalZones, zone) {
			p.thermalListAt = time.Time{}
		}
	}
	listed, missing, blocked, zones := p.thermalListed, p.thermalMissing, p.thermalBlocked, p.thermalZones
	types := make(map[string]string, len(p.thermalTypes))
	for k, v := range p.thermalTypes {
		types[k] = v
	}
	p.mu.Unlock()

	switch {
	case missing:
		snap.Temp = TempReading{State: TempUnavailable,
			Reason: "the router has no " + thermalDir + ": its kernel registered no thermal zone, so it exposes no temperature sensor"}
		return
	case !listed || t.listDue && !t.listed:
		// Never listed, or this poll's relist failed: the zones this poll
		// read may not be all of them, so no maximum is published.
		reason := t.failed
		if reason == "" {
			reason = "the router could not list its thermal zones"
		}
		snap.Temp = TempReading{State: TempUnavailable, Reason: reason}
		return
	case blocked != "":
		snap.Temp = TempReading{State: TempUnavailable, Reason: blocked}
		return
	case len(zones) == 0:
		snap.Temp = TempReading{State: TempUnavailable,
			Reason: "the router lists no thermal zone, so it has no temperature sensor the controller can read"}
		return
	case !readsCover(t.reads, zones):
		snap.Temp = TempReading{State: TempWaiting,
			Reason: "the router's thermal zones were listed on this poll; the first reading of every zone follows on the next poll"}
		return
	}
	// The figure is over the latest listed set only: a zone this poll read
	// that the list no longer names cannot affect it. A listed zone that was
	// not there when read may have been replaced by a hotter one, so nothing
	// is published until the list is asked again.
	for _, zone := range t.gone {
		if slices.Contains(zones, zone) {
			snap.Temp = TempReading{State: TempWaiting,
				Reason: "a listed thermal zone was not there when read; the zones are listed again, and the reading follows"}
			return
		}
	}
	out := TempReading{}
	best := -1
	for _, zone := range zones {
		z := ZoneTemp{Zone: zone, Type: types[zone]}
		if r := t.read[zone]; r != nil {
			z.MilliC, z.Known, z.Reason = r.MilliC, r.Known, r.Reason
		} else {
			z.Reason = "the router gave no reading for this zone"
			t.markUnchecked(z.Reason)
		}
		out.Zones = append(out.Zones, z)
		if z.Known && (best < 0 || z.MilliC > out.Zones[best].MilliC) {
			best = len(out.Zones) - 1
		}
	}
	if t.unchecked != "" {
		snap.Temp = TempReading{State: TempUnavailable, Zones: out.Zones,
			Reason: "a thermal zone could not be checked, so the hottest is not known: " + t.unchecked}
		return
	}
	if best < 0 {
		out.State = TempUnavailable
		out.Reason = "no thermal zone gave a usable reading: " + out.Zones[0].Reason
		snap.Temp = out
		return
	}
	out.State, out.MilliC = TempMeasured, out.Zones[best].MilliC
	out.Sensor = out.Zones[best].Type
	if out.Sensor == "" {
		out.Sensor = out.Zones[best].Zone
	}
	snap.Temp = out
}
