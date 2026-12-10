package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
)

// portScene is one switch with stored port readings, at a fixed time.
type portScene struct {
	t      *testing.T
	h      *harness
	dev    *store.Device
	now    time.Time
	links  map[string]string
	rows   []store.RollupRow
	nextID int64
}

func newPortScene(t *testing.T) *portScene {
	h := newHarness(t)
	h.setup()
	dev := h.seedDevice("switch", true, nil)
	// Two minutes into a bucket, so the newest complete bucket ended just now.
	now := time.Now().Truncate(5 * time.Minute).Add(2 * time.Minute)
	sc := &portScene{t: t, h: h, dev: dev, now: now, links: map[string]string{"lan1": "up", "lan2": "up"}}
	h.srv.Now = func() time.Time { return sc.now }
	h.srv.SwitchPorts = func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		res := &SwitchPortsResult{DeviceID: id, DeviceName: "switch", DeviceMAC: dev.MAC, Kind: "dsa", State: "ok"}
		for _, k := range []string{"lan1", "lan2"} {
			res.Ports = append(res.Ports, SwitchPort{Key: k, Name: k, Interface: k, Link: sc.links[k]})
		}
		return res, nil
	}
	return sc
}

// bucket is the start of the bucket n before the newest complete one.
func (sc *portScene) bucket(n int) int64 {
	return sc.now.Truncate(5 * time.Minute).Add(-time.Duration(n+1) * 5 * time.Minute).Unix()
}

// carrier stores one link reading per bucket, oldest first, ending with
// the newest complete bucket; '1' up, '0' down, '.' no reading.
func (sc *portScene) carrier(port, pattern string) {
	for i, c := range pattern {
		if c == '.' {
			continue
		}
		v := 0.0
		if c == '1' {
			v = 1
		}
		sc.reading(telemetry.KindPortCarrier, port, sc.bucket(len(pattern)-1-i), v)
	}
}

func (sc *portScene) reading(kind telemetry.Kind, port string, ts int64, v float64) {
	sc.nextID++
	sc.rows = append(sc.rows, store.RollupRow{DeviceID: sc.dev.ID, Kind: string(kind), Key: port, TS: ts,
		Avg: v, Min: v, Max: v, Cnt: 1, PollFirst: sc.nextID, PollLast: sc.nextID})
}

// fdb records a forwarding table read at the given time placing macs on
// port, each first read there at that time.
func (sc *portScene) fdb(at time.Time, port string, macs ...string) {
	sc.fdbSince(at, at, port, macs...)
}

// fdbSince is fdb for macs the table has held on port since since.
func (sc *portScene) fdbSince(since, at time.Time, port string, macs ...string) {
	ctx := context.Background()
	ms := at.UnixMilli()
	if err := sc.h.db.SaveTopologySourceState(ctx, model.TopologySourceObservation{DeviceID: sc.dev.ID,
		Source: topology.SourceBridgeFDB, State: model.TopologySourceObserved, ObservedAt: ms}); err != nil {
		sc.t.Fatal(err)
	}
	for _, mac := range macs {
		edge := &model.TopologyEdge{ChildNode: "client:" + mac, ChildMAC: mac, ParentNode: topology.DeviceNodeFor(sc.dev.MAC),
			ParentDeviceID: &sc.dev.ID, ParentPort: port, Medium: "wired", Confidence: "inferred", ValidFrom: since.UnixMilli(), LastSeen: ms,
			Evidence: []model.TopologyEvidence{{Kind: "bridge_fdb", Source: topology.SourceBridgeFDB, DeviceID: &sc.dev.ID,
				Detail: map[string]any{"interface": port}}}}
		if err := sc.h.db.SaveTopologyEdge(ctx, edge); err != nil {
			sc.t.Fatal(err)
		}
	}
}

func (sc *portScene) evidence(condition string, threshold float64) alerts.Evidence {
	sc.t.Helper()
	if err := sc.h.db.WriteRollups(context.Background(), sc.rows); err != nil {
		sc.t.Fatal(err)
	}
	sc.rows = nil
	rule := alerts.RuleRecord{TargetIdentity: strings.ToLower(sc.dev.MAC)}
	rule.ID, rule.DeviceID, rule.Condition, rule.Threshold, rule.Enabled = 1, sc.dev.ID, condition, threshold, true
	out := map[int64]alerts.Evidence{}
	if err := sc.h.srv.portEvidence(context.Background(), []alerts.RuleRecord{rule},
		map[int64]*store.Device{sc.dev.ID: sc.dev}, sc.now, out); err != nil {
		sc.t.Fatal(err)
	}
	return out[1]
}

func TestFlappingCountsChangesBetweenConsecutiveReadsOnly(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "101010101010")
	sc.carrier("lan2", "111111111111")
	e := sc.evidence(alerts.PortFlapping, 4)
	if !e.Known || e.Value != 11 || !strings.Contains(e.Reason, "lan1: at least 11 link changes seen between polls") ||
		!strings.Contains(e.Reason, "changes between two polls are not seen") || strings.Contains(e.Reason, "lan2") {
		t.Fatalf("flapping port: %+v", e)
	}
}

func TestPortReadContinuityFollowsSlowFullPolls(t *testing.T) {
	for _, tc := range []struct {
		pattern     string
		transitions float64
	}{{"1..0..1..0", 3}, {"0..0..0..0", 0}} {
		t.Run(tc.pattern, func(t *testing.T) {
			sc := newPortScene(t)
			sc.h.fleet.overhead[sc.dev.ID] = collector.Overhead{Interval: 15 * time.Minute}
			sc.carrier("lan1", tc.pattern)
			e := sc.evidence(alerts.PortFlapping, 2)
			if !e.Known || e.Value != tc.transitions || e.MaxGap < 900 || e.MaxAge <= 900 {
				t.Fatalf("slow poll continuity: %+v", e)
			}
			if tc.transitions > 2 && (!strings.Contains(e.Reason, "counted between consecutive polls") || strings.Contains(e.Reason, "five-minute polls")) {
				t.Fatalf("slow poll wording: %q", e.Reason)
			}
			if tc.transitions == 0 {
				j, err := sc.h.srv.judgePorts(context.Background(), sc.dev.ID, sc.now, nil)
				if err != nil || j.Ports[0].downSince != (sc.bucket(len(tc.pattern)-1)+300)*1000 {
					t.Fatalf("sustained down run: %+v %v", j, err)
				}
			}
		})
	}
}

func TestPortViewMatchesSlowPollRuleEvidence(t *testing.T) {
	sc := newPortScene(t)
	ctx := context.Background()
	sc.h.fleet.overhead[sc.dev.ID] = collector.Overhead{Interval: 15 * time.Minute}
	sc.carrier("lan1", "1..0..1..0")
	config := alerts.Config{Name: "Slow switch flapping", DeviceID: sc.dev.ID, Condition: alerts.PortFlapping,
		Threshold: 2, HoldSeconds: 900, CooldownSeconds: 600, Urgency: alerts.UrgencyWarning, Enabled: true}
	rule, err := sc.h.srv.Alerts.SaveRule(ctx, 0, config, func(int64) (string, error) { return sc.dev.MAC, nil })
	if err != nil {
		t.Fatal(err)
	}
	e := sc.evidence(alerts.PortFlapping, config.Threshold)
	if !e.Known || e.Value != 3 {
		t.Fatalf("rule evidence: %+v", e)
	}
	res, err := sc.h.srv.SwitchPorts(ctx, sc.dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The daemon reports the fixed port-read cadence in this field, even
	// when full polls actually run every fifteen minutes.
	res.IntervalSeconds = 300
	sc.h.srv.addPortAlerts(ctx, res, nil)
	p := res.Ports[0]
	if res.AlertsReason != "" || p.Transitions == nil || float64(*p.Transitions) != e.Value || len(p.Faults) != 1 {
		t.Fatalf("view differs from rule %+v: port=%+v reason=%q", e, p, res.AlertsReason)
	}
	fault := p.Faults[0]
	if fault.RuleID != rule.ID || fault.Condition != alerts.PortFlapping || !strings.Contains(e.Reason, fault.Text) {
		t.Fatalf("view fault differs from rule: %+v; evidence=%+v", fault, e)
	}
}

func TestPortViewWithoutEnabledRulesDoesNotReadFleet(t *testing.T) {
	sc := newPortScene(t)
	ctx := context.Background()
	spy := &speedFleetSpy{}
	sc.h.srv.Fleet = spy
	for _, disabled := range []bool{false, true} {
		if disabled {
			_, err := sc.h.srv.Alerts.SaveRule(ctx, 0, alerts.Config{Name: "Disabled flapping", DeviceID: sc.dev.ID,
				Condition: alerts.PortFlapping, Threshold: 2, HoldSeconds: 900, CooldownSeconds: 600, Urgency: alerts.UrgencyWarning},
				func(int64) (string, error) { return sc.dev.MAC, nil })
			if err != nil {
				t.Fatal(err)
			}
		}
		res, err := sc.h.srv.SwitchPorts(ctx, sc.dev.ID)
		if err != nil {
			t.Fatal(err)
		}
		sc.h.srv.addPortAlerts(ctx, res, nil)
		if got := spy.calls.Load(); got != 0 {
			t.Fatalf("without enabled rules (disabled=%v): %d Fleet calls", disabled, got)
		}
	}
}

func TestPortBrieflyDownFiresNothing(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111110111111")
	sc.carrier("lan2", "111111111111")
	sc.fdb(sc.now.Add(-40*time.Minute), "lan1", "00:11:22:33:44:55")
	sc.fdb(sc.now.Add(-time.Minute), "lan1", "00:11:22:33:44:55")
	// One drop and return is two changes; the lowest threshold is 2.
	if e := sc.evidence(alerts.PortFlapping, 2); !e.Known || e.Value != 2 {
		t.Fatalf("flapping: %+v", e)
	}
	// Up now, not expected empty: the MAC is where it belongs.
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("ghost: %+v", e)
	}
	if e := sc.evidence(alerts.PortDegraded, 1); !e.Known || e.Value != 0 {
		t.Fatalf("degraded: %+v", e)
	}
}

func TestGapsAreNeverBridgedAndNeverResolve(t *testing.T) {
	sc := newPortScene(t)
	// Readings three buckets apart: a change across each gap is not counted.
	sc.carrier("lan1", "1...0...1...")
	sc.carrier("lan2", "111111111111")
	e := sc.evidence(alerts.PortFlapping, 2)
	if e.Known {
		t.Fatalf("a port whose newest reading is old must leave the rule unknown, got %+v", e)
	}
	if !strings.Contains(e.Reason, "lan1") || !strings.Contains(e.Reason, "not resolved") {
		t.Fatalf("reason should name the port and say nothing is resolved: %q", e.Reason)
	}
	// A single missing read is a gap too: up, a missing bucket, then down
	// and back up across another missing bucket counts nothing.
	sc = newPortScene(t)
	sc.carrier("lan1", "11111.00000.1")
	sc.carrier("lan2", "1111111111111")
	if e := sc.evidence(alerts.PortFlapping, 2); !e.Known || e.Value != 0 {
		t.Fatalf("changes across one missing read counted: %+v", e)
	}
}

func TestUnknownLinkFromThePortsViewIsNotJudged(t *testing.T) {
	sc := newPortScene(t)
	sc.links["lan1"] = "unknown"
	sc.links["lan2"] = "unknown"
	sc.carrier("lan1", "101010101010")
	sc.carrier("lan2", "000000000000")
	sc.fdb(sc.now.Add(-time.Minute), "lan2", "00:11:22:33:44:55")
	for _, c := range []string{alerts.PortFlapping, alerts.PortDegraded, alerts.PortGhost} {
		threshold := 2.0
		if c == alerts.PortGhost {
			threshold = 0
		}
		if e := sc.evidence(c, threshold); e.Known {
			t.Fatalf("%s judged unknown links: %+v", c, e)
		}
	}
	// One port unknown after it was read in the last hour keeps a healthy
	// sibling from confirming a recovery: its own fault could be hidden.
	sc = newPortScene(t)
	sc.links["lan1"] = "unknown"
	sc.carrier("lan1", "101010101010")
	sc.carrier("lan2", "111111111111")
	if e := sc.evidence(alerts.PortFlapping, 2); e.Known || !strings.Contains(e.Reason, "lan1") {
		t.Fatalf("a healthy sibling decided past an unknown port: %+v", e)
	}
}

func TestGhostNeedsAMACReadAfterTheLinkWentDown(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111110000")
	// The link went down 17 minutes ago; a read before that is not evidence,
	// and neither is a MAC the newest read no longer holds (aged out, or
	// flushed when the link went down).
	sc.fdbSince(sc.now.Add(-2*time.Hour), sc.now.Add(-25*time.Minute), "lan2", "00:11:22:33:44:55")
	sc.fdb(sc.now.Add(-time.Minute), "lan2")
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("aged-out MAC counted: %+v", e)
	}
	// A MAC first read a minute ago has not outlasted one forwarding table read.
	sc.fdb(sc.now.Add(-time.Minute), "lan2", "00:11:22:33:44:66")
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("MAC first read a minute ago counted: %+v", e)
	}
	// One the table has held since before the link went down, still there 16
	// minutes after it did, is a ghost, dated by that forwarding table read
	// so the rule's hold advances only on later reads that still hold it.
	read := sc.now.Add(-time.Minute)
	sc.fdbSince(sc.now.Add(-2*time.Hour), read, "lan2", "00:11:22:33:44:77")
	e := sc.evidence(alerts.PortGhost, 0)
	if !e.Known || e.Value != 1 || !strings.Contains(e.Reason, "lan2 (link down): 00:11:22:33:44:77") ||
		e.ObservedAt != read.Unix() {
		t.Fatalf("ghost on a down port: %+v", e)
	}
	owner, err := sc.h.db.AdminByName(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor := store.AccountActor{AdminID: owner.ID, Username: owner.Username}
	if _, _, err := sc.h.db.SetPortSetting(context.Background(), actor, sc.dev.ID, sc.dev.MAC, "lan2", 0,
		store.PortSettingInput{GhostOptOut: true}); err != nil {
		t.Fatal(err)
	}
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("opted-out port counted: %+v", e)
	}
}

// FDB ageing, the main false-positive risk: a MAC the table still holds a
// few minutes after the link dropped, before the bridge ages or flushes it,
// is never a ghost, however long it was there before.
func TestGhostIgnoresAMACStillAgeingOut(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111111100")
	sc.fdbSince(sc.now.Add(-6*time.Hour), sc.now.Add(-time.Minute), "lan2", "00:11:22:33:44:88")
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("MAC read 6 minutes after the link dropped counted: %+v", e)
	}
}

func TestGhostOnAPortExpectedEmpty(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111111111")
	start := sc.now
	sc.fdb(sc.now.Add(-time.Minute), "lan1", "00:11:22:33:44:77")
	sc.fdbSince(sc.now.Add(-20*time.Minute), sc.now.Add(-time.Minute), "lan1", "00:11:22:33:44:99")
	owner, _ := sc.h.db.AdminByName(context.Background(), "admin")
	if _, _, err := sc.h.db.SetPortSetting(context.Background(), store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		sc.dev.ID, sc.dev.MAC, "lan1", 0, store.PortSettingInput{ExpectEmpty: true}); err != nil {
		t.Fatal(err)
	}
	// The clock starts when the owner says the port should be empty, not
	// when the MAC was first seen there.
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 0 {
		t.Fatalf("expected-empty port judged before one window passed since the setting: %+v", e)
	}
	sc.now = sc.now.Add(20 * time.Minute)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111111111")
	sc.fdbSince(start.Add(-20*time.Minute), sc.now.Add(-time.Minute), "lan1", "00:11:22:33:44:77", "00:11:22:33:44:99")
	e := sc.evidence(alerts.PortGhost, 0)
	if !e.Known || e.Value != 2 || !strings.Contains(e.Reason, "lan1 (expected empty): 00:11:22:33:44:77, 00:11:22:33:44:99") {
		t.Fatalf("expected-empty port, 20 minutes after the setting: %+v", e)
	}
	// A brief drop: the down clock is younger than one window, but the
	// expect-empty one still holds, so the same MACs stay ghosts.
	sc.now = sc.now.Add(5 * time.Minute)
	sc.carrier("lan1", "111111111110")
	sc.carrier("lan2", "111111111111")
	sc.fdbSince(start.Add(-20*time.Minute), sc.now.Add(-time.Minute), "lan1", "00:11:22:33:44:77", "00:11:22:33:44:99")
	if e := sc.evidence(alerts.PortGhost, 0); !e.Known || e.Value != 2 || !strings.Contains(e.Reason, "lan1 (expected empty)") {
		t.Fatalf("brief drop on an expected-empty port reset its ghosts: %+v", e)
	}
	// A stale forwarding table decides nothing.
	sc.now = sc.now.Add(45 * time.Minute)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111111111")
	if e := sc.evidence(alerts.PortGhost, 0); e.Known {
		t.Fatalf("stale forwarding table judged: %+v", e)
	}
}

func TestDegradedAgainstTheSevenDayHighestOrTheOwnersOverride(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111111111111")
	// Six days ago: past the day the hourly fold may lag, inside the week.
	sc.reading(telemetry.KindPortSpeed, "lan1", sc.bucket(6*288), 1000)
	sc.reading(telemetry.KindPortSpeed, "lan1", sc.bucket(0), 100)
	sc.reading(telemetry.KindPortSpeed, "lan2", sc.bucket(0), 1000)
	e := sc.evidence(alerts.PortDegraded, 100)
	if !e.Known || e.Value != 1 || !strings.Contains(e.Reason, "lan1 at 100 Mb/s, expected 1 Gb/s (the highest in the last 7 days)") {
		t.Fatalf("downshifted port: %+v", e)
	}
	owner, _ := sc.h.db.AdminByName(context.Background(), "admin")
	speed := 100
	if _, _, err := sc.h.db.SetPortSetting(context.Background(), store.AccountActor{AdminID: owner.ID, Username: owner.Username},
		sc.dev.ID, sc.dev.MAC, "lan1", 0, store.PortSettingInput{SpeedMbps: &speed}); err != nil {
		t.Fatal(err)
	}
	if e := sc.evidence(alerts.PortDegraded, 100); !e.Known || e.Value != 0 {
		t.Fatalf("override not applied: %+v", e)
	}
	sc.reading(telemetry.KindPortRxErrors, "lan2", sc.bucket(2), 80)
	sc.reading(telemetry.KindPortTxErrors, "lan2", sc.bucket(1), 30)
	if e := sc.evidence(alerts.PortDegraded, 100); !e.Known || e.Value != 1 || !strings.Contains(e.Reason, "lan2 110 errors in the last hour") {
		t.Fatalf("errors above threshold: %+v", e)
	}
}

// However many ports and MACs a rule finds, its reason fits the alert
// state's bound, so one crowded forwarding table cannot invalidate a tick.
func TestPortReasonStaysWithinTheStateBound(t *testing.T) {
	j := portJudgements{DeviceName: "switch", Kind: "dsa", ObservedAt: 1, FDBAt: 1000}
	for i := range 80 {
		name := fmt.Sprintf("lan%d", i+1)
		j.Ports = append(j.Ports, portJudgement{Key: name, Name: name, Interface: name, Fresh: true, Down: true, ghostsDown: true,
			Ghosts: []string{fmt.Sprintf("02:00:00:00:%02x:01", i), fmt.Sprintf("02:00:00:00:%02x:02", i)}})
	}
	rule := alerts.RuleRecord{}
	rule.Condition, rule.Enabled = alerts.PortGhost, true
	e := portRuleEvidence(rule, j)
	if !e.Known || e.Value != 160 || len(e.Reason) > portReasonMax || !strings.Contains(e.Reason, "more ports") {
		t.Fatalf("crowded ghost reason: %d bytes, %+v", len(e.Reason), e)
	}
	for i := range j.Ports {
		j.Ports[i].Fresh, j.Ports[i].Gap, j.Ports[i].Ghosts = false, true, nil
	}
	if e := portRuleEvidence(rule, j); e.Known || len(e.Reason) > portReasonMax || !strings.HasSuffix(e.Reason, "not resolved") {
		t.Fatalf("crowded gap reason: %d bytes, %+v", len(e.Reason), e)
	}
	// One port with 26 MACs ahead of another: the first must not take the
	// room the "and N more" needs.
	var macs []string
	for i := range 26 {
		macs = append(macs, fmt.Sprintf("02:00:00:00:29:%02x", i))
	}
	j.Ports = []portJudgement{
		{Key: "lan1", Name: "lan1", Interface: "lan1", Fresh: true, Down: true, ghostsDown: true, Ghosts: macs},
		{Key: "lan2", Name: "lan2", Interface: "lan2", Fresh: true, Down: true, ghostsDown: true, Ghosts: []string{"02:00:00:00:30:01"}},
	}
	if e := portRuleEvidence(rule, j); !e.Known || e.Value != 27 || len(e.Reason) > portReasonMax || !strings.Contains(e.Reason, "lan2") {
		t.Fatalf("crowded first port: %d bytes, %+v", len(e.Reason), e)
	}
}

// A ghost rule's hold runs from when the oldest MAC still a ghost became
// one: a MAC that qualifies after another aged out does not inherit its hold.
func TestGhostHoldFollowsTheMACsStillThere(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111000000000")
	// The link went down at the end of the fourth bucket back from the
	// eleventh; the MAC was first read 25 minutes ago, after that.
	first := sc.now.Add(-25 * time.Minute)
	sc.fdbSince(first, sc.now.Add(-time.Minute), "lan2", "00:11:22:33:44:aa")
	e := sc.evidence(alerts.PortGhost, 0)
	if want := first.Add(portGhostPersist).Unix(); !e.Known || e.Value != 1 || e.HoldFrom != want {
		t.Fatalf("hold should start one window after the MAC was first read (%d): %+v", want, e)
	}
}

// An edge refreshed by another source while a source behind its evidence
// failed keeps its old bridge_fdb evidence (topology carries it over), so a
// MAC the latest, empty forwarding table read no longer holds must not be a
// ghost; nor may that port be called clear.
func TestGhostIgnoresForwardingEvidenceTheLatestReadDidNotConfirm(t *testing.T) {
	sc := newPortScene(t)
	sc.carrier("lan1", "111111111111")
	sc.carrier("lan2", "111000000000")
	ctx := context.Background()
	at := sc.now.Add(-time.Minute).UnixMilli()
	for source, state := range map[string]model.TopologySourceState{topology.SourceBridgeFDB: model.TopologySourceEmpty, topology.SourceNeighbors(4): model.TopologySourceError} {
		if err := sc.h.db.SaveTopologySourceState(ctx, model.TopologySourceObservation{DeviceID: sc.dev.ID,
			Source: source, State: state, ObservedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	mac := "00:11:22:33:44:bb"
	edge := &model.TopologyEdge{ChildNode: "client:" + mac, ChildMAC: mac, ParentNode: topology.DeviceNodeFor(sc.dev.MAC),
		ParentDeviceID: &sc.dev.ID, ParentPort: "lan2", Medium: "wired", Confidence: "inferred",
		ValidFrom: sc.now.Add(-2 * time.Hour).UnixMilli(), LastSeen: at,
		Evidence: []model.TopologyEvidence{
			{Kind: "bridge_fdb", Source: topology.SourceBridgeFDB, DeviceID: &sc.dev.ID, Detail: map[string]any{"interface": "lan2"}},
			{Kind: "neighbor", Source: topology.SourceNeighbors(4), DeviceID: &sc.dev.ID},
		}}
	if err := sc.h.db.SaveTopologyEdge(ctx, edge); err != nil {
		t.Fatal(err)
	}
	if e := sc.evidence(alerts.PortGhost, 0); e.Known || !strings.Contains(e.Reason, "lan2 (a forwarding table entry the latest read did not confirm)") {
		t.Fatalf("carried-over forwarding evidence judged: %+v", e)
	}
}
