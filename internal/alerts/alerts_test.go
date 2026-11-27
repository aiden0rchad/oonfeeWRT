package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
)

// memoryRepository is the manager's store in these tests. It is safe for the
// tick goroutines and the test to use at once; failSaves makes that many of
// the next saves fail, then saves work again. Like the SQLite store, it
// refuses a read or a write on a context that is already done; saved, when
// set, sees the context of each write that is about to commit.
type memoryRepository struct {
	mu        sync.Mutex
	raw       []byte
	failSaves int
	audits    []Audit
	saved     func(context.Context)
}

func (r *memoryRepository) LoadAlertState(ctx context.Context) (PersistentState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var state PersistentState
	if err := ctx.Err(); err != nil {
		return state, err
	}
	if len(r.raw) != 0 {
		return state, json.Unmarshal(r.raw, &state)
	}
	return state, nil
}
func (r *memoryRepository) SaveAlertState(ctx context.Context, state PersistentState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.saveLocked(ctx, state)
}
func (r *memoryRepository) saveLocked(ctx context.Context, state PersistentState) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.failSaves > 0 {
		r.failSaves--
		return errors.New("fixture persistence failure")
	}
	if r.saved != nil {
		r.saved(ctx)
	}
	var err error
	r.raw, err = json.Marshal(state)
	return err
}
func (r *memoryRepository) SaveAlertStateAudited(ctx context.Context, state PersistentState, audit Audit) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.saveLocked(ctx, state); err != nil {
		return err
	}
	r.audits = append(r.audits, audit)
	return nil
}

// failNextSaves makes the next n saves fail.
func (r *memoryRepository) failNextSaves(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failSaves = n
}

func testManager(t *testing.T) (*Manager, *memoryRepository, *Evidence, *int64) {
	t.Helper()
	keeper, err := secrets.Create(filepath.Join(t.TempDir(), "keyring"), []byte("fixture passphrase"), secrets.Params{Time: 1, MemoryKiB: 64, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { keeper.Close() })
	repository := &memoryRepository{}
	now := int64(10000)
	evidence := Evidence{Known: true, Value: 1, ObservedAt: now, MaxGap: 120, DeviceName: "Fixture gateway"}
	manager := New(repository, func(_ context.Context, rules []RuleRecord, _ time.Time) (map[int64]Evidence, error) {
		out := map[int64]Evidence{}
		for _, rule := range rules {
			e := evidence
			// Below-plan evidence carries its freshness deadline, as the API's does.
			if e.Sequence > 0 && e.ValidUntilMS == 0 {
				e.ValidUntilMS = (e.ObservedAt + e.MaxGap) * 1000
			}
			out[rule.ID] = e
		}
		return out, nil
	}, func() Keeper { return keeper })
	manager.Now = func() time.Time { return time.Unix(now, 0) }
	manager.Send = func(context.Context, string, string, Notification) error {
		t.Error("unexpected network delivery")
		return nil
	}
	manager.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		t.Error("unexpected channel delivery")
		return nil
	}
	return manager, repository, &evidence, &now
}

func ruleConfig() Config {
	return Config{Name: "Gateway offline", Condition: "device_offline", DeviceID: 1, HoldSeconds: 60, CooldownSeconds: 600, Urgency: UrgencyCritical, Enabled: true}
}

func mustTick(t *testing.T, manager *Manager) {
	t.Helper()
	if err := manager.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSustainedConditionUnknownAndRecovery(t *testing.T) {
	m, _, e, now := testManager(t)
	if _, err := m.SaveRule(context.Background(), 0, ruleConfig(), identityOf("fixture-identity")); err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
	list, _ := m.List(context.Background())
	if list.Rules[0].State != "pending" || len(list.Incidents) != 0 {
		t.Fatalf("first observation: %+v", list)
	}
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	list, _ = m.List(context.Background())
	if list.Rules[0].State != "firing" || len(list.Incidents) != 1 {
		t.Fatalf("sustained evidence: %+v", list)
	}
	e.Known = false
	*now += 60
	mustTick(t, m)
	list, _ = m.List(context.Background())
	if list.Rules[0].State != "unknown" || list.Incidents[0].State != "firing" || list.Incidents[0].ResolvedAt != nil {
		t.Fatalf("unknown falsely recovered: %+v", list)
	}
	e.Known, e.Value = true, 0
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	list, _ = m.List(context.Background())
	if list.Rules[0].State != "clear" || list.Incidents[0].State != "resolved" || *list.Incidents[0].ResolvedAt != *now {
		t.Fatalf("fresh recovery: %+v", list)
	}
}

func TestRetainedWANPointCannotSatisfyHoldAndMissingBucketResets(t *testing.T) {
	m, _, e, now := testManager(t)
	config := ruleConfig()
	config.Condition, config.Threshold, config.HoldSeconds = "wan_latency", 100, 300
	e.Value, e.MaxGap = 200, 300
	if _, err := m.SaveRule(context.Background(), 0, config, identityOf("fixture-identity")); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		mustTick(t, m)
		*now += 60
	}
	list, _ := m.List(context.Background())
	if len(list.Incidents) != 0 {
		t.Fatal("one retained point became a sustained alarm")
	}
	mustTick(t, m) // original bucket is now too old
	*now += 240
	e.ObservedAt = *now
	mustTick(t, m)
	list, _ = m.List(context.Background())
	if len(list.Incidents) != 0 || list.Rules[0].State != "pending" {
		t.Fatal("missing bucket did not reset continuity")
	}
	for range 4 {
		*now += 60
		mustTick(t, m)
	}
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	list, _ = m.List(context.Background())
	if len(list.Incidents) != 1 {
		t.Fatalf("two contiguous fresh buckets did not trigger: %+v", list)
	}
}

func TestCooldownSurvivesManagerRestartAndStopsRepeatFlood(t *testing.T) {
	m, repository, e, now := testManager(t)
	url, token := "https://hooks.example.com/private-key", "fixture-bearer-secret"
	if _, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: true, URL: &url, BearerToken: &token}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(repository.raw), "private-key") || strings.Contains(string(repository.raw), token) {
		t.Fatal("plaintext destination persisted")
	}
	deliveries := []Notification{}
	sender := func(_ context.Context, gotURL, gotToken string, notification Notification) error {
		if gotURL != url || gotToken != token {
			t.Fatal("encrypted destination did not round-trip")
		}
		deliveries = append(deliveries, notification)
		return nil
	}
	m.Send = sender
	if _, err := m.SaveRule(context.Background(), 0, ruleConfig(), identityOf("fixture-identity")); err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	if len(deliveries) != 1 || deliveries[0].Event != "firing" {
		t.Fatal("initial notification missing")
	}
	restarted := New(repository, m.Source, m.Keys)
	restarted.Now, restarted.Send = m.Now, sender
	for range 3 {
		*now += 60
		e.ObservedAt = *now
		mustTick(t, restarted)
	}
	if len(deliveries) != 1 {
		t.Fatal("firing incident repeated after restart")
	}
	e.Value = 0
	*now += 60
	e.ObservedAt = *now
	mustTick(t, restarted)
	e.Value = 1
	*now += 60
	e.ObservedAt = *now
	mustTick(t, restarted)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, restarted)
	list, _ := restarted.List(context.Background())
	if len(deliveries) != 2 || deliveries[1].Event != "resolved" || list.Incidents[0].DeliveryState != "cooldown" {
		t.Fatalf("cooldown failed: deliveries=%+v list=%+v", deliveries, list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "private-key") || strings.Contains(string(raw), token) || strings.Contains(string(raw), "destination_ciphertext") || strings.Contains(string(raw), "fixture-identity") {
		t.Fatal("collection exposed private configuration")
	}
}

func TestPersistenceFailurePreventsSendAndTransportFailureIsRedacted(t *testing.T) {
	m, repository, e, now := testManager(t)
	url := "https://hooks.example.com/secret-token"
	if _, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveRule(context.Background(), 0, ruleConfig(), identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	repository.failNextSaves(1)
	if err := m.Tick(context.Background()); err == nil {
		t.Fatal("persistence failure was ignored")
	}
	sends := 0
	m.Send = func(context.Context, string, string, Notification) error {
		sends++
		return errors.New("POST " + url + ": fixture upstream details")
	}
	mustTick(t, m)
	list, _ := m.List(context.Background())
	if sends != 1 || list.Incidents[0].DeliveryState != "failed" || strings.Contains(list.Delivery.LastError, "secret-token") {
		t.Fatalf("delivery failure was not safely exposed: %+v", list)
	}
	if strings.Contains(string(repository.raw), "fixture upstream") {
		t.Fatal("transport error leaked into durable state")
	}
	if _, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	*now += 300
	e.ObservedAt = *now
	mustTick(t, m)
	if sends != 1 {
		t.Fatal("disabled delivery retried an old event")
	}
}

func TestActiveRuleCanDisableWithoutClaimingRecovery(t *testing.T) {
	m, _, e, now := testManager(t)
	config := ruleConfig()
	rule, err := m.SaveRule(context.Background(), 0, config, identityOf("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	config.Enabled = false
	if _, err := m.SaveRule(context.Background(), rule.ID, config, identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	list, _ := m.List(context.Background())
	if list.Rules[0].State != "disabled" || list.Incidents[0].State != "firing" {
		t.Fatal("disabling a rule implied recovery")
	}
	config.DeviceID = 2
	if _, err := m.SaveRule(context.Background(), rule.ID, config, identityOf("different")); !errors.Is(err, ErrConflict) {
		t.Fatal("active rule was retargeted")
	}
}

func TestDisablingRuleCancelsOnlyItsPendingRetryWithoutRecoveryOrReplay(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := m.SaveRule(ctx, 0, ruleConfig(), identityOf("fixture")); err != nil {
			t.Fatal(err)
		}
	}
	var sends []int64
	m.Send = func(_ context.Context, _, _ string, notification Notification) error {
		sends = append(sends, notification.Incident.RuleID)
		if notification.Incident.RuleID == 1 {
			return errors.New("fixture retry")
		}
		return nil
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	state, _ := repository.LoadAlertState(ctx)
	if len(state.Queue) != 2 || state.Queue[0].Attempts != 1 {
		t.Fatal("fixture did not produce a retry and an unrelated pending send")
	}
	config := ruleConfig()
	config.Enabled = false
	if _, err := m.SaveRule(ctx, 1, config, identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	state, _ = repository.LoadAlertState(ctx)
	if len(state.Queue) != 1 || state.Queue[0].Notification.Incident.RuleID != 2 || state.Incidents[0].State != "firing" || state.Incidents[0].DeliveryState != "cancelled" || state.Incidents[1].DeliveryState != "pending" {
		t.Fatal("disable lost unrelated delivery, claimed recovery, or retained a retry")
	}
	restarted := New(repository, m.Source, m.Keys)
	restarted.Now, restarted.Send = m.Now, m.Send
	*now += 300
	e.ObservedAt = *now
	mustTick(t, restarted)
	if len(sends) != 2 || sends[0] != 1 || sends[1] != 2 {
		t.Fatalf("disabled rule retried after restart: %v", sends)
	}
	config.Enabled = true
	if _, err := restarted.SaveRule(ctx, 1, config, identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	*now += 60
	e.ObservedAt = *now
	mustTick(t, restarted)
	if len(sends) != 2 {
		t.Fatal("reenabling replayed the cancelled notification")
	}
}

// A below-plan notice that failed its first send is not retried once the test
// behind it is no longer evidence, here a day later, after a restart: the
// incident stays open, and nothing is sent late.
func TestBelowPlanRetryIsDroppedOnceItsTestIsStale(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	sends := 0
	m.Send = func(context.Context, string, string, Notification) error {
		sends++
		return errors.New("fixture retry")
	}
	// A test 23 hours 59 minutes old at 60 % of plan opens the incident; the send fails.
	*now += SpeedEvidenceMaxAge
	e.Value, e.MaxGap, e.ObservedAt, e.Sequence = 60, SpeedEvidenceMaxAge, *now-SpeedEvidenceMaxAge+60, 1
	mustTick(t, m)
	state, _ := repository.LoadAlertState(ctx)
	if sends != 1 || len(state.Queue) != 1 || state.Incidents[0].State != "firing" {
		t.Fatalf("fixture: sends=%d state=%+v", sends, state)
	}
	// The retry falls due after the test has turned stale, in a restarted manager.
	restarted := New(repository, m.Source, m.Keys)
	restarted.Now, restarted.Send = m.Now, m.Send
	*now += 300
	mustTick(t, restarted)
	state, _ = repository.LoadAlertState(ctx)
	if sends != 1 || len(state.Queue) != 0 || state.Rules[0].State != "unknown" ||
		state.Incidents[0].State != "firing" || state.Incidents[0].DeliveryState != "cancelled" {
		t.Fatalf("stale retry: sends=%d state=%+v", sends, state)
	}
}

// The time a below-plan send may take runs to the result's first stale
// millisecond, read after the evidence check and the claim save: when the
// result turns stale while they run, nothing is sent and the notice is
// cancelled, rather than the transport getting the time left before them.
func TestBelowPlanNoticeIsNotSentWhenItsResultTurnsStaleDuringTheClaim(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	sends := 0
	m.Send = func(context.Context, string, string, Notification) error {
		sends++
		return nil
	}
	// One second of freshness left when the tick starts.
	*now += SpeedEvidenceMaxAge
	e.Value, e.MaxGap, e.ObservedAt, e.Sequence, e.Source = 60, SpeedEvidenceMaxAge, *now-SpeedEvidenceMaxAge+1, 1, "test-a"
	source := m.Source
	calls := 0
	m.Source = func(ctx context.Context, rules []RuleRecord, at time.Time) (map[int64]Evidence, error) {
		calls++
		// The evaluation passes every rule; the send check passes one and
		// says so, so a source keeping state per rule keeps the others'.
		if Partial(ctx) != (calls == 2) {
			t.Errorf("call %d: Partial=%v", calls, Partial(ctx))
		}
		evidence, err := source(ctx, rules, at)
		if calls == 2 {
			// The send-time check accepts the result; the clock then passes its last fresh millisecond.
			*now += 2
		}
		return evidence, err
	}
	mustTick(t, m)
	state, _ := repository.LoadAlertState(ctx)
	if calls != 2 || sends != 0 || len(state.Queue) != 0 || state.Incidents[0].State != "firing" ||
		state.Incidents[0].DeliveryState != "cancelled" {
		t.Fatalf("sent past expiry: calls=%d sends=%d state=%+v", calls, sends, state)
	}
}

// A below-plan firing notice always carries a test that is current evidence
// at the moment it is sent. A retry moves onto a newer test that confirms the
// breach; a notice whose evidence lapses between the evaluation and the send
// (here the plan changes) is cancelled unsent; and once a later test confirms
// the breach again, that test's result is notified.
func TestBelowPlanNoticeCarriesTheTestCurrentWhenSent(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	var sent []Notification
	fail := true
	m.Send = func(_ context.Context, _, _ string, n Notification) error {
		sent = append(sent, n)
		if fail {
			return errors.New("fixture retry")
		}
		return nil
	}
	e.Value, e.MaxGap, e.ObservedAt, e.Source, e.Sequence, e.PlanRevision = 60, SpeedEvidenceMaxAge, *now, "test-a", 1, 7
	mustTick(t, m)
	if len(sent) != 1 || *sent[0].Incident.Value != 60 {
		t.Fatalf("first attempt: %+v", sent)
	}
	// Test B confirms the breach before the retry: the retry carries B.
	*now += 300
	e.Value, e.ObservedAt, e.Source, e.Sequence = 50, *now, "test-b", 2
	fail = false
	mustTick(t, m)
	state, _ := repository.LoadAlertState(ctx)
	if len(sent) != 2 || *sent[1].Incident.Value != 50 || len(state.Queue) != 0 ||
		state.Incidents[0].DeliveryState != "sent" {
		t.Fatalf("retry after a newer test: sent=%+v state=%+v", sent, state)
	}

	// A second incident: test C opens it, and the plan changes between the
	// evaluation and the send, so the send-time read no longer accepts C.
	*now += 300
	e.Value, e.ObservedAt, e.Source, e.Sequence = 90, *now, "test-recovered", 3
	mustTick(t, m)
	*now += 900
	e.Value, e.ObservedAt, e.Source, e.Sequence = 40, *now, "test-c", 4
	source := m.Source
	calls := 0
	m.Source = func(ctx context.Context, rules []RuleRecord, at time.Time) (map[int64]Evidence, error) {
		calls++
		if calls == 2 {
			return map[int64]Evidence{rules[0].ID: {Reason: "The contracted plan changed after the latest completed test"}}, nil
		}
		return source(ctx, rules, at)
	}
	before := len(sent)
	mustTick(t, m)
	state, _ = repository.LoadAlertState(ctx)
	incident := state.Incidents[len(state.Incidents)-1]
	if calls != 2 || len(sent) != before || len(state.Queue) != 0 || incident.State != "firing" ||
		incident.DeliveryState != "cancelled" {
		t.Fatalf("superseded at send time: calls=%d sent=%d state=%+v", calls, len(sent)-before, state)
	}
	// Test D confirms the breach: its result is notified once, not test C's.
	m.Source = source
	*now += 60
	e.Value, e.ObservedAt, e.Source, e.Sequence = 30, *now, "test-d", 5
	mustTick(t, m)
	mustTick(t, m)
	state, _ = repository.LoadAlertState(ctx)
	if len(sent) != before+1 || *sent[before].Incident.Value != 30 || sent[before].Event != "firing" ||
		state.Incidents[len(state.Incidents)-1].DeliveryState != "sent" {
		t.Fatalf("after a confirming test: sent=%+v state=%+v", sent[before:], state)
	}
}

// Speed tests are ordered by attempt, not by their finish second: a healthy
// result finishing in the same second as the breach resolves the incident,
// and a breach in the same second as that clear result opens a new one.
func TestBelowPlanTransitionsWithinOneSecond(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	e.MaxGap, e.ObservedAt = SpeedEvidenceMaxAge, *now
	for i, step := range []struct {
		value      float64
		state      string
		incidents  int
		openFiring int
	}{{60, "firing", 1, 1}, {95, "clear", 1, 0}, {50, "firing", 2, 1}} {
		*now++
		e.Value, e.Sequence, e.Source = step.value, int64(i+1), fmt.Sprintf("test-%d", i+1)
		mustTick(t, m)
		state, _ := repository.LoadAlertState(ctx)
		firing := 0
		for _, incident := range state.Incidents {
			if incident.State == "firing" {
				firing++
			}
		}
		if state.Rules[0].State != step.state || len(state.Incidents) != step.incidents || firing != step.openFiring {
			t.Fatalf("step %d: rule=%+v incidents=%+v", i, state.Rules[0], state.Incidents)
		}
	}
}

// The below-plan threshold is a whole percentage of the plan from 1 to 100,
// and the share it is compared with is whole too: at each bound, a share
// equal to the threshold is not below it, and one percent less is.
func TestBelowPlanThresholdIsABoundedWholePercent(t *testing.T) {
	speed := Config{Name: "Below plan", Condition: SpeedBelowPlan, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	for _, threshold := range []float64{1, 80, 100} {
		c := speed
		c.Threshold = threshold
		if err := c.Validate(); err != nil {
			t.Fatalf("%v rejected: %v", threshold, err)
		}
	}
	for _, threshold := range []float64{0, 0.5, 0.999, 1.5, 80.5, 99.999, 100.001, 101, -80, math.NaN(), math.Inf(1)} {
		c := speed
		c.Threshold = threshold
		if err := c.Validate(); err == nil {
			t.Fatalf("%v accepted", threshold)
		}
	}
	for _, threshold := range []float64{1, 80, 100} {
		m, repository, e, now := testManager(t)
		ctx := context.Background()
		c := speed
		c.Threshold = threshold
		if _, err := m.SaveRule(ctx, 0, c, identityOf(ControllerHostIdentity)); err != nil {
			t.Fatal(err)
		}
		e.MaxGap = SpeedEvidenceMaxAge
		for i, step := range []struct {
			value float64
			state string
		}{{threshold, "clear"}, {threshold - 1, "firing"}, {threshold, "clear"}} {
			*now += 60
			e.Value, e.ObservedAt, e.Sequence, e.Source = step.value, *now, int64(i+1), fmt.Sprintf("test-%d", i+1)
			mustTick(t, m)
			state, _ := repository.LoadAlertState(ctx)
			if state.Rules[0].State != step.state {
				t.Fatalf("threshold %v, share %v: rule=%+v", threshold, step.value, state.Rules[0])
			}
		}
	}
}

// A plan write cannot land between a tick reading the evidence and saving the
// transition it decided: the write waits until the tick has saved.
func TestExclusiveWriteWaitsForTheTickInProgress(t *testing.T) {
	m, repository, e, _ := testManager(t)
	ctx := context.Background()
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	e.Value, e.MaxGap = 60, SpeedEvidenceMaxAge
	reading, release := make(chan struct{}), make(chan struct{})
	source := m.Source
	m.Source = func(ctx context.Context, rules []RuleRecord, at time.Time) (map[int64]Evidence, error) {
		close(reading)
		<-release
		return source(ctx, rules, at)
	}
	ticked := make(chan error, 1)
	go func() { ticked <- m.Tick(ctx) }()
	<-reading
	written := make(chan struct{})
	go func() {
		_ = m.Exclusive(func() error {
			// The tick, if it ran first, has already saved its transition.
			if state, _ := repository.LoadAlertState(ctx); state.EvaluatedAt == nil {
				t.Error("the write ran before the tick saved what it read")
			}
			close(written)
			return nil
		})
	}()
	select {
	case <-written:
		t.Fatal("the write did not wait for the evaluation in progress")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-ticked; err != nil {
		t.Fatal(err)
	}
	<-written
}

// A write never waits on webhook I/O: while a notice is being sent, a plan or
// rule write runs at once, and the send's outcome is still recorded after.
func TestExclusiveWriteDoesNotWaitForAWebhook(t *testing.T) {
	m, repository, e, _ := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(ctx, 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	e.Value, e.MaxGap, e.Sequence = 60, SpeedEvidenceMaxAge, 1
	sending, release := make(chan struct{}), make(chan struct{})
	m.Send = func(context.Context, string, string, Notification) error {
		close(sending)
		<-release
		return nil
	}
	ticked := make(chan error, 1)
	go func() { ticked <- m.Tick(ctx) }()
	<-sending
	written := make(chan struct{})
	go func() {
		_ = m.Exclusive(func() error { close(written); return nil })
	}()
	select {
	case <-written:
	case <-time.After(time.Second):
		t.Fatal("the write waited for the webhook in flight")
	}
	close(release)
	if err := <-ticked; err != nil {
		t.Fatal(err)
	}
	state, _ := repository.LoadAlertState(ctx)
	if len(state.Queue) != 0 || len(state.Incidents) != 1 || state.Incidents[0].DeliveryState != "sent" {
		t.Fatalf("outcome after the write: %+v", state)
	}
}

func speedFixture(t *testing.T) (*Manager, *memoryRepository, *Evidence, *int64) {
	t.Helper()
	m, repository, e, now := testManager(t)
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(context.Background(), 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	e.Value, e.MaxGap, e.Source, e.Sequence, e.PlanRevision = 60, SpeedEvidenceMaxAge, "test-a", 1, 7
	return m, repository, e, now
}

// A write to below-plan evidence withdraws the notice being sent before the
// write runs: its request is already cancelled. The withdrawn attempt is not
// counted or reported as an error, and the notice is checked again at once:
// sent unchanged if the write left it current, cancelled unsent if not.
func TestEvidenceWriteWithdrawsTheBelowPlanNoticeInFlight(t *testing.T) {
	for _, invalidates := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalidates=%v", invalidates), func(t *testing.T) {
			m, repository, e, _ := speedFixture(t)
			ctx := context.Background()
			var sent []Notification
			sending := make(chan context.Context, 1)
			m.Send = func(sendCtx context.Context, _, _ string, n Notification) error {
				sent = append(sent, n)
				if len(sent) > 1 {
					return nil
				}
				sending <- sendCtx
				<-sendCtx.Done()
				return sendCtx.Err()
			}
			ticked := make(chan error, 1)
			go func() { ticked <- m.Tick(ctx) }()
			sendCtx := <-sending
			if err := m.Exclusive(func() error {
				if sendCtx.Err() == nil {
					t.Error("the write ran while the notice could still be sent")
				}
				if invalidates {
					*e = Evidence{Reason: "The latest speed test did not complete"}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-ticked; err != nil {
				t.Fatal(err)
			}
			state, _ := repository.LoadAlertState(ctx)
			want, wantState := 2, "sent"
			if invalidates {
				want, wantState = 1, "cancelled"
			}
			if len(sent) != want || len(state.Queue) != 0 || state.Delivery.LastError != "" ||
				state.Incidents[0].State != "firing" || state.Incidents[0].DeliveryState != wantState {
				t.Fatalf("sent=%+v state=%+v", sent, state)
			}
			if !invalidates && !reflect.DeepEqual(sent[0], sent[1]) {
				t.Fatalf("the resend changed the notice: %+v", sent)
			}
		})
	}
}

// A response is reconciled only against the claim that sent it. Test A's
// notice is in flight when test B confirms the breach: A's notice, possibly
// already received, is not rewritten but withdrawn and replaced by B's under
// a new event ID, and A's late success leaves B's notice queued and pending.
func TestLateResponseNeverSettlesTheNoticeThatReplacedIt(t *testing.T) {
	m, repository, e, now := speedFixture(t)
	ctx := context.Background()
	if _, err := m.evaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := m.claimDelivery(ctx, 0)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	*now += 60
	e.Value, e.ObservedAt, e.Source, e.Sequence = 50, *now, "test-b", 2
	if _, err := m.evaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if claimed.ctx.Err() == nil {
		t.Fatal("the superseded notice could still be sent")
	}
	if err := m.reconcileDelivery(ctx, claimed, nil); err != nil {
		t.Fatal(err)
	}
	state, _ := repository.LoadAlertState(ctx)
	if claimed.delivery.Notification.EventID != "oonfeewrt-alert-1-firing-test-1" || len(state.Queue) != 1 ||
		state.Queue[0].Notification.EventID != "oonfeewrt-alert-1-firing-test-2" ||
		*state.Queue[0].Notification.Incident.Value != 50 || state.Queue[0].Attempts != 0 ||
		state.Queue[0].Claim != "" || state.Incidents[0].DeliveryState != "pending" {
		t.Fatalf("claimed=%+v state=%+v", claimed.delivery, state)
	}
}

// A notice left claimed by a controller that stopped mid-send is sent again,
// unchanged, once the claim's lease ends, and the unfinished attempt is not
// counted against the three allowed.
func TestClaimLeftByAStoppedControllerIsRetriedUncounted(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveRule(ctx, 0, ruleConfig(), identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.evaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	*now += 60
	e.ObservedAt = *now
	if _, err := m.evaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	stopped, ok, err := m.claimDelivery(ctx, 0)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	restarted := New(repository, m.Source, m.Keys)
	var sent []Notification
	restarted.Now = m.Now
	restarted.Send = func(_ context.Context, _, _ string, n Notification) error {
		sent = append(sent, n)
		return errors.New("fixture retry")
	}
	*now += 299
	e.ObservedAt = *now
	mustTick(t, restarted)
	if len(sent) != 0 {
		t.Fatal("a claim was sent again inside its lease")
	}
	*now++
	mustTick(t, restarted)
	state, _ := repository.LoadAlertState(ctx)
	if len(sent) != 1 || !reflect.DeepEqual(sent[0], stopped.delivery.Notification) ||
		len(state.Queue) != 1 || state.Queue[0].Attempts != 1 {
		t.Fatalf("sent=%+v state=%+v", sent, state)
	}
}

// A below-plan notice is sent through its result's last fresh millisecond
// (inclusive, as the evidence check accepts it) and never after: the request
// ends at the first stale millisecond, measured from the exact clock reading
// (a reading 0.9 ms into the last fresh millisecond leaves 0.1 ms), one
// millisecond later the notice is cancelled unsent, and so is it when the
// clock steps back before the test's finish between the evidence check and
// the send.
func TestBelowPlanSendStopsAtTheLastFreshMillisecond(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validFor int64         // ms of freshness left at the tick
		into     time.Duration // how far into its millisecond the clock reads
		stepBack bool
		sent     bool
		maxLeft  time.Duration
	}{
		{name: "1.5 s left", validFor: 1500, sent: true, maxLeft: 1501 * time.Millisecond},
		{name: "exactly 24 h old", validFor: 0, sent: true, maxLeft: time.Millisecond},
		{name: "0.9 ms into the last fresh millisecond", validFor: 0, into: 900 * time.Microsecond, sent: true, maxLeft: 100 * time.Microsecond},
		{name: "1 ms past", validFor: -1},
		{name: "clock stepped back during the claim", validFor: 1500, stepBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repository, e, now := speedFixture(t)
			clock := *now * 1000
			m.Now = func() time.Time { return time.UnixMilli(clock).Add(tc.into) }
			e.ObservedAt, e.ValidUntilMS = *now, clock+tc.validFor
			source, calls := m.Source, 0
			m.Source = func(ctx context.Context, rules []RuleRecord, at time.Time) (map[int64]Evidence, error) {
				out, err := source(ctx, rules, at)
				// The second read is the send-time check; step back past the finish after it.
				if calls++; calls == 2 && tc.stepBack {
					clock = e.ValidUntilMS - SpeedEvidenceMaxAge*1000 - 1
				}
				return out, err
			}
			var left time.Duration
			sent := 0
			m.Send = func(ctx context.Context, _, _ string, _ Notification) error {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("no send deadline")
				}
				left, sent = time.Until(deadline), sent+1
				return nil
			}
			mustTick(t, m)
			state, _ := repository.LoadAlertState(context.Background())
			if tc.sent {
				if sent != 1 || left > tc.maxLeft || tc.validFor > 0 && left <= time.Second {
					t.Fatalf("sent=%d deadline in %v, want one send ending within %v", sent, left, tc.maxLeft)
				}
				return
			}
			if sent != 0 || len(state.Queue) != 0 || state.Incidents[0].DeliveryState != "cancelled" {
				t.Fatalf("sent=%d queue=%+v incident=%+v, want cancelled unsent", sent, state.Queue, state.Incidents[0])
			}
		})
	}
}

// A notice never claimed carries the share verified at the send, not one
// stored before: a legacy fractional value is replaced by the whole share the
// rule compares.
func TestUnclaimedBelowPlanNoticeCarriesTheVerifiedShare(t *testing.T) {
	m, repository, e, now := speedFixture(t)
	e.ObservedAt, e.ValidUntilMS = *now, (*now+SpeedEvidenceMaxAge)*1000
	var sent []Notification
	m.Send = func(_ context.Context, _, _ string, n Notification) error { sent = append(sent, n); return nil }
	mustTick(t, m)
	ctx := context.Background()
	state, _ := repository.LoadAlertState(ctx)
	if len(sent) != 1 || len(state.Queue) != 0 {
		t.Fatalf("first send=%+v queue=%+v", sent, state.Queue)
	}
	legacy := sent[0]
	stored := 59.999999999
	legacy.Incident.Value, legacy.EventID = &stored, speedEventID(legacy.Incident.ID, e.Sequence)
	state.Queue = append(state.Queue, QueuedDelivery{Notification: legacy, NextAttempt: *now, ExpiresAt: *now + 1800,
		Speed: speedProvenance(*e)})
	state.Incidents[0].Value = &stored
	if err := repository.SaveAlertState(ctx, state); err != nil {
		t.Fatal(err)
	}
	sent = nil
	mustTick(t, m)
	if len(sent) != 1 || sent[0].Incident.Value == nil || *sent[0].Incident.Value != 60 {
		t.Fatalf("resent=%+v, want the verified 60", sent)
	}
	// The open incident shows the same share the notice carried.
	if after, _ := repository.LoadAlertState(ctx); after.Incidents[0].Value == nil || *after.Incidents[0].Value != 60 {
		t.Fatalf("incident=%+v, want the verified 60", after.Incidents[0])
	}
}

// A below-plan rule decides on the latest test even when it judged that test
// before: a test once clear that is below the threshold now (another share
// calculation after an upgrade) opens one incident, and never a second.
func TestBelowPlanRuleDecidesAgainOnTheSameTest(t *testing.T) {
	m, repository, e, now := testManager(t)
	config := Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
	if _, err := m.SaveRule(context.Background(), 0, config, identityOf(ControllerHostIdentity)); err != nil {
		t.Fatal(err)
	}
	e.Value, e.MaxGap, e.Source, e.Sequence, e.PlanRevision, e.ObservedAt = 80, SpeedEvidenceMaxAge, "test-a", 1, 7, *now
	mustTick(t, m)
	e.Value = 79
	for range 2 {
		*now += 60
		mustTick(t, m)
		state, _ := repository.LoadAlertState(context.Background())
		if state.Rules[0].State != "firing" || len(state.Incidents) != 1 {
			t.Fatalf("rule=%+v incidents=%+v, want one firing incident", state.Rules[0], state.Incidents)
		}
	}
}

// A clock stepped back after a below-plan incident opened never blocks its
// recovery by a newer test: the recovery is dated no earlier than the opening.
func TestRecoveryAfterAClockStepBackIsSaved(t *testing.T) {
	m, repository, e, now := speedFixture(t)
	m.Send = func(context.Context, string, string, Notification) error { return nil }
	e.ObservedAt = *now
	mustTick(t, m)
	opened := *now
	*now -= 3600
	e.Value, e.ObservedAt, e.Source, e.Sequence = 95, *now-1, "test-b", 2
	mustTick(t, m)
	state, _ := repository.LoadAlertState(context.Background())
	if state.Rules[0].State != "clear" || state.Incidents[0].State != "resolved" ||
		*state.Incidents[0].ResolvedAt != opened {
		t.Fatalf("state=%+v", state)
	}
}

func TestDisablingRecoveredRuleCancelsPendingRecoveryDelivery(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveRule(ctx, 0, ruleConfig(), identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	m.Send = func(_ context.Context, _, _ string, notification Notification) error {
		if notification.Event == "resolved" {
			return errors.New("fixture retry")
		}
		return nil
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	*now += 60
	e.ObservedAt, e.Value = *now, 0
	mustTick(t, m)
	config := ruleConfig()
	config.Enabled = false
	if _, err := m.SaveRule(ctx, 1, config, identityOf("fixture")); err != nil {
		t.Fatal(err)
	}
	state, _ := repository.LoadAlertState(ctx)
	if len(state.Queue) != 0 || state.Incidents[0].State != "resolved" || state.Incidents[0].DeliveryState != "cancelled" {
		t.Fatal("disable retained a recovery retry or rewrote incident history")
	}
}

type staticResolver []netip.Addr

func (r staticResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return r, nil
}

func TestWebhookRejectsSSRFAndMixedDNSWithoutContactingNetwork(t *testing.T) {
	for _, raw := range []string{
		"http://example.com", "https://user:secret@example.com/", "https://example.com/#secret",
		"https://127.0.0.1/", "https://169.254.169.254/latest/meta-data/", "https://192.168.1.1/",
		"https://10.0.0.1/", "https://100.64.0.1/", "https://[::1]/", "https://[::ffff:127.0.0.1]/",
		"https://[fc00::1]/", "https://[64:ff9b::a00:1]/", "https://localhost/", "https://router.local/",
		"https://example.com:99999/", "https://example.com/%zz",
	} {
		t.Run(raw, func(t *testing.T) {
			if _, err := ValidateWebhookURL(raw); err == nil {
				t.Fatal("unsafe URL accepted")
			}
		})
	}
	if _, err := ValidateWebhookURL("https://hooks.example.com/path?token=fixture"); err != nil {
		t.Fatal(err)
	}
	_, err := publicAddresses(context.Background(), staticResolver{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")}, "rebinding.example")
	if err == nil {
		t.Fatal("mixed public/private DNS accepted")
	}
	ips, err := publicAddresses(context.Background(), staticResolver{netip.MustParseAddr("1.1.1.1")}, "public.example")
	if err != nil || len(ips) != 1 {
		t.Fatalf("public resolution rejected: %v", err)
	}
	oversized := make(staticResolver, 65)
	for i := range oversized {
		oversized[i] = netip.MustParseAddr("1.1.1.1")
	}
	if _, err := publicAddresses(context.Background(), oversized, "oversized.example"); err == nil {
		t.Fatal("unbounded DNS answer list accepted")
	}
}

func TestWebhookFallsBackAcrossValidatedAddressesWithinDeadline(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("1.1.1.1")}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	var attempts []string
	connection, err := dialValidated(ctx, ips, "443", func(attempt context.Context, network, address string) (net.Conn, error) {
		attempts = append(attempts, address)
		if network != "tcp" {
			t.Fatal("unexpected network")
		}
		if len(attempts) == 1 {
			<-attempt.Done()
			return nil, attempt.Err()
		}
		return client, nil
	})
	if err != nil || connection != client || len(attempts) != 2 || attempts[0] != "[2606:4700:4700::1111]:443" || attempts[1] != "1.1.1.1:443" {
		t.Fatalf("validated fallback failed: %v %v", attempts, err)
	}
	if ctx.Err() != nil {
		t.Fatal("first address consumed the complete request budget")
	}
}

func TestWebhookFallbackHonorsCancellationAndRedactsDialErrors(t *testing.T) {
	ips := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")}
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	_, err := dialValidated(ctx, ips, "443", func(context.Context, string, string) (net.Conn, error) {
		attempts++
		cancel()
		return nil, errors.New("private diagnostic details")
	})
	if attempts != 1 || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("cancellation or redaction failed: attempts=%d error=%v", attempts, err)
	}
}

func TestRuleValidationBounds(t *testing.T) {
	for _, edit := range []func(*Config){
		func(c *Config) { c.Name = "" }, func(c *Config) { c.DeviceID = 0 }, func(c *Config) { c.HoldSeconds = 0 },
		func(c *Config) { c.CooldownSeconds = 604801 }, func(c *Config) { c.Condition = "unknown" },
		func(c *Config) { c.Condition = "wan_loss"; c.Threshold = 101 }, func(c *Config) { c.Threshold = 1 },
	} {
		c := ruleConfig()
		edit(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid config accepted: %+v", c)
		}
	}
}

// A flapping rule fires above at least 2 changes, so one drop and return can
// never fire; a port rule's hold is at least one port-read window; a
// degraded or ghost rule fires on any port, and its incident keeps the words
// that name the ports.
func TestPortRuleBoundsAndCountConditions(t *testing.T) {
	port := func(condition string, threshold float64, hold int64) Config {
		c := ruleConfig()
		c.Condition, c.Threshold, c.HoldSeconds = condition, threshold, hold
		return c
	}
	for _, c := range []Config{port(PortFlapping, 1, 300), port(PortFlapping, 2.5, 300), port(PortFlapping, 4, 299),
		port(PortDegraded, 0, 600), port(PortGhost, 1, 900)} {
		if err := c.Validate(); err == nil {
			t.Errorf("invalid port rule accepted: %+v", c)
		}
	}
	for _, c := range []Config{port(PortFlapping, 2, 300), port(PortDegraded, 1, 300), port(PortGhost, 0, 900)} {
		if err := c.Validate(); err != nil {
			t.Errorf("valid port rule refused: %+v: %v", c, err)
		}
	}
	s := &PersistentState{}
	r := &RuleRecord{Rule: Rule{Config: port(PortGhost, 0, 300), Category: CategoryPort, ID: 1}}
	r.Enabled = true
	words := "lan2 (link down): 00:11:22:33:44:66"
	evaluate(s, r, Evidence{Known: true, Value: 1, ObservedAt: 1000, MaxGap: 600, MaxAge: 900, Reason: words}, 1000)
	if r.State != "pending" || r.IncidentID != 0 {
		t.Fatalf("first observation: %s %d", r.State, r.IncidentID)
	}
	// The evaluator runs every minute; the port evidence moves on every five.
	for now := int64(1060); now <= 1300; now += 60 {
		observed := int64(1000)
		if now == 1300 {
			observed = 1300
		}
		evaluate(s, r, Evidence{Known: true, Value: 1, ObservedAt: observed, MaxGap: 600, MaxAge: 900, Reason: words}, now)
		if now < 1300 && r.State != "pending" {
			t.Fatalf("at %d before the hold: %s", now, r.State)
		}
	}
	if r.State != "firing" || len(s.Incidents) != 1 || s.Incidents[0].Detail != words || r.Reason != words {
		t.Fatalf("after the hold: %s %+v", r.State, s.Incidents)
	}
}

// A WireGuard stale-handshake rule has no threshold of its own (each peer's
// is on the peer) and a hold of at least one read interval; it fires on any
// peer past its threshold, keeps the words naming the peers, and a later
// read with none past resolves it.
func TestWireGuardStaleRuleBoundsAndCount(t *testing.T) {
	wg := func(threshold float64, hold int64) Config {
		c := ruleConfig()
		c.Condition, c.Threshold, c.HoldSeconds = WireGuardStale, threshold, hold
		return c
	}
	for _, c := range []Config{wg(1, 300), wg(0, 299)} {
		if err := c.Validate(); err == nil {
			t.Errorf("invalid WireGuard rule accepted: %+v", c)
		}
	}
	if err := wg(0, 300).Validate(); err != nil {
		t.Fatalf("valid WireGuard rule refused: %v", err)
	}
	if CategoryOf(WireGuardStale) != CategoryDevice {
		t.Fatalf("category = %s", CategoryOf(WireGuardStale))
	}
	s := &PersistentState{}
	r := &RuleRecord{Rule: Rule{Config: wg(0, 300), Category: CategoryDevice, ID: 1}}
	r.Enabled = true
	words := "Handshake older than its threshold, which is not proof the tunnel is down: wg0 XMP4KDi6…"
	for now := int64(1000); now <= 1300; now += 60 {
		observed := int64(1000)
		if now == 1300 {
			observed = 1300
		}
		evaluate(s, r, Evidence{Known: true, Value: 1, ObservedAt: observed, MaxGap: 900, MaxAge: 900, Reason: words}, now)
	}
	if r.State != "firing" || len(s.Incidents) != 1 || s.Incidents[0].Detail != words || r.Reason != words {
		t.Fatalf("after the hold: %s %+v", r.State, s.Incidents)
	}
	evaluate(s, r, Evidence{Known: true, Value: 0, ObservedAt: 1600, MaxGap: 900, MaxAge: 900, Reason: "Every peer handshook"}, 1600)
	if r.State != "clear" || s.Incidents[0].State != "resolved" {
		t.Fatalf("recovery: %s %s", r.State, s.Incidents[0].State)
	}
}

// A ghost that replaces one that aged out starts the hold again at the read
// that first shows it, even when it could have qualified between two reads.
func TestReplacementGhostStartsItsHoldAtItsFirstRead(t *testing.T) {
	s := &PersistentState{}
	c := ruleConfig()
	c.Condition, c.Threshold, c.HoldSeconds = PortGhost, 0, 300
	r := &RuleRecord{Rule: Rule{Config: c, Category: CategoryPort, ID: 1}}
	r.Enabled = true
	ev := func(observed, holdFrom int64) Evidence {
		return Evidence{Known: true, Value: 1, ObservedAt: observed, HoldFrom: holdFrom, MaxGap: 1800, MaxAge: 2400, Reason: "lan2 (link down)"}
	}
	// MAC B is a ghost in the read at 1000; the evaluator runs every minute.
	for now := int64(1000); now < 2260; now += 60 {
		evaluate(s, r, ev(1000, 1000), now)
	}
	// The next read, at 2260, no longer holds B; MAC A, first read at 1000,
	// became one at 1900, between the two reads.
	evaluate(s, r, ev(2260, 1900), 2260)
	if r.State != "pending" || r.PendingSince != 2260 {
		t.Fatalf("replacement ghost fired or was backdated: %s since %d", r.State, r.PendingSince)
	}
	for now := int64(2320); now <= 2560; now += 60 {
		observed := int64(2260)
		if now == 2560 {
			observed = 2560
		}
		evaluate(s, r, ev(observed, 1900), now)
	}
	if r.State != "firing" {
		t.Fatalf("replacement ghost after its own hold: %s %s", r.State, r.Reason)
	}
}

func TestDeliveryCanBeDisabledAndClearedWithoutDecrypting(t *testing.T) {
	m, _, _, _ := testManager(t)
	url := "https://hooks.example.com/fixture-secret"
	if _, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	m.Keys = func() Keeper { return nil }
	delivery, err := m.SetDelivery(context.Background(), DeliveryRequest{Enabled: false})
	if err != nil || delivery.Enabled || !delivery.Configured {
		t.Fatalf("disable without key: %+v %v", delivery, err)
	}
	empty := ""
	delivery, err = m.SetDelivery(context.Background(), DeliveryRequest{Enabled: false, URL: &empty})
	if err != nil || delivery.Configured {
		t.Fatalf("clear without key: %+v %v", delivery, err)
	}
}

func TestOpenIncidentCountIncludesRowsOutsideNewestHundred(t *testing.T) {
	m, repository, _, _ := testManager(t)
	state := PersistentState{Incidents: make([]Incident, 150)}
	for i := range state.Incidents {
		state.Incidents[i] = Incident{ID: int64(i + 1), State: "resolved"}
	}
	state.Incidents[0].State = "firing"
	if err := repository.SaveAlertState(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	list, err := m.List(context.Background())
	if err != nil || len(list.Incidents) != 100 || list.Counts.OpenIncidents != 1 {
		t.Fatalf("bounded page lost full count: %+v %v", list, err)
	}
}

func TestMemoryIncidentCarriesItsCategoryAndUrgencyAndOnlyFreshEvidenceResolvesIt(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	var payloads []string
	m.Send = func(_ context.Context, _, _ string, n Notification) error {
		raw, err := json.Marshal(n) // what SendWebhook posts
		payloads = append(payloads, string(raw))
		return err
	}
	config := Config{Name: "Memory", Condition: MemoryUse, DeviceID: 1, Threshold: 90, HoldSeconds: 300, CooldownSeconds: 600, Urgency: UrgencyInfo, Enabled: true}
	rule, err := m.SaveRule(ctx, 0, config, identityOf("fixture"))
	if err != nil || rule.Category != CategorySystem {
		t.Fatalf("saved rule: %+v %v", rule, err)
	}
	e.Value, e.MaxGap = 95, 300
	// Evaluation runs every minute; the evidence is a new five-minute bucket.
	bucket := func() {
		for range 5 {
			*now += 60
			mustTick(t, m)
		}
		e.ObservedAt = *now
		mustTick(t, m)
	}
	mustTick(t, m)
	bucket()
	list, _ := m.List(ctx)
	if list.Rules[0].State != "firing" || list.Incidents[0].Category != CategorySystem || list.Incidents[0].Urgency != UrgencyInfo {
		t.Fatalf("memory incident: %+v", list)
	}
	if len(payloads) != 1 || !strings.Contains(payloads[0], `"category":"system"`) || !strings.Contains(payloads[0], `"urgency":"info"`) {
		t.Fatalf("firing payload: %v", payloads)
	}
	// A share above 100 % is not a reading, and missing evidence is not one
	// either: neither resolves the incident.
	for _, step := range []func(){func() { e.Value = 101 }, func() { e.Value, e.Known = 50, false }} {
		step()
		bucket()
		list, _ = m.List(ctx)
		if list.Rules[0].State != "unknown" || list.Incidents[0].State != "firing" {
			t.Fatalf("invalid or missing evidence resolved the incident: %+v", list)
		}
	}
	e.Known = true
	bucket()
	list, _ = m.List(ctx)
	if list.Incidents[0].State != "resolved" || len(payloads) != 2 || !strings.Contains(payloads[1], `"urgency":"info"`) {
		t.Fatalf("fresh recovery: %+v %v", list, payloads)
	}
}

func TestUrgencyAndMemoryThresholdBounds(t *testing.T) {
	memory := Config{Name: "Memory", Condition: MemoryUse, DeviceID: 1, Threshold: 90, HoldSeconds: 300, CooldownSeconds: 600, Urgency: UrgencyWarning}
	if err := memory.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.Threshold = 0 },
		func(c *Config) { c.Threshold = -1 },
		// A share never exceeds 100 %, so a rule above 100 could never fire.
		func(c *Config) { c.Threshold = 100 },
		func(c *Config) { c.Urgency = "" },
		func(c *Config) { c.Urgency = "Critical" },
		func(c *Config) { c.DeviceID = 0 },
		func(c *Config) { c.HoldSeconds = 0 },
	} {
		c := memory
		edit(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("invalid config accepted: %+v", c)
		}
	}
	for _, threshold := range []float64{0.005, 99.99} {
		c := memory
		c.Threshold = threshold
		if err := c.Validate(); err != nil {
			t.Fatalf("%v %% rejected: %v", threshold, err)
		}
	}
}

// A roam rule is filed under Wi-Fi, fires on a count above its threshold,
// and neither missing, stale nor impossible evidence opens or resolves its
// incident: only a fresh count back at or below the threshold does.
func TestRoamRateRuleIsWiFiAndOnlyFreshCountsDecideIt(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	config := Config{Name: "Roaming", Condition: RoamRate, DeviceID: 1, Threshold: 20, HoldSeconds: 120, CooldownSeconds: 600, Urgency: DefaultUrgency(RoamRate), Enabled: true}
	rule, err := m.SaveRule(ctx, 0, config, identityOf("fixture"))
	if err != nil || rule.Category != CategoryWiFi || rule.Urgency != UrgencyWarning {
		t.Fatalf("saved rule: %+v %v", rule, err)
	}
	// The router log is read about once a minute; each read is a new count.
	read := func(minutes int) {
		for range minutes {
			*now += 60
			e.ObservedAt = *now
			mustTick(t, m)
		}
	}
	state := func() (string, []Incident) {
		list, _ := m.List(ctx)
		return list.Rules[0].State, list.Incidents
	}
	e.MaxGap, e.MaxAge = 300, 300
	// Missing evidence never opens an incident, however high the value.
	e.Known, e.Value = false, 500
	read(5)
	if s, incidents := state(); s != "unknown" || len(incidents) != 0 {
		t.Fatalf("missing evidence: %s %+v", s, incidents)
	}
	e.Known, e.Value = true, 20
	read(3)
	if s, _ := state(); s != "clear" {
		t.Fatalf("a count at the threshold is not above it: %s", s)
	}
	e.Value = 21
	read(3)
	if s, incidents := state(); s != "firing" || len(incidents) != 1 || incidents[0].Category != CategoryWiFi {
		t.Fatalf("count above the threshold for the hold: %s %+v", s, incidents)
	}
	// Missing, stale or negative evidence leaves the incident open. A low
	// count from a read more than five minutes old is stale.
	e.Known, e.Value = false, 0
	read(2)
	e.Known, e.ObservedAt = true, *now-roamStaleBy
	for range 3 {
		*now += 60
		mustTick(t, m)
	}
	if s, incidents := state(); s != "unknown" || incidents[0].State != "firing" {
		t.Fatalf("missing or stale count resolved the incident: %s %+v", s, incidents)
	}
	e.Value = -1
	read(1)
	if s, incidents := state(); s != "unknown" || incidents[0].State != "firing" {
		t.Fatalf("negative count resolved the incident: %s %+v", s, incidents)
	}
	e.Value = 4
	read(1)
	if _, incidents := state(); incidents[0].State != "resolved" {
		t.Fatalf("fresh low count: %+v", incidents)
	}
}

// roamStaleBy is older than the roam rule's five-minute MaxAge.
const roamStaleBy = 301

func TestRoamRateThresholdIsAWholeCount(t *testing.T) {
	roam := Config{Name: "Roaming", Condition: RoamRate, DeviceID: 1, Threshold: 1, HoldSeconds: 300, CooldownSeconds: 600, Urgency: UrgencyInfo}
	for _, threshold := range []float64{1, RoamRateMax} {
		c := roam
		c.Threshold = threshold
		if err := c.Validate(); err != nil {
			t.Fatalf("%v rejected: %v", threshold, err)
		}
	}
	for _, threshold := range []float64{0, 0.5, 2.5, RoamRateMax + 1} {
		c := roam
		c.Threshold = threshold
		if err := c.Validate(); err == nil {
			t.Fatalf("%v accepted", threshold)
		}
	}
}

// Stored five-minute buckets are published a little after they end, while
// evaluation runs on its own minute timer. An evaluation in between still
// sees the previous bucket, which must neither restart the hold nor bridge a
// bucket that was never written.
func TestBucketHoldSurvivesPublicationDelayButNotAMissingBucket(t *testing.T) {
	for _, skip := range []bool{false, true} {
		m, _, e, now := testManager(t)
		config := Config{Name: "Memory", Condition: MemoryUse, DeviceID: 1, Threshold: 90, HoldSeconds: 600, CooldownSeconds: 600, Urgency: UrgencyWarning, Enabled: true}
		if _, err := m.SaveRule(context.Background(), 0, config, identityOf("fixture")); err != nil {
			t.Fatal(err)
		}
		const first = 9900 // a bucket end
		// Before the first high bucket the device read normal.
		e.Value, e.MaxGap, e.MaxAge, e.ObservedAt = 50, 300, 600, first-300
		// Each bucket: one evaluation 2 s after it ends, before it is
		// published, then it is published and evaluated every minute. In the
		// skip case the middle bucket is never written and the one after it is
		// published exactly at its end, while the first is still within MaxAge
		// (600 s old): only the 600 s step between the two buckets, longer than
		// MaxGap, can restart the hold.
		for end := int64(first); end <= first+600; end += 300 {
			late := skip && end == first+600
			if late {
				e.Value, e.ObservedAt = 95, end
			}
			*now = end + 2
			if late {
				*now = end
			}
			mustTick(t, m)
			if !skip || end != first+300 {
				e.Value, e.ObservedAt = 95, end
			}
			for offset := int64(32); offset < 300; offset += 60 {
				*now = end + offset
				mustTick(t, m)
			}
		}
		list, _ := m.List(context.Background())
		rule := list.Rules[0]
		if !skip && (rule.State != "firing" || len(list.Incidents) != 1) {
			t.Fatalf("uninterrupted buckets did not satisfy the hold: %+v", rule)
		}
		if skip && (rule.State != "pending" || rule.Since == nil || *rule.Since != first+600 || len(list.Incidents) != 0) {
			t.Fatalf("a missing bucket was bridged: %+v", rule)
		}
	}
}

func TestUpgradeTakesEachRecordsOwnClassAndValidationKeepsThemLinked(t *testing.T) {
	// Before urgency existed, a rule that had moved from device offline to
	// WAN latency kept its recovered offline incident and a queued notice.
	s := PersistentState{
		NextRuleID: 1, NextIncidentID: 2,
		Rules: []RuleRecord{{Rule: Rule{Config: Config{Name: "Gateway", Condition: "wan_latency", DeviceID: 1, Threshold: 80, HoldSeconds: 300, CooldownSeconds: 600, Enabled: true},
			ID: 1, State: "firing"}, TargetIdentity: "fixture", IncidentID: 2}},
		Incidents: []Incident{
			{ID: 1, RuleID: 1, RuleName: "Gateway", DeviceID: 1, Condition: "device_offline", State: "resolved", StartedAt: 100, ResolvedAt: ptr(int64(200))},
			{ID: 2, RuleID: 1, RuleName: "Gateway", DeviceID: 1, Condition: "wan_latency", State: "firing", StartedAt: 300},
		},
	}
	s.Queue = []QueuedDelivery{{Notification: Notification{EventID: "oonfeewrt-alert-1-resolved", Event: "resolved", At: 200, Incident: s.Incidents[0]}, ExpiresAt: 2000}}
	UpgradeState(&s)
	if err := ValidatePersistentState(s); err != nil {
		t.Fatal(err)
	}
	if got := s.Incidents[0]; got.Category != CategoryDevice || got.Urgency != UrgencyCritical {
		t.Fatalf("recovered incident took its rule's later class: %+v", got)
	}
	if got := s.Queue[0].Notification.Incident; got.Category != CategoryDevice || got.Urgency != UrgencyCritical {
		t.Fatalf("queued notice: %+v", got)
	}
	for name, edit := range map[string]func(*PersistentState){
		"open incident urgency differs from its rule":     func(s *PersistentState) { s.Incidents[1].Urgency = UrgencyInfo },
		"queued notice urgency differs from its incident": func(s *PersistentState) { s.Queue[0].Notification.Incident.Urgency = UrgencyInfo },
	} {
		c := s
		c.Incidents = append([]Incident(nil), s.Incidents...)
		c.Queue = append([]QueuedDelivery(nil), s.Queue...)
		edit(&c)
		if ValidatePersistentState(c) == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	// A recovered incident keeps the class it opened with after its rule's urgency changes.
	c := s
	c.Rules = append([]RuleRecord(nil), s.Rules...)
	c.Rules[0].IncidentID, c.Rules[0].Urgency = 0, UrgencyInfo
	c.Incidents = append([]Incident(nil), s.Incidents...)
	c.Incidents[1].State, c.Incidents[1].ResolvedAt = "resolved", ptr(int64(400))
	if err := ValidatePersistentState(c); err != nil {
		t.Fatalf("recovered snapshot rejected: %v", err)
	}
}

// A restored state cannot hold two rules on one client, nor a client rule
// linked to an incident another rule opened: one client's return would
// resolve the other's incident.
func TestPersistedClientRulesKeepTheirOwnClientAndIncident(t *testing.T) {
	client := func(id int64, mac string, incident int64) RuleRecord {
		return RuleRecord{Rule: Rule{Config: Config{Name: "Camera", Condition: ClientOffline, MAC: mac, HoldSeconds: ClientOfflineDefaultHold,
			CooldownSeconds: 3600, Urgency: UrgencyWarning, Enabled: true}, ID: id, Category: CategoryClient, State: "firing"}, TargetIdentity: mac, IncidentID: incident}
	}
	open := func(id, rule int64) Incident {
		return Incident{ID: id, RuleID: rule, RuleName: "Camera", Condition: ClientOffline, Category: CategoryClient, Urgency: UrgencyWarning,
			State: "firing", StartedAt: 100}
	}
	s := PersistentState{NextRuleID: 2, NextIncidentID: 2,
		Rules:     []RuleRecord{client(1, "00:11:32:aa:bb:01", 1), client(2, "00:11:32:aa:bb:02", 2)},
		Incidents: []Incident{open(1, 1), open(2, 2)}}
	if err := ValidatePersistentState(s); err != nil {
		t.Fatalf("two clients with their own incidents: %v", err)
	}
	duplicate := s
	duplicate.Rules = []RuleRecord{s.Rules[0], client(2, "00:11:32:aa:bb:01", 2)}
	if ValidatePersistentState(duplicate) == nil {
		t.Fatal("two rules on one client accepted")
	}
	crossed := s
	crossed.Rules = []RuleRecord{s.Rules[0], client(2, "00:11:32:aa:bb:02", 1)}
	if ValidatePersistentState(crossed) == nil {
		t.Fatal("a client rule linked to another rule's incident accepted")
	}
}

// A below-plan threshold saved before thresholds had to be whole is rounded
// up when the state is read: 80.5 becomes 81, so every share the old rule
// warned on still warns. Whole thresholds and other conditions are left
// alone; without the upgrade the fraction fails validation, so it can never
// be evaluated as stored.
func TestUpgradeRoundsAFractionalBelowPlanThresholdUp(t *testing.T) {
	s := PersistentState{NextRuleID: 3, Rules: []RuleRecord{
		{Rule: Rule{Config: Config{Name: "Slow line", Condition: SpeedBelowPlan, Threshold: 80.5, CooldownSeconds: 600, Enabled: true},
			ID: 1, State: "unknown"}, TargetIdentity: ControllerHostIdentity},
		{Rule: Rule{Config: Config{Name: "Line", Condition: SpeedBelowPlan, Threshold: 70, CooldownSeconds: 600, Enabled: true},
			ID: 2, State: "unknown"}, TargetIdentity: ControllerHostIdentity},
		{Rule: Rule{Config: Config{Name: "Gateway", Condition: "wan_latency", DeviceID: 1, Threshold: 80.5, HoldSeconds: 300, CooldownSeconds: 600, Enabled: true},
			ID: 3, State: "unknown"}, TargetIdentity: "fixture"},
	}}
	raw := s
	raw.Rules = append([]RuleRecord(nil), s.Rules...)
	for i := range raw.Rules {
		raw.Rules[i].Category, raw.Rules[i].Urgency = CategoryOf(raw.Rules[i].Condition), DefaultUrgency(raw.Rules[i].Condition)
	}
	if ValidatePersistentState(raw) == nil {
		t.Fatal("a fractional below-plan threshold passed validation without the upgrade")
	}
	UpgradeState(&s)
	if err := ValidatePersistentState(s); err != nil {
		t.Fatal(err)
	}
	if got := []float64{s.Rules[0].Threshold, s.Rules[1].Threshold, s.Rules[2].Threshold}; got[0] != 81 || got[1] != 70 || got[2] != 80.5 {
		t.Fatalf("thresholds after upgrade: %v", got)
	}
	// A threshold that was never valid (Phase 4 required 1 to 100) is not
	// rounded into validity: a damaged backup is still refused.
	for _, threshold := range []float64{0.5, 100.5, -3.2} {
		bad := raw
		bad.Rules = append([]RuleRecord(nil), raw.Rules...)
		bad.Rules[0].Threshold = threshold
		UpgradeState(&bad)
		if ValidatePersistentState(bad) == nil {
			t.Fatalf("threshold %v became valid by upgrade: %v", threshold, bad.Rules[0].Threshold)
		}
	}
}

// A rule that decided on a test before the upgrade moved its threshold
// decides on that test once more: clear at 80.7 % under 80.5, the same test
// is 80 % under 81 and fires, rather than staying pending until another test.
// A never-claimed queued notice takes a whole value; a claimed one keeps its
// exact payload, which a resend must repeat.
func TestUpgradeRedecidesTheLatestTestAndRoundsUnclaimedNotices(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	value, claimedValue := 79.6, 85.3
	s := PersistentState{NextRuleID: 1, NextIncidentID: 2,
		Rules: []RuleRecord{{Rule: Rule{Config: Config{Name: "Slow line", Condition: SpeedBelowPlan, Threshold: 80.5, CooldownSeconds: 600, Enabled: true},
			ID: 1, State: "clear"}, TargetIdentity: ControllerHostIdentity, LastEvidence: *now - 60, LastSequence: 5}},
		Incidents: []Incident{
			{ID: 1, RuleID: 1, RuleName: "Slow line", Condition: SpeedBelowPlan, State: "resolved", StartedAt: 100, ResolvedAt: ptr(int64(200)), Value: &claimedValue},
			{ID: 2, RuleID: 1, RuleName: "Slow line", Condition: SpeedBelowPlan, State: "resolved", StartedAt: 300, ResolvedAt: ptr(int64(400)), Value: &value},
		},
		Queue: []QueuedDelivery{
			{Notification: Notification{EventID: "oonfeewrt-alert-1-resolved", Event: "resolved", At: 200,
				Incident: Incident{ID: 1, RuleID: 1, RuleName: "Slow line", Condition: SpeedBelowPlan, State: "resolved", StartedAt: 100, ResolvedAt: ptr(int64(200)), Value: &claimedValue}},
				ExpiresAt: *now + 3600, Claim: "stopped-mid-send", ClaimedAt: *now - 10, NextAttempt: *now + 3600},
			{Notification: Notification{EventID: "oonfeewrt-alert-2-resolved", Event: "resolved", At: 400,
				Incident: Incident{ID: 2, RuleID: 1, RuleName: "Slow line", Condition: SpeedBelowPlan, State: "resolved", StartedAt: 300, ResolvedAt: ptr(int64(400)), Value: &value}},
				ExpiresAt: *now + 3600},
		},
	}
	UpgradeState(&s)
	if err := ValidatePersistentState(s); err != nil {
		t.Fatal(err)
	}
	if got := s.Queue[0].Notification.Incident.Value; *got != 85.3 {
		t.Fatalf("claimed notice changed: %v", *got)
	}
	if got := s.Queue[1].Notification.Incident.Value; *got != 79 {
		t.Fatalf("unclaimed notice: %v", *got)
	}
	s.Queue = nil // no delivery is configured in this fixture
	if err := repository.SaveAlertState(ctx, s); err != nil {
		t.Fatal(err)
	}
	// The same test as before the upgrade, its share now a whole 80.
	e.MaxGap, e.Value, e.ObservedAt, e.Sequence, e.Source = SpeedEvidenceMaxAge, 80, *now-60, 5, "test-5"
	mustTick(t, m)
	state, _ := repository.LoadAlertState(ctx)
	if state.Rules[0].State != "firing" || len(state.Incidents) != 3 || state.Incidents[2].State != "firing" {
		t.Fatalf("latest test not decided again: rule=%+v incidents=%+v", state.Rules[0], state.Incidents)
	}
}

func TestAnActiveRulesUrgencyCannotChangeUnderItsOpenIncident(t *testing.T) {
	m, _, e, now := testManager(t)
	config := ruleConfig()
	rule, err := m.SaveRule(context.Background(), 0, config, identityOf("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	config.Urgency = UrgencyInfo
	if _, err := m.SaveRule(context.Background(), rule.ID, config, identityOf("fixture")); !errors.Is(err, ErrConflict) {
		t.Fatalf("urgency changed under an open incident: %v", err)
	}
	// The evidence goes missing: the rule stops saying firing, but its
	// incident is still open, and the view still names it, including in the
	// answer to an Enabled-only save.
	e.Known = false
	*now += 60
	mustTick(t, m)
	list, _ := m.List(context.Background())
	open := list.Rules[0].OpenIncidentID
	if list.Rules[0].State != "unknown" || open == nil || *open != list.Incidents[0].ID || list.Incidents[0].State != "firing" {
		t.Fatalf("rule %+v, incidents %+v", list.Rules[0], list.Incidents)
	}
	config.Urgency, config.Enabled = UrgencyCritical, false
	saved, err := m.SaveRule(context.Background(), rule.ID, config, identityOf("fixture"))
	if err != nil || saved.OpenIncidentID == nil || *saved.OpenIncidentID != *open {
		t.Fatalf("enabled-only save: %+v %v", saved, err)
	}
	// The Enabled-only write changes nothing else, and the incident stays open through it.
	enabled, err := m.SetRuleEnabled(context.Background(), rule.ID, true)
	list, _ = m.List(context.Background())
	if err != nil || !enabled.Enabled || enabled.Urgency != UrgencyCritical || enabled.OpenIncidentID == nil || *enabled.OpenIncidentID != *open || list.Incidents[0].State != "firing" {
		t.Fatalf("set enabled: %+v %v, incidents %+v", enabled, err, list.Incidents)
	}
	if _, err := m.SetRuleEnabled(context.Background(), 99, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing rule: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// identityOf resolves every device ID to identity, as if one adopted device answered them all.
func identityOf(identity string) TargetResolver {
	return func(int64) (string, error) { return identity, nil }
}
