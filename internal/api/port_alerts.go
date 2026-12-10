package api

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// Port alerts (Phase 29, D35) judge a switch's ports from what the polls
// already stored: the Phase 28b five-minute link, speed and error series and
// the topology's bridge forwarding table edges. Nothing here reads a router.
// The same judgement serves the alert rules and the Ports view, so the fault
// drawn on a port is exactly what a rule would decide.

const (
	portBucket = 5 * time.Minute
	// portAdjacent is the step between two stored link readings that counts
	// as consecutive reads: buckets exactly one apart. A longer step is a gap
	// (a missed read, a restart, a pause), and a change across a gap is never
	// counted, so the count is a floor.
	portAdjacent = portBucket
	// portEvidenceMaxAge is the oldest the newest stored link reading may be.
	// A bucket is readable only once complete, and reads can skip one bucket,
	// so a current port's newest complete bucket can end ten minutes ago, plus
	// the flush that publishes it.
	portEvidenceMaxAge = 15 * time.Minute
	// portSpeedHistory is how far back the default expected speed looks (D35).
	portSpeedHistory = 7 * 24 * time.Hour
	// portFDBFresh is the oldest a bridge forwarding table read may be and
	// still place a MAC: two topology cycles and the longest backed-off poll,
	// as the Ports view uses for what is connected.
	portFDBFresh = 40 * time.Minute
	// portGhostPersist is D35's "longer than one poll window": a MAC is a
	// ghost only in a forwarding table read more than one topology cycle
	// (the cadence of those reads) after its condition began, the link going
	// down or the owner marking the port expected empty, and still there. A
	// MAC that ages out normally (the Linux bridge default is 300 s) or is
	// flushed when the link drops never lasts that long, so it is never one.
	portGhostPersist = collector.TopologyInterval
	// portGhostGap is the longest step between two forwarding table reads
	// that keeps a ghost rule's hold running: a topology read happens on the
	// first poll due after one topology cycle, so reads can be a cycle plus
	// the slowest poll interval apart, and a bucket's slack. A missed read
	// restarts the hold, and ghost evidence is dated by the read, so only
	// fresh confirming reads advance it.
	portGhostGap = collector.TopologyInterval + collector.DefaultMaxInterval + portBucket
)

// portJudgement is what the stored readings say about one port now.
type portJudgement struct {
	Key, Name, Interface string
	// Fresh: the newest link reading is within portEvidenceMaxAge. Gap: the
	// last hour has readings but none fresh, or the ports view now holds the
	// port as unknown (28a); either keeps a clear decision from being made.
	// Neither: nothing in the last hour (switched off, or never read).
	Fresh, Gap bool
	// Up and Down: the newest fresh bucket's readings were all up, or all down.
	Up, Down bool
	// Transitions is the link changes observed between consecutive reads in
	// the last hour, a floor: a change and change back between two reads is
	// not seen, and none is counted across a gap.
	Transitions int
	// SpeedMbps is the newest fresh bucket's speed beside an up link: the
	// highest reading in it, so a bucket counts as slow only if every read was.
	// NoSpeed: up and fresh with an expectation, but no speed reading in that
	// bucket, so a degraded rule cannot say the port is at its speed.
	SpeedMbps *int
	NoSpeed   bool
	// ExpectedMbps is the owner's override, else the highest speed stored
	// for the port in the last seven days; ExpectedByOwner says which.
	ExpectedMbps    *int
	ExpectedByOwner bool
	// Errors is the receive plus transmit errors stored in the last hour;
	// nil when neither series has a reading (swconfig never has).
	Errors *int64
	// downSince is when, in Unix milliseconds, the port was certainly down:
	// the end of the first bucket of its current all-down run. freshUntil is
	// when the newest bucket stops being fresh (its end plus
	// portEvidenceMaxAge), Unix milliseconds.
	downSince  int64
	freshUntil int64
	// Ghosts are the MACs the newest forwarding table read places on the
	// port while it was down or expected empty; empty for an opted-out port.
	// ghostsDown: at least one came from the link-down clock. ghostSince is
	// when, in Unix ms, the earliest of them became a ghost.
	Ghosts     []string
	ghostsDown bool
	ghostSince int64
	// ghostUnsure: the port would hold a ghost but an entry on it was not
	// confirmed by the latest read of every source behind it (see addGhosts),
	// so the ghost rule neither counts it nor calls the port clear.
	ghostUnsure bool
	Setting     store.PortSetting
}

func (p portJudgement) slow() bool {
	return p.Fresh && p.Up && p.SpeedMbps != nil && p.ExpectedMbps != nil && *p.SpeedMbps < *p.ExpectedMbps
}

// portJudgements is one device's ports. Reason, when set, says why none
// could be judged. FDBReason, when set, says why no ghost can be decided.
type portJudgements struct {
	DeviceName string
	Kind       string
	Ports      []portJudgement
	// ObservedAt is the end of the newest fresh link bucket, Unix seconds.
	ObservedAt int64
	Reason     string
	FDBReason  string
	// FDBAt is the forwarding table read the ghosts come from, Unix ms.
	FDBAt          int64
	maxGap, maxAge time.Duration
}

// judgePorts reads one device's ports. An error is a store failure; every
// other reason nothing can be judged is in Reason. The forwarding table is
// read only when fdb is set: for a ghost rule.
func (s *Server) judgePorts(ctx context.Context, deviceID int64, now time.Time, fdb *fdbSnapshot) (portJudgements, error) {
	if s.SwitchPorts == nil {
		return portJudgements{Reason: "This controller has no fleet attached, so no ports are read"}, nil
	}
	held, err := s.SwitchPorts(ctx, deviceID)
	if err != nil {
		return portJudgements{Reason: "The ports of this device are unavailable"}, nil
	}
	gap, age := s.pollBucketBounds(deviceID, held.Paused, 2*portBucket, portEvidenceMaxAge)
	return s.judgeHeldPorts(ctx, held, now, fdb, gap, age)
}

// judgeHeldPorts judges the ports the daemon holds for one device.
func (s *Server) judgeHeldPorts(ctx context.Context, held *SwitchPortsResult, now time.Time, fdb *fdbSnapshot, maxGap, maxAge time.Duration) (portJudgements, error) {
	deviceID := held.DeviceID
	out := portJudgements{DeviceName: held.DeviceName, Kind: held.Kind}
	out.maxGap, out.maxAge = maxGap, maxAge
	adjacent := portAdjacent
	if maxGap > 2*portBucket {
		// Slow full polls also skip buckets within a port's link history.
		adjacent = maxGap
	}
	if len(held.Ports) == 0 {
		out.Reason = "No ports have been read from this device"
		if why := strings.TrimSuffix(strings.TrimSpace(held.Reason), "."); why != "" {
			out.Reason += ": " + why
		}
		return out, nil
	}
	settings, err := s.Store.PortSettings(ctx, deviceID)
	if err != nil {
		return out, err
	}
	// The bucket in progress is never read: To is the start of the current one.
	to := now.Truncate(portBucket)
	rows, _, bucketMS, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: []int64{deviceID},
		Kinds: []string{string(telemetry.KindPortCarrier), string(telemetry.KindPortSpeed),
			string(telemetry.KindPortRxErrors), string(telemetry.KindPortTxErrors)},
		From: to.Add(-max(alerts.PortFlapWindow, out.maxAge+portBucket)).UnixMilli(), To: to.UnixMilli(),
	})
	if err != nil {
		return out, err
	}
	if bucketMS != portBucket.Milliseconds() {
		out.Reason = "The stored port readings are not at five-minute resolution"
		return out, nil
	}
	expected, err := s.portSpeedMaxima(ctx, deviceID, to)
	if err != nil {
		return out, err
	}
	carrier := map[string][]store.ObservabilityRollup{}
	speed := map[string]map[int64]store.ObservabilityRollup{}
	errorsByPort := map[string]int64{}
	errorsSeen := map[string]bool{}
	for _, row := range rows {
		if row.Cnt <= 0 || row.TS%bucketMS != 0 {
			continue
		}
		switch row.Kind {
		case string(telemetry.KindPortCarrier):
			carrier[row.Key] = append(carrier[row.Key], row)
		case string(telemetry.KindPortSpeed):
			if speed[row.Key] == nil {
				speed[row.Key] = map[int64]store.ObservabilityRollup{}
			}
			speed[row.Key][row.TS] = row
		case string(telemetry.KindPortRxErrors), string(telemetry.KindPortTxErrors):
			// Each reading is the increase since the previous one, so a
			// bucket holds avg × cnt errors.
			errorsByPort[row.Key] += int64(row.Avg*float64(row.Cnt) + 0.5)
			errorsSeen[row.Key] = true
		}
	}
	nowMS := now.UnixMilli()
	for _, hp := range held.Ports {
		p := portJudgement{Key: hp.Key, Name: hp.Name, Interface: hp.Interface, Setting: settings[hp.Key]}
		if errorsSeen[hp.Key] {
			n := errorsByPort[hp.Key]
			p.Errors = &n
		}
		if p.Setting.SpeedMbps != nil {
			v := *p.Setting.SpeedMbps
			p.ExpectedMbps, p.ExpectedByOwner = &v, true
		} else if v, ok := expected[hp.Key]; ok {
			p.ExpectedMbps = &v
		}
		series := carrier[hp.Key]
		slices.SortFunc(series, func(a, b store.ObservabilityRollup) int { return int(a.TS - b.TS) })
		n := len(series)
		switch {
		case n == 0:
		case hp.Link == "unknown":
			// The ports view holds the port as unknown (28a): it is not
			// judged, even with readings stored before, and since it was read
			// in the last hour its fault could be hidden, so nothing clears.
			p.Gap = true
		case nowMS-(series[n-1].TS+bucketMS) > out.maxAge.Milliseconds():
			p.Gap = true
		default:
			newest := series[n-1]
			p.Fresh, p.freshUntil = true, newest.TS+bucketMS+out.maxAge.Milliseconds()
			p.Transitions = countTransitions(series, adjacent)
			p.Up, p.Down = newest.Min == 1, newest.Max == 0
			// The oldest fresh port dates the evidence, so a healthy sibling
			// read later cannot advance a hold on a port with no new reading.
			if end := (newest.TS + bucketMS) / 1000; out.ObservedAt == 0 || end < out.ObservedAt {
				out.ObservedAt = end
			}
			// A stored zero or negative speed is never a reading.
			if sp, ok := speed[hp.Key][newest.TS]; ok && p.Up && sp.Max >= 1 {
				v := int(sp.Max)
				p.SpeedMbps = &v
			}
			p.NoSpeed = p.Up && p.SpeedMbps == nil && p.ExpectedMbps != nil
			if p.Down {
				p.downSince = downSince(series, bucketMS, adjacent)
			}
		}
		out.Ports = append(out.Ports, p)
	}
	if out.ObservedAt == 0 {
		out.Reason = "No port has a link reading from the last " + strconv.Itoa(int(out.maxAge/time.Minute)) + " minutes"
	}
	if out.Kind != "dsa" {
		out.FDBReason = "A swconfig switch port has no interface of its own, so the forwarding table cannot place a MAC on it"
	} else if fdb != nil {
		// A failed topology read leaves only ghost rules undecided; the link,
		// speed and error readings above still decide the other rules.
		if err := s.addGhosts(ctx, deviceID, &out, now, fdb); err != nil {
			out.FDBReason, out.FDBAt = "The controller could not read its own topology record", 0
			for i := range out.Ports {
				out.Ports[i].Ghosts, out.Ports[i].ghostSince, out.Ports[i].ghostsDown = nil, 0, false
			}
		}
	}
	return out, nil
}

// countTransitions counts the link changes the readings show, oldest first:
// a bucket that holds both states has at least one, and two consecutive
// buckets that each hold one state, different, have one between them. A
// change across a gap is not counted.
func countTransitions(series []store.ObservabilityRollup, adjacent time.Duration) int {
	n := 0
	for i, row := range series {
		if row.Min != row.Max {
			n++
		}
		if i == 0 {
			continue
		}
		prev := series[i-1]
		if row.TS-prev.TS <= adjacent.Milliseconds() && prev.Min == prev.Max && row.Min == row.Max && prev.Min != row.Min {
			n++
		}
	}
	return n
}

// downSince is when the newest all-down run of buckets certainly began: the
// end of its first bucket, since the change happened somewhere before it.
func downSince(series []store.ObservabilityRollup, bucketMS int64, adjacent time.Duration) int64 {
	first := len(series) - 1
	for first > 0 {
		prev := series[first-1]
		if prev.Max != 0 || series[first].TS-prev.TS > adjacent.Milliseconds() {
			break
		}
		first--
	}
	return series[first].TS + bucketMS
}

// portSpeedMaxima is each port's highest stored speed in the seven days
// before to, from the five-minute buckets (kept 14 days), so neither the
// hourly fold's lag nor a partial hour at the boundary hides one.
func (s *Server) portSpeedMaxima(ctx context.Context, deviceID int64, to time.Time) (map[string]int, error) {
	maxima, err := s.Store.SeriesMaxima(ctx, deviceID, string(telemetry.KindPortSpeed),
		to.Add(-portSpeedHistory).UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(maxima))
	for key, v := range maxima {
		if v >= 1 {
			out[key] = int(v)
		}
	}
	return out, nil
}

// fdbSnapshot reads the current topology once for every device judged in
// one evaluation or one Ports view read.
type fdbSnapshot struct {
	read    bool
	edges   []model.TopologyEdge
	sources []model.TopologySourceObservation
	err     error
}

func (f *fdbSnapshot) load(ctx context.Context, st *store.DB) ([]model.TopologyEdge, []model.TopologySourceObservation, error) {
	if !f.read {
		f.read = true
		f.edges, f.sources, f.err = st.CurrentTopologySnapshot(ctx)
	}
	return f.edges, f.sources, f.err
}

// addGhosts places the MACs of the newest bridge forwarding table read on
// each DSA port (D35). Two clocks are judged apart: a MAC on a port whose
// link is down is a ghost once that read came more than portGhostPersist
// after the later of the link going down and the MAC first being read
// there; a MAC on a port the owner expects empty, more than portGhostPersist
// after the later of the owner's setting and its first sighting. A MAC the
// table no longer holds (aged out, or flushed when the link went down) is
// not in the newest read, so it is never one. Ports opted out are left out.
// The rule's hold then advances only on later reads that still hold it.
func (s *Server) addGhosts(ctx context.Context, deviceID int64, out *portJudgements, now time.Time, fdb *fdbSnapshot) error {
	edges, sources, err := fdb.load(ctx, s.Store)
	if err != nil {
		return err
	}
	var fdbAt int64
	states := map[string]model.TopologySourceObservation{}
	for _, src := range sources {
		if src.DeviceID == deviceID {
			states[src.Source] = src
		}
	}
	out.FDBReason = "The bridge forwarding table of this device has not been read yet"
	for _, src := range sources {
		if src.DeviceID != deviceID || src.Source != topology.SourceBridgeFDB {
			continue
		}
		switch {
		case src.State != model.TopologySourceObserved && src.State != model.TopologySourceEmpty:
			out.FDBReason = "The last read of the bridge forwarding table failed"
		case now.Sub(time.UnixMilli(src.ObservedAt)) > portFDBFresh:
			out.FDBReason = "The last read of the bridge forwarding table is more than " +
				strconv.Itoa(int(portFDBFresh/time.Minute)) + " minutes old"
		default:
			out.FDBReason, fdbAt = "", src.ObservedAt
		}
	}
	if out.FDBReason != "" {
		return nil
	}
	out.FDBAt = fdbAt
	type sighting struct {
		mac  string
		from int64
	}
	byPort := map[string][]sighting{}
	unsure := map[string]bool{}
	for _, e := range edges {
		if e.ParentDeviceID == nil || *e.ParentDeviceID != deviceID || e.ParentPort == "" || e.ChildMAC == "" ||
			e.LastSeen < fdbAt || !slices.ContainsFunc(e.Evidence, func(ev model.TopologyEvidence) bool {
			return ev.Kind == "bridge_fdb" && ev.DeviceID != nil && *ev.DeviceID == deviceID
		}) {
			continue
		}
		// When another source behind an edge (a neighbour or LLDP read) did
		// not answer, topology keeps the edge's old evidence while refreshing
		// its LastSeen, so the edge alone cannot say this read held the MAC.
		// Only an edge whose every source answered at or after this read is
		// counted; any other is neither a ghost nor proof that none is there.
		confirmed := true
		for _, ev := range e.Evidence {
			st, ok := states[ev.Source]
			if ev.DeviceID == nil || *ev.DeviceID != deviceID || !ok || st.ObservedAt < fdbAt ||
				(st.State != model.TopologySourceObserved && st.State != model.TopologySourceEmpty) {
				confirmed = false
				break
			}
		}
		if !confirmed {
			unsure[e.ParentPort] = true
			continue
		}
		byPort[e.ParentPort] = append(byPort[e.ParentPort], sighting{e.ChildMAC, e.ValidFrom})
	}
	persist := portGhostPersist.Milliseconds()
	for i := range out.Ports {
		p := &out.Ports[i]
		if p.Setting.GhostOptOut || !p.Fresh || p.Interface == "" {
			continue
		}
		var down, empty []string
		for _, s := range byPort[p.Interface] {
			// Each condition has its own clock, from when it began for this
			// MAC; a MAC is a ghost once more than one window has passed on
			// either, counted once, and from the earlier of the two. A brief
			// drop on an expected-empty port therefore never resets it.
			start := int64(0)
			isDown := false
			if p.Down {
				if st := max(s.from, p.downSince); fdbAt-st > persist {
					start, isDown = st, true
				}
			}
			if p.Setting.ExpectEmpty && p.Setting.ExpectEmptySince != nil {
				if st := max(s.from, *p.Setting.ExpectEmptySince*1000); fdbAt-st > persist && (start == 0 || st < start) {
					start = st
				}
			}
			if start == 0 {
				continue
			}
			if isDown {
				down = append(down, s.mac)
			} else {
				empty = append(empty, s.mac)
			}
			if since := start + persist; p.ghostSince == 0 || since < p.ghostSince {
				p.ghostSince = since
			}
		}
		p.ghostsDown = len(down) > 0
		p.ghostUnsure = unsure[p.Interface] && (p.Down || p.Setting.ExpectEmpty)
		slices.Sort(down)
		slices.Sort(empty)
		p.Ghosts = append(slices.Compact(down), slices.Compact(empty)...)
	}
	return nil
}

// portFinding is one port's part in a rule's decision, in words.
type portFinding struct {
	Port string
	Text string
}

// portFindings is what a rule of condition and threshold finds on j's ports:
// the ports past it, the value the rule compares, and the ports (with why)
// whose missing evidence keeps a clear decision from being made.
func portFindings(j portJudgements, condition string, threshold float64) (found []portFinding, value float64, gaps []string) {
	for _, p := range j.Ports {
		if p.Gap {
			gaps = append(gaps, p.Name)
		}
		if !p.Fresh {
			continue
		}
		switch condition {
		case alerts.PortFlapping:
			value = max(value, float64(p.Transitions))
			if float64(p.Transitions) > threshold {
				found = append(found, portFinding{p.Key, fmt.Sprintf("%s: at least %d link changes seen between polls", p.Name, p.Transitions)})
			}
		case alerts.PortDegraded:
			var why []string
			if p.slow() {
				source := "the highest in the last 7 days"
				if p.ExpectedByOwner {
					source = "set by the owner"
				}
				why = append(why, fmt.Sprintf("at %s, expected %s (%s)", speedWords(*p.SpeedMbps), speedWords(*p.ExpectedMbps), source))
			}
			if p.Errors != nil && float64(*p.Errors) > threshold {
				why = append(why, fmt.Sprintf("%d errors in the last hour", *p.Errors))
			}
			if len(why) > 0 {
				value++
				found = append(found, portFinding{p.Key, p.Name + " " + strings.Join(why, " and ")})
			} else if p.NoSpeed {
				// Up with an expectation but no speed read: not a recovery.
				gaps = append(gaps, p.Name+" (no speed reading)")
			}
		case alerts.PortGhost:
			if len(p.Ghosts) == 0 {
				if p.ghostUnsure {
					gaps = append(gaps, p.Name+" (a forwarding table entry the latest read did not confirm)")
				}
				continue
			}
			value += float64(len(p.Ghosts))
			where := "expected empty"
			if p.ghostsDown {
				where = "link down"
			}
			// One crowded port must leave room for the others.
			found = append(found, portFinding{p.Key, fmt.Sprintf("%s (%s): %s", p.Name, where,
				boundedList(p.Ghosts, ", ", "MACs", portGhostListMax))})
		}
	}
	return found, value, gaps
}

func speedWords(mbps int) string {
	if mbps >= 1000 && mbps%1000 == 0 {
		return strconv.Itoa(mbps/1000) + " Gb/s"
	}
	if mbps > 1000 {
		return strconv.FormatFloat(float64(mbps)/1000, 'f', 1, 64) + " Gb/s"
	}
	return strconv.Itoa(mbps) + " Mb/s"
}

// portReasonMax is the longest reason a rule may keep (the alert state's
// bound); a longer one would make the whole tick's state invalid.
const portReasonMax = 512

// portGhostListMax bounds one port's MAC list in a ghost reason.
const portGhostListMax = 160

// boundedList joins items with sep, as many as fit in budget bytes, and says
// how many were left out. Room for that "and N more" is kept from the start,
// so even a first item too long to fit is cut rather than overflowing it.
func boundedList(items []string, sep, noun string, budget int) string {
	reserve := len(fmt.Sprintf("%sand %d more %s", sep, len(items), noun))
	var b strings.Builder
	for i, item := range items {
		room := budget
		if i < len(items)-1 {
			room -= reserve
		}
		add := len(item)
		if i > 0 {
			add += len(sep)
		}
		if b.Len()+add <= room {
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteString(item)
			continue
		}
		left := len(items) - i
		if i == 0 {
			b.WriteString(truncate(item, max(0, room-len("…"))) + "…")
			if left--; left == 0 {
				break
			}
		}
		fmt.Fprintf(&b, "%sand %d more %s", sep, left, noun)
		break
	}
	return b.String()
}

// portRuleEvidence decides one port rule from its device's judgement. A
// ghost rule's evidence is dated by the forwarding table read, so its hold
// advances only on fresh reads that still hold the MAC, and a missed read
// restarts it; the others are dated by the newest link bucket.
func portRuleEvidence(rule alerts.RuleRecord, j portJudgements) alerts.Evidence {
	e := alerts.Evidence{DeviceName: j.DeviceName, MaxGap: int64(2 * portBucket / time.Second),
		MaxAge: int64(portEvidenceMaxAge / time.Second)}
	e.MaxGap = max(e.MaxGap, int64(j.maxGap/time.Second))
	e.MaxAge = max(e.MaxAge, int64(j.maxAge/time.Second))
	if j.Reason != "" {
		e.Reason = truncate(j.Reason, portReasonMax-60) + "; existing incidents are not resolved"
		return e
	}
	if rule.Condition == alerts.PortGhost && j.FDBReason != "" {
		e.Reason = j.FDBReason + "; existing incidents are not resolved"
		return e
	}
	found, value, gaps := portFindings(j, rule.Condition, rule.Threshold)
	breached := len(found) > 0
	if !breached && len(gaps) > 0 {
		const head = "No current reading from "
		const tail = ", so nothing is decided and existing incidents are not resolved"
		e.Reason = head + boundedList(gaps, ", ", "ports", portReasonMax-len(head)-len(tail)) + tail
		return e
	}
	e.Known, e.Value, e.ObservedAt = true, value, j.ObservedAt
	if rule.Condition == alerts.PortGhost {
		e.ObservedAt = j.FDBAt / 1000
		e.MaxGap, e.MaxAge = int64(portGhostGap/time.Second), int64(portFDBFresh/time.Second)
		// The hold runs from when the oldest MAC still a ghost became one, so
		// a MAC that newly qualifies after another aged out starts it again.
		for _, p := range j.Ports {
			if len(p.Ghosts) > 0 && p.ghostSince > 0 && (e.HoldFrom == 0 || p.ghostSince/1000 < e.HoldFrom) {
				e.HoldFrom = p.ghostSince / 1000
			}
		}
	}
	if breached {
		tail := ""
		if rule.Condition == alerts.PortFlapping {
			tail = " in the last hour (counted between consecutive polls; changes between two polls are not seen)"
		}
		parts := make([]string, len(found))
		for i, f := range found {
			parts[i] = f.Text
		}
		e.Reason = boundedList(parts, "; ", "ports", portReasonMax-len(tail)) + tail
		return e
	}
	switch rule.Condition {
	case alerts.PortFlapping:
		changes := "link changes"
		if value == 1 {
			changes = "link change"
		}
		e.Reason = fmt.Sprintf("Not past the threshold: the most seen between polls on any port in the last hour is %.0f %s (changes between two polls are not seen, so there may have been more)", value, changes)
	case alerts.PortDegraded:
		e.Reason = "Every port read is at its expected speed and within the error threshold"
	case alerts.PortGhost:
		e.Reason = "No MAC is held on a port whose link is down or that is expected empty"
	}
	return e
}

// portRule: one of the three port conditions.
func portRule(condition string) bool {
	return condition == alerts.PortFlapping || condition == alerts.PortDegraded || condition == alerts.PortGhost
}

// portEvidence decides every enabled port rule in rules, judging each device
// once and reading the topology once, and only for a device with a ghost rule.
func (s *Server) portEvidence(ctx context.Context, rules []alerts.RuleRecord, byID map[int64]*store.Device,
	now time.Time, out map[int64]alerts.Evidence) error {
	ghostDevices := map[int64]bool{}
	for _, rule := range rules {
		if rule.Enabled && rule.Condition == alerts.PortGhost {
			ghostDevices[rule.DeviceID] = true
		}
	}
	fdb := &fdbSnapshot{}
	judged := map[int64]portJudgements{}
	for _, rule := range rules {
		// A disabled rule is decided without evidence.
		if !portRule(rule.Condition) || !rule.Enabled {
			continue
		}
		device := byID[rule.DeviceID]
		if device == nil || !device.Adopted() || !strings.EqualFold(device.MAC, rule.TargetIdentity) {
			out[rule.ID] = alerts.Evidence{Reason: "Device or current observation is unavailable"}
			continue
		}
		if device.Paused() {
			out[rule.ID] = alerts.Evidence{DeviceName: device.Name,
				Reason: "Polling of this device is paused; its ports are not read, so nothing is decided and no incident is resolved"}
			continue
		}
		j, ok := judged[device.ID]
		if !ok {
			var snap *fdbSnapshot
			if ghostDevices[device.ID] {
				snap = fdb
			}
			var err error
			if j, err = s.judgePorts(ctx, device.ID, now, snap); err != nil {
				// One device's unreadable store rows leave its rules undecided;
				// every other rule is still evaluated and delivered.
				j = portJudgements{DeviceName: device.Name, Reason: "The stored port readings could not be read"}
			}
			if j.DeviceName == "" {
				j.DeviceName = device.Name
			}
			judged[device.ID] = j
		}
		out[rule.ID] = portRuleEvidence(rule, j)
	}
	return nil
}

// addPortAlerts adds each port's alert setting, expected speed, observed
// transitions and faults, and the device's port rules (those saved for this
// device's MAC). Faults are judged exactly as the rules' evidence is, against
// each enabled rule's threshold, and none is drawn while polling is paused.
// snap is the Ports read's one topology snapshot, read only for a ghost rule.
func (s *Server) addPortAlerts(ctx context.Context, res *SwitchPortsResult, snap *fdbSnapshot) {
	res.PortAlertRules = []PortAlertRule{}
	for i := range res.Ports {
		res.Ports[i].Faults = []PortFault{}
	}
	var rules []alerts.RuleView
	ghost, listFailed := false, false
	if s.Alerts != nil {
		collection, err := s.Alerts.List(ctx)
		listFailed = err != nil
		if err == nil {
			for _, rule := range collection.Rules {
				if rule.DeviceID != res.DeviceID || !portRule(rule.Condition) || !strings.EqualFold(rule.TargetIdentity, res.DeviceMAC) {
					continue
				}
				rules = append(rules, rule)
				res.PortAlertRules = append(res.PortAlertRules, PortAlertRule{ID: rule.ID, Name: rule.Name,
					Condition: rule.Condition, Enabled: rule.Enabled, State: rule.State})
				ghost = ghost || rule.Enabled && rule.Condition == alerts.PortGhost
			}
		}
	}
	var fdb *fdbSnapshot
	if ghost {
		fdb = snap
	}
	gap, age := 2*portBucket, portEvidenceMaxAge
	if slices.ContainsFunc(rules, func(rule alerts.RuleView) bool { return rule.Enabled }) {
		// Enabled rules use the same full-poll cadence as their evidence.
		// With none, a cached rack check needs no Fleet read.
		gap, age = s.pollBucketBounds(res.DeviceID, res.Paused, gap, age)
	}
	j, err := s.judgeHeldPorts(ctx, res, s.now(), fdb, gap, age)
	if err != nil {
		res.AlertsReason = "The stored port readings could not be read"
		return
	}
	res.AlertsReason, res.GhostReason = j.Reason, j.FDBReason
	if listFailed && res.AlertsReason == "" {
		// No rule was read, so none can be said to be past its threshold.
		res.AlertsReason = "The port rules could not be read"
	}
	byKey := make(map[string]portJudgement, len(j.Ports))
	for _, p := range j.Ports {
		byKey[p.Key] = p
	}
	index := make(map[string]int, len(res.Ports))
	for i := range res.Ports {
		port := &res.Ports[i]
		index[port.Key] = i
		p, ok := byKey[port.Key]
		if !ok {
			continue
		}
		port.AlertSetting = p.Setting
		if p.ExpectedMbps != nil {
			v := *p.ExpectedMbps
			port.ExpectedSpeedMbps, port.ExpectedSpeedSource = &v, "history"
			if p.ExpectedByOwner {
				port.ExpectedSpeedSource = "owner"
			}
		}
		if p.Fresh {
			n := p.Transitions
			port.Transitions, port.LastDown, port.LastDownUntil = &n, p.Down, p.freshUntil
		}
	}
	if res.Paused {
		res.AlertsReason = "Polling of this device is paused, so no port is judged"
		return
	}
	for _, rule := range rules {
		if !rule.Enabled || j.Reason != "" || rule.Condition == alerts.PortGhost && j.FDBReason != "" {
			continue
		}
		found, _, _ := portFindings(j, rule.Condition, rule.Threshold)
		for _, f := range found {
			if i, ok := index[f.Port]; ok {
				res.Ports[i].Faults = append(res.Ports[i].Faults, PortFault{RuleID: rule.ID, RuleName: rule.Name,
					Condition: rule.Condition, RuleState: rule.State, Text: f.Text})
			}
		}
	}
}
