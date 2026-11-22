// Package alerts evaluates controller-local rules using existing observations.
// It never polls, configures, restarts, or installs anything on a router.
package alerts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

const MaxRules = 50

// SpeedBelowPlan is the condition that compares the latest controller-host
// speed test with the contracted plan. Its target is the controller host, not
// a device, so its rules carry device ID 0 and this identity.
const (
	SpeedBelowPlan         = "speed_below_plan"
	ControllerHostIdentity = "controller-host"
	// SpeedEvidenceMaxAge is how long a completed test stays evidence. Tests
	// run only when someone acknowledges one, so an older result says nothing
	// about the line now: the rule goes unknown rather than keep deciding.
	SpeedEvidenceMaxAge = 24 * 60 * 60
)

// MemoryUse compares a device's stored five-minute memory share
// (telemetry sys_mem_pct) with a threshold in percent.
const MemoryUse = "memory_use"

// RoamRate counts the roams to or from one access point in the last hour of
// its router log (RoamRateWindow), read from the retained association
// history, against a threshold in roams. The hour must lie wholly inside one
// stretch of that log read without a break, and the access point must have
// logged an association transition at all, or the rule is unknown.
const (
	RoamRate       = "roam_rate"
	RoamRateWindow = time.Hour
	// RoamRateMax bounds the threshold: one roam every 36 ms for an hour.
	RoamRateMax = 100_000
)

// Urgency ranks a rule and every incident it opens (owner decision D23).
// It changes how an incident is drawn and ordered, never the hold, cooldown
// or evidence rules.
const (
	UrgencyCritical = "critical"
	UrgencyWarning  = "warning"
	UrgencyInfo     = "info"
)

// The six categories of D23. Client and port have no condition yet; a rule's
// category follows from its condition and is never chosen apart from it, so
// a rule cannot be filed where its evidence does not come from.
const (
	CategoryDevice   = "device"
	CategoryInternet = "internet"
	CategoryWiFi     = "wifi"
	CategoryClient   = "client"
	CategoryPort     = "port"
	CategorySystem   = "system"
)

// conditionClasses holds every condition's category and the urgency a rule
// gets when it was stored before urgency existed. Speed below plan is
// internet: it judges the line against the plan bought from the provider,
// and the controller host is only where the test runs from, not the subject.
// Roam rate is Wi-Fi: its subject is one access point, its evidence that
// access point's hostapd log, and what changes it is the radio side (cell
// overlap, transmit power, 802.11r/k/v), not any one client.
var conditionClasses = map[string]struct{ category, urgency string }{
	"device_offline": {CategoryDevice, UrgencyCritical},
	"wan_latency":    {CategoryInternet, UrgencyWarning},
	"wan_loss":       {CategoryInternet, UrgencyWarning},
	SpeedBelowPlan:   {CategoryInternet, UrgencyWarning},
	MemoryUse:        {CategorySystem, UrgencyWarning},
	RoamRate:         {CategoryWiFi, UrgencyWarning},
}

// CategoryOf is the category of a condition, empty for an unknown one.
func CategoryOf(condition string) string { return conditionClasses[condition].category }

// DefaultUrgency is the urgency a rule stored without one migrates to.
func DefaultUrgency(condition string) string { return conditionClasses[condition].urgency }

func validUrgency(urgency string) bool {
	return urgency == UrgencyCritical || urgency == UrgencyWarning || urgency == UrgencyInfo
}

var ErrNotFound = errors.New("alert rule not found")
var ErrConflict = errors.New("alert rule cannot be changed in its current state")

// ErrTargetGone and ErrTargetNotAdopted are what a TargetResolver returns
// when no device, or no adopted device, has the ID it was asked about.
var ErrTargetGone = errors.New("device not found")
var ErrTargetNotAdopted = errors.New("alert targets must be adopted devices")

// TargetResolver names the identity of the adopted device a device ID names
// now, or returns ErrTargetGone or ErrTargetNotAdopted. SaveRule calls it
// under the manager lock, for the rule's stored device and the submitted one.
type TargetResolver func(deviceID int64) (string, error)

type Config struct {
	Name            string  `json:"name"`
	Condition       string  `json:"condition"`
	DeviceID        int64   `json:"device_id"`
	Threshold       float64 `json:"threshold"`
	HoldSeconds     int64   `json:"hold_seconds"`
	CooldownSeconds int64   `json:"cooldown_seconds"`
	Urgency         string  `json:"urgency"`
	Enabled         bool    `json:"enabled"`
}

func (c Config) Validate() error {
	if strings.TrimSpace(c.Name) == "" || utf8.RuneCountInString(c.Name) > 80 || strings.ContainsAny(c.Name, "\r\n\x00") {
		return errors.New("name must contain 1–80 characters without line breaks")
	}
	if c.Condition == SpeedBelowPlan {
		if c.DeviceID != 0 {
			return errors.New("speed_below_plan is measured from the controller host; device_id must be zero")
		}
		// One completed test is the evidence: it is itself a measurement over
		// seconds, and tests never repeat on their own, so a hold could only
		// be met by a second manual run.
		if c.HoldSeconds != 0 {
			return errors.New("speed_below_plan hold_seconds must be zero; each acknowledged test is evaluated once")
		}
	} else {
		if c.DeviceID <= 0 {
			return errors.New("device_id must be positive")
		}
		if c.HoldSeconds < 60 || c.HoldSeconds > 86400 {
			return errors.New("hold_seconds must be between 60 and 86400")
		}
	}
	if c.CooldownSeconds < 60 || c.CooldownSeconds > 604800 {
		return errors.New("cooldown_seconds must be between 60 and 604800")
	}
	if math.IsNaN(c.Threshold) || math.IsInf(c.Threshold, 0) {
		return errors.New("threshold must be finite")
	}
	if !validUrgency(c.Urgency) {
		return errors.New("urgency must be critical, warning, or info")
	}
	switch c.Condition {
	case "device_offline":
		if c.Threshold != 0 {
			return errors.New("device_offline threshold must be zero")
		}
	case "wan_latency":
		if c.Threshold <= 0 || c.Threshold > 60000 {
			return errors.New("WAN latency threshold must be greater than zero and at most 60000 ms")
		}
	case "wan_loss":
		if c.Threshold <= 0 || c.Threshold > 100 {
			return errors.New("WAN loss threshold must be greater than zero and at most 100 percent")
		}
	case MemoryUse:
		// A share is at most 100 % and the rule fires above the threshold,
		// so 100 could never fire.
		if c.Threshold <= 0 || c.Threshold >= 100 {
			return errors.New("memory threshold must be greater than zero and below 100 percent")
		}
	case SpeedBelowPlan:
		// A whole percentage, as the measured share is (speedtest.PlanPercent
		// rounds it down), so the threshold and the value it is compared with
		// are read the same way: "79 % of plan" is below 80, "80 %" is not.
		if c.Threshold < 1 || c.Threshold > 100 || c.Threshold != math.Trunc(c.Threshold) {
			return errors.New("below-plan threshold must be a whole percentage from 1 to 100 of the plan")
		}
	case RoamRate:
		// A count fires above the threshold, so a fraction would round up.
		if c.Threshold < 1 || c.Threshold > RoamRateMax || c.Threshold != math.Trunc(c.Threshold) {
			return fmt.Errorf("roam threshold must be a whole number of roams from 1 to %d", RoamRateMax)
		}
	default:
		return errors.New("condition must be device_offline, wan_latency, wan_loss, memory_use, roam_rate, or speed_below_plan")
	}
	return nil
}

type Rule struct {
	Config
	// Category follows from Condition (CategoryOf); it is not part of Config
	// because no request chooses it.
	Category   string   `json:"category"`
	ID         int64    `json:"id"`
	State      string   `json:"state"`
	Since      *int64   `json:"since"`
	Value      *float64 `json:"value"`
	ObservedAt *int64   `json:"observed_at"`
	Reason     string   `json:"reason"`
}

// RuleView is a rule as the API returns it. OpenIncidentID names the rule's
// open incident, null when it has none: while it is set only Enabled may
// change, even when the incident is older than the newest 100 listed.
type RuleView struct {
	Rule
	OpenIncidentID *int64 `json:"open_incident_id"`
}

func viewOf(r RuleRecord) RuleView {
	view := RuleView{Rule: r.Rule}
	if r.IncidentID != 0 {
		id := r.IncidentID
		view.OpenIncidentID = &id
	}
	return view
}

// RuleRecord retains continuity and cooldown separately from the public view.
type RuleRecord struct {
	Rule
	TargetIdentity   string `json:"target_identity"`
	PendingSince     int64  `json:"pending_since"`
	LastEvidence     int64  `json:"last_evidence"`
	LastEvaluation   int64  `json:"last_evaluation"`
	LastNotification int64  `json:"last_notification"`
	IncidentID       int64  `json:"incident_id"`
	// For speed_below_plan: the attempt sequence of the evidence last taken
	// into LastEvidence, the test and plan revision behind the latest known
	// evidence (empty when unknown), and the test whose result the open
	// incident's last firing notice carried.
	LastSequence     int64  `json:"last_sequence,omitempty"`
	EvidenceSource   string `json:"evidence_source,omitempty"`
	EvidenceRevision int64  `json:"evidence_revision,omitempty"`
	NotifiedSource   string `json:"notified_source,omitempty"`
}

type Incident struct {
	ID         int64  `json:"id"`
	RuleID     int64  `json:"rule_id"`
	RuleName   string `json:"rule_name"`
	DeviceID   int64  `json:"device_id"`
	DeviceName string `json:"device_name"`
	Condition  string `json:"condition"`
	// Category and Urgency are the rule's when the incident opened. A rule
	// with an open incident cannot be edited, so they stay the rule's.
	Category      string   `json:"category"`
	Urgency       string   `json:"urgency"`
	State         string   `json:"state"`
	StartedAt     int64    `json:"started_at"`
	ResolvedAt    *int64   `json:"resolved_at"`
	Value         *float64 `json:"value"`
	DeliveryState string   `json:"delivery_state"`
	DeliveryError string   `json:"delivery_error"`
}

type Delivery struct {
	Configured    bool   `json:"configured"`
	Host          string `json:"host"`
	Enabled       bool   `json:"enabled"`
	LastAttemptAt *int64 `json:"last_attempt_at"`
	LastSuccessAt *int64 `json:"last_success_at"`
	LastError     string `json:"last_error"`
}

type Notification struct {
	EventID  string   `json:"event_id"`
	Event    string   `json:"event"`
	At       int64    `json:"at"`
	Incident Incident `json:"incident"`
}

type QueuedDelivery struct {
	Notification Notification `json:"notification"`
	// Attempts counts sends that finished and failed. A claim that never
	// finished (the controller stopped mid-send) is not counted.
	Attempts    int   `json:"attempts"`
	NextAttempt int64 `json:"next_attempt"`
	ExpiresAt   int64 `json:"expires_at"`
	// Claim is the token of the send in progress, empty when none is; its
	// lease ends at NextAttempt. Only the send holding the token reconciles
	// the notice. ClaimedAt is when the notice was last claimed: once it is
	// set the payload may have reached the receiver, so it is never changed.
	Claim     string `json:"claim,omitempty"`
	ClaimedAt int64  `json:"claimed_at,omitempty"`
	// Speed is the evidence a below-plan firing notice rests on, checked again
	// immediately before every attempt; nil for every other notice.
	Speed *SpeedProvenance `json:"speed,omitempty"`
}

// SpeedProvenance names the speed test behind a below-plan firing notice, its
// place in the attempt order, the contracted-plan revision it was compared
// with, and the last unix millisecond at which that result is fresh evidence.
type SpeedProvenance struct {
	JobID        string `json:"job_id"`
	Sequence     int64  `json:"sequence"`
	PlanRevision int64  `json:"plan_revision"`
	ValidUntilMS int64  `json:"valid_until_ms"`
}

// PersistentState is bounded and committed atomically with its notification
// outbox. Neither URLs nor bearer tokens are stored in plaintext.
type PersistentState struct {
	Rules                 []RuleRecord     `json:"rules"`
	Incidents             []Incident       `json:"incidents"`
	Queue                 []QueuedDelivery `json:"queue"`
	Delivery              Delivery         `json:"delivery"`
	DestinationCiphertext []byte           `json:"destination_ciphertext"`
	EvaluatedAt           *int64           `json:"evaluated_at"`
	NextRuleID            int64            `json:"next_rule_id"`
	NextIncidentID        int64            `json:"next_incident_id"`
}

type Collection struct {
	Counts struct {
		OpenIncidents int `json:"open_incidents"`
	} `json:"counts"`
	Rules       []RuleView `json:"rules"`
	Incidents   []Incident `json:"incidents"`
	Delivery    Delivery   `json:"delivery"`
	EvaluatedAt *int64     `json:"evaluated_at"`
}

type Repository interface {
	LoadAlertState(context.Context) (PersistentState, error)
	SaveAlertState(context.Context, PersistentState) error
}

type Keeper interface {
	Seal([]byte, []byte) ([]byte, error)
	Unseal([]byte, []byte) ([]byte, error)
}

type Evidence struct {
	Known      bool
	Value      float64
	ObservedAt int64
	// MaxGap is the longest step between two observations that still counts
	// as one uninterrupted run; a longer step restarts a hold. MaxAge is the
	// oldest an observation may be and still count at all; 0 means MaxGap.
	// They differ for stored buckets, which are published a little after
	// their end: the newest one may be older than the bucket spacing for a
	// moment without any reading having been missed.
	MaxGap     int64
	MaxAge     int64
	DeviceName string
	Reason     string
	// Source, Sequence and PlanRevision identify the speed test, its place in
	// the attempt order and the contracted-plan revision behind
	// speed_below_plan evidence, and ValidUntilMS is the last unix millisecond
	// at which the result is fresh; unused by other conditions.
	Source       string
	Sequence     int64
	PlanRevision int64
	ValidUntilMS int64
}

type Source func(context.Context, []RuleRecord, time.Time) (map[int64]Evidence, error)
type Sender func(context.Context, string, string, Notification) error

type Manager struct {
	mu     sync.Mutex
	Store  Repository
	Keys   func() Keeper
	Source Source
	Send   Sender
	Now    func() time.Time
	// inflight holds the sends in progress, by claim token, so a write that
	// invalidates one can stop it before the write commits.
	inflight map[string]*inflightSend
}

// inflightSend is a claimed notice whose webhook request is running outside
// the lock. A write that makes it wrong to send withdraws it: its context is
// cancelled before the write commits, so no request starts afterwards.
type inflightSend struct {
	ruleID    int64
	speed     *SpeedProvenance
	incident  int64
	cancel    context.CancelFunc
	withdrawn bool
}

func New(repository Repository, source Source, keys func() Keeper) *Manager {
	return &Manager{Store: repository, Source: source, Keys: keys, Send: SendWebhook, Now: time.Now,
		inflight: map[string]*inflightSend{}}
}

// withdraw stops the sends in progress that match. The caller holds m.mu and
// commits its write afterwards.
func (m *Manager) withdraw(match func(*inflightSend) bool) {
	for _, send := range m.inflight {
		if !send.withdrawn && match(send) {
			send.withdrawn = true
			send.cancel()
		}
	}
}

// Exclusive runs fn while no evaluation is in progress. A write to something
// below-plan evidence reads (the contracted plan, a speed test created or
// finished) goes through it, so it can never commit between a tick reading
// the evidence and saving the transition and notices it decided. A below-plan
// notice being sent is withdrawn first: the next claim checks it again
// against the evidence as the write left it.
func (m *Manager) Exclusive(fn func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.withdraw(func(send *inflightSend) bool { return send.speed != nil })
	return fn()
}

func (m *Manager) List(ctx context.Context) (Collection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return Collection{}, err
	}
	out := Collection{Rules: []RuleView{}, Incidents: []Incident{}, Delivery: s.Delivery, EvaluatedAt: s.EvaluatedAt}
	for _, incident := range s.Incidents {
		if incident.State == "firing" {
			out.Counts.OpenIncidents++
		}
	}
	for _, rule := range s.Rules {
		out.Rules = append(out.Rules, viewOf(rule))
	}
	for i := len(s.Incidents) - 1; i >= 0 && len(out.Incidents) < 100; i-- {
		out.Incidents = append(out.Incidents, s.Incidents[i])
	}
	return out, nil
}

// SaveRule creates rule id 0 or replaces rule id. A rule whose stored device can no longer be confirmed (removed,
// un-adopted, or its ID now names another device) keeps the identity it was saved with, and only Enabled may change;
// otherwise the submitted device must be adopted.
func (m *Manager) SaveRule(ctx context.Context, id int64, config Config, resolve TargetResolver) (RuleView, error) {
	if err := config.Validate(); err != nil {
		return RuleView{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return RuleView{}, err
	}
	index := -1
	for i := range s.Rules {
		if s.Rules[i].ID == id {
			index = i
			break
		}
	}
	if id != 0 && index < 0 {
		return RuleView{}, ErrNotFound
	}
	var identity string
	orphaned, err := storedTargetLost(s, index, resolve)
	switch {
	case err != nil:
		return RuleView{}, err
	case orphaned:
		previous := s.Rules[index].Config
		previous.Enabled = config.Enabled
		if previous != config {
			return RuleView{}, fmt.Errorf("%w: the rule's device is no longer adopted, so only Enabled can change", ErrConflict)
		}
		identity = s.Rules[index].TargetIdentity
	case config.Condition == SpeedBelowPlan:
		identity = ControllerHostIdentity
	default:
		if identity, err = resolve(config.DeviceID); err != nil {
			return RuleView{}, err
		}
	}
	if id == 0 {
		if len(s.Rules) >= MaxRules {
			return RuleView{}, fmt.Errorf("%w: a maximum of 50 alert rules is supported", ErrConflict)
		}
		s.NextRuleID++
		id = s.NextRuleID
		index = len(s.Rules)
		s.Rules = append(s.Rules, RuleRecord{})
	} else if s.Rules[index].IncidentID != 0 {
		previous := s.Rules[index].Config
		previous.Enabled = config.Enabled
		if previous != config || s.Rules[index].TargetIdentity != identity {
			return RuleView{}, fmt.Errorf("%w: an active rule can be disabled, but its condition cannot be edited until recovery", ErrConflict)
		}
		m.setLockedEnabled(&s, index, config.Enabled)
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return RuleView{}, err
		}
		return viewOf(s.Rules[index]), nil
	}
	m.replaceRule(&s, index, id, config, identity)
	if err := m.Store.SaveAlertState(ctx, s); err != nil {
		return RuleView{}, err
	}
	return viewOf(s.Rules[index]), nil
}

// SetRuleEnabled changes only Enabled, against the rule as stored when the lock is taken, so it never writes back
// settings another save changed meanwhile. It neither re-checks the target nor re-judges the stored settings, so a
// rule with an open incident or a lost device can always be disabled or enabled.
func (m *Manager) SetRuleEnabled(ctx context.Context, id int64, enabled bool) (RuleView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return RuleView{}, err
	}
	for index := range s.Rules {
		if s.Rules[index].ID != id {
			continue
		}
		if s.Rules[index].IncidentID != 0 {
			m.setLockedEnabled(&s, index, enabled)
		} else {
			config := s.Rules[index].Config
			config.Enabled = enabled
			m.replaceRule(&s, index, id, config, s.Rules[index].TargetIdentity)
		}
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return RuleView{}, err
		}
		return viewOf(s.Rules[index]), nil
	}
	return RuleView{}, ErrNotFound
}

// storedTargetLost reports whether rule index (none for -1) has a device that can no longer be confirmed as the one
// it was saved for.
func storedTargetLost(s PersistentState, index int, resolve TargetResolver) (bool, error) {
	if index < 0 || s.Rules[index].Condition == SpeedBelowPlan {
		return false, nil
	}
	current, err := resolve(s.Rules[index].DeviceID)
	if errors.Is(err, ErrTargetGone) || errors.Is(err, ErrTargetNotAdopted) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return current != s.Rules[index].TargetIdentity, nil
}

// setLockedEnabled changes Enabled of a rule with an open incident; the incident stays open either way.
func (m *Manager) setLockedEnabled(s *PersistentState, index int, enabled bool) {
	rule := &s.Rules[index]
	rule.Enabled = enabled
	rule.State, rule.Reason = "disabled", "Rule is disabled; the incident has not been marked recovered"
	if enabled {
		rule.State, rule.Reason = "unknown", "Waiting for fresh evidence"
	} else {
		m.cancelQueuedDeliveries(s, rule.ID)
	}
}

// replaceRule stores config as rule id at index, starting its evaluation afresh and keeping only its cooldown.
func (m *Manager) replaceRule(s *PersistentState, index int, id int64, config Config, identity string) {
	state := "unknown"
	if !config.Enabled {
		state = "disabled"
	}
	rule := Rule{Config: config, Category: CategoryOf(config.Condition), ID: id, State: state, Reason: "Waiting for the next evaluation"}
	s.Rules[index] = RuleRecord{Rule: rule, TargetIdentity: identity, LastNotification: s.Rules[index].LastNotification}
	if !config.Enabled {
		m.cancelQueuedDeliveries(s, id)
	}
}

func (m *Manager) DeleteRule(ctx context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	for i, rule := range s.Rules {
		if rule.ID != id {
			continue
		}
		s.Rules = append(s.Rules[:i], s.Rules[i+1:]...)
		// Deletion stops evaluation and queued sends. It never invents recovery.
		m.cancelQueuedDeliveries(&s, id)
		return m.Store.SaveAlertState(ctx, s)
	}
	return ErrNotFound
}

type DeliveryRequest struct {
	Enabled     bool    `json:"enabled"`
	URL         *string `json:"url"`
	BearerToken *string `json:"bearer_token"`
}

type destination struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

const DestinationContext = "oonfeewrt:alert-webhook:v1"

func (m *Manager) destination(s PersistentState) (destination, error) {
	if len(s.DestinationCiphertext) == 0 {
		return destination{}, nil
	}
	if m.Keys == nil || m.Keys() == nil {
		return destination{}, errors.New("notification keyring is unavailable")
	}
	plain, err := m.Keys().Unseal(s.DestinationCiphertext, []byte(DestinationContext))
	if err != nil {
		return destination{}, errors.New("notification destination could not be decrypted")
	}
	defer clear(plain)
	var d destination
	if json.Unmarshal(plain, &d) != nil {
		return destination{}, errors.New("notification destination is invalid")
	}
	return d, nil
}

func (m *Manager) SetDelivery(ctx context.Context, request DeliveryRequest) (Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return Delivery{}, err
	}
	// Disabling or clearing delivery must still work when its keyring cannot
	// be opened. Neither action needs to recover the saved secret.
	clearURL := request.URL != nil && strings.TrimSpace(*request.URL) == ""
	if !request.Enabled && (clearURL || request.URL == nil && request.BearerToken == nil) {
		s.Delivery.Enabled = false
		if clearURL {
			s.DestinationCiphertext = nil
			s.Delivery = Delivery{}
		}
		m.cancelQueuedDeliveries(&s, 0)
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return Delivery{}, err
		}
		return s.Delivery, nil
	}
	d, err := m.destination(s)
	if err != nil {
		return Delivery{}, err
	}
	if request.URL != nil {
		d.URL = strings.TrimSpace(*request.URL)
	}
	if request.BearerToken != nil {
		d.Token = *request.BearerToken
	}
	if len(d.Token) > 4096 || strings.ContainsAny(d.Token, "\r\n\x00") {
		return Delivery{}, errors.New("bearer token must be at most 4096 characters without line breaks")
	}
	if d.URL == "" && request.Enabled {
		return Delivery{}, errors.New("configure an HTTPS webhook URL before enabling delivery")
	}
	s.DestinationCiphertext = nil
	s.Delivery = Delivery{Enabled: request.Enabled, Configured: d.URL != ""}
	if d.URL != "" {
		u, err := ValidateWebhookURL(d.URL)
		if err != nil {
			return Delivery{}, err
		}
		s.Delivery.Host = u.Hostname()
		if m.Keys == nil || m.Keys() == nil {
			return Delivery{}, errors.New("notification keyring is unavailable")
		}
		plain, _ := json.Marshal(d)
		s.DestinationCiphertext, err = m.Keys().Seal(plain, []byte(DestinationContext))
		clear(plain)
		if err != nil {
			return Delivery{}, errors.New("notification destination could not be encrypted")
		}
	}
	// Explicit config changes never replay old events to a new destination.
	m.cancelQueuedDeliveries(&s, 0)
	if err := m.Store.SaveAlertState(ctx, s); err != nil {
		return Delivery{}, err
	}
	return s.Delivery, nil
}

// A zero rule ID cancels the entire outbox. Failed attempts that are still
// queued are cancelled too; unrelated completed delivery history is preserved.
// A matching send in progress is withdrawn before the caller commits.
func (m *Manager) cancelQueuedDeliveries(s *PersistentState, ruleID int64) {
	m.withdraw(func(send *inflightSend) bool { return ruleID == 0 || send.ruleID == ruleID })
	keep := s.Queue[:0]
	for _, queued := range s.Queue {
		if ruleID != 0 && queued.Notification.Incident.RuleID != ruleID {
			keep = append(keep, queued)
		} else {
			finishDelivery(s, queued, "cancelled", "Pending delivery cancelled by a configuration change; no historical replay was sent")
		}
	}
	s.Queue = keep
}

func (m *Manager) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	// Waiting one cadence prevents startup from replaying a burst of old data.
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tickCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			_ = m.Tick(tickCtx)
			cancel()
		}
	}
}

func (m *Manager) Tick(ctx context.Context) error {
	if err := m.evaluateRules(ctx); err != nil {
		return err
	}
	// Webhook I/O runs without the lock, so a rule, plan or delivery write
	// never waits on a network call. Each attempt is claimed and recorded
	// first, under the lock; a write that makes the notice wrong to send
	// withdraws the claim, cancelling its request, before the write commits;
	// and the outcome is reconciled only against the claim that produced it.
	for sent := 0; sent < 2; sent++ {
		c, ok, err := m.claimDelivery(ctx)
		if err != nil || !ok {
			return err
		}
		sendErr := c.destinationErr
		if sendErr == nil {
			sendErr = m.Send(c.ctx, c.destination.URL, c.destination.Token, c.delivery.Notification)
		}
		c.cancel()
		if err := m.reconcileDelivery(ctx, c, sendErr); err != nil {
			return err
		}
	}
	return nil
}

// evaluateRules reads the evidence and persists every rule's transition
// before any notification it queued is sent.
func (m *Manager) evaluateRules(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	at := m.Now()
	now := at.Unix()
	evidence, err := m.Source(ctx, s.Rules, at)
	if err != nil {
		return err
	}
	for i := range s.Rules {
		evaluate(&s, &s.Rules[i], evidence[s.Rules[i].ID], now)
	}
	s.EvaluatedAt = &now
	prune(&s)
	// A below-plan notice being sent that this evaluation no longer backs
	// (the rule recovered, went unknown or moved on to another test) is
	// withdrawn before the transition commits.
	m.withdraw(func(send *inflightSend) bool {
		if send.speed == nil {
			return false
		}
		for _, r := range s.Rules {
			if r.ID == send.ruleID {
				return !r.Enabled || r.State != "firing" || r.IncidentID != send.incident ||
					r.EvidenceSource != send.speed.JobID || r.EvidenceRevision != send.speed.PlanRevision
			}
		}
		return true
	})
	return m.Store.SaveAlertState(ctx, s)
}

type deliveryClaim struct {
	delivery       QueuedDelivery
	destination    destination
	destinationErr error
	token          string
	ctx            context.Context
	cancel         context.CancelFunc
}

// claimDelivery takes the notice at the head of the queue when it is due,
// after dropping any that expired, were disabled or no longer rest on current
// evidence, and records the claim before the network call. The stable
// event_id and an unchanged payload let receivers deduplicate a resend. A
// notice in flight in this process is never claimed twice; one left claimed
// by a controller that stopped mid-send is claimed again once its lease
// (NextAttempt) ends, without counting the unfinished attempt.
func (m *Manager) claimDelivery(ctx context.Context) (deliveryClaim, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return deliveryClaim{}, false, err
	}
	at := m.Now()
	now := at.Unix()
	for len(s.Queue) > 0 {
		q := s.Queue[0]
		if q.Claim != "" && m.inflight[q.Claim] != nil || q.NextAttempt > now {
			return deliveryClaim{}, false, nil
		}
		q.Claim = ""
		if !s.Delivery.Enabled || q.ExpiresAt < now || q.Attempts >= 3 {
			finishDelivery(&s, q, "failed", "Delivery expired or was disabled; no historical replay was sent")
			s.Queue = s.Queue[1:]
			if err := m.Store.SaveAlertState(ctx, s); err != nil {
				return deliveryClaim{}, false, err
			}
			continue
		}
		current, verified, err := m.speedNoticeCurrent(ctx, s, q, at)
		if err != nil {
			return deliveryClaim{}, false, err
		}
		// A notice never claimed has reached no receiver, so it carries the
		// share just verified rather than one stored under an older
		// calculation, and so does its open incident, so the screen and the
		// notice agree.
		if current && verified != nil && q.ClaimedAt == 0 {
			q.Notification.Incident.Value = verified
			for i := range s.Incidents {
				if s.Incidents[i].ID == q.Notification.Incident.ID && s.Incidents[i].State == "firing" {
					s.Incidents[i].Value = verified
				}
			}
		}
		if !current {
			finishDelivery(&s, q, "cancelled", "The speed test behind this incident is no longer current evidence; nothing was sent")
			s.Queue = s.Queue[1:]
			if err := m.Store.SaveAlertState(ctx, s); err != nil {
				return deliveryClaim{}, false, err
			}
			continue
		}
		token, err := claimToken()
		if err != nil {
			return deliveryClaim{}, false, err
		}
		q.Claim, q.ClaimedAt, q.NextAttempt = token, now, now+300
		s.Queue[0] = q
		s.Delivery.LastAttemptAt = &now
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return deliveryClaim{}, false, err
		}
		d, destinationErr := m.destination(s)
		// A below-plan notice is never sent after its result turns stale. The
		// clock is read again now, after the evidence check and the claim save,
		// so the time they took is never handed to the transport. The result is
		// fresh through its last fresh millisecond (ValidUntilMS, inclusive, as
		// the evidence check accepts it); with that passed, or with the clock
		// stepped back before the test's finish, the notice is cancelled unsent.
		// The bound is measured from that exact reading to the first stale
		// millisecond, never from a whole-millisecond rounding of it, so a
		// reading part-way through the last fresh millisecond gets only the
		// part left. It is a duration on the manager's clock, made into the
		// context's timeout with nothing in between.
		timeout := 5 * time.Second
		if q.Speed != nil {
			at := m.Now()
			nowMS := at.UnixMilli()
			finished := q.Speed.ValidUntilMS - SpeedEvidenceMaxAge*1000
			if nowMS > q.Speed.ValidUntilMS || nowMS < finished {
				q.Claim = ""
				finishDelivery(&s, q, "cancelled", "The speed test behind this incident is no longer current evidence; nothing was sent")
				s.Queue = s.Queue[1:]
				if err := m.Store.SaveAlertState(ctx, s); err != nil {
					return deliveryClaim{}, false, err
				}
				continue
			}
			timeout = min(timeout, time.UnixMilli(q.Speed.ValidUntilMS+1).Sub(at))
		}
		sendCtx, cancel := context.WithTimeout(ctx, timeout)
		if m.inflight == nil {
			m.inflight = map[string]*inflightSend{}
		}
		m.inflight[token] = &inflightSend{ruleID: q.Notification.Incident.RuleID, speed: q.Speed,
			incident: q.Notification.Incident.ID, cancel: cancel}
		return deliveryClaim{delivery: q, destination: d, destinationErr: destinationErr,
			token: token, ctx: sendCtx, cancel: cancel}, true, nil
	}
	return deliveryClaim{}, false, nil
}

func claimToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate delivery claim: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// reconcileDelivery records a claimed attempt's outcome against the state as
// it is now. It touches only the queue entry still holding the claim's token:
// a notice cancelled or replaced during the network call is never removed or
// counted by a response meant for another.
func (m *Manager) reconcileDelivery(ctx context.Context, c deliveryClaim, sendErr error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	send := m.inflight[c.token]
	delete(m.inflight, c.token)
	withdrawn := send != nil && send.withdrawn
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	now := m.Now().Unix()
	index := -1
	for i, q := range s.Queue {
		if q.Notification.EventID == c.delivery.Notification.EventID && q.Claim == c.token {
			index = i
			break
		}
	}
	switch {
	case sendErr != nil && withdrawn:
		// A write withdrew it before it was delivered: not an attempt. A
		// notice the write left queued is checked again at the next claim.
		if index >= 0 {
			s.Queue[index].Claim, s.Queue[index].NextAttempt = "", now
		}
	case sendErr != nil:
		// Error text from transports is untrusted and often includes URLs.
		s.Delivery.LastError = "Webhook delivery failed. Check the public HTTPS endpoint, TLS certificate, authentication and response status."
		if index >= 0 {
			q := &s.Queue[index]
			q.Claim = ""
			q.Attempts++
			finishDelivery(&s, *q, "failed", s.Delivery.LastError)
			if q.Attempts >= 3 {
				s.Queue = append(s.Queue[:index], s.Queue[index+1:]...)
			}
		}
	default:
		// The receiver accepted it, even when a write withdrew it as the
		// response arrived. A newer notice queued for the same incident and
		// event keeps its own state.
		s.Delivery.LastSuccessAt = &now
		s.Delivery.LastError = ""
		if index >= 0 {
			s.Queue = append(s.Queue[:index], s.Queue[index+1:]...)
		}
		if !queuedFor(s, c.delivery.Notification) {
			finishDelivery(&s, c.delivery, "sent", "")
		}
	}
	return m.Store.SaveAlertState(ctx, s)
}

func queuedFor(s PersistentState, n Notification) bool {
	for _, q := range s.Queue {
		if q.Notification.Incident.ID == n.Incident.ID && q.Notification.Event == n.Event {
			return true
		}
	}
	return false
}

func evaluate(s *PersistentState, r *RuleRecord, e Evidence, now int64) {
	if !r.Enabled {
		r.State, r.Reason = "disabled", "Rule is disabled"
		return
	}
	percentOnly := r.Condition == "wan_loss" || r.Condition == MemoryUse
	if r.Condition == "device_offline" && e.Value != 0 && e.Value != 1 || (percentOnly || r.Condition == SpeedBelowPlan || r.Condition == RoamRate) && (e.Value < 0 || percentOnly && e.Value > 100) {
		e.Known, e.Reason = false, "The observed value is outside the condition's valid range"
	}
	gap := e.MaxGap
	if gap <= 0 {
		gap = 120
	}
	maxAge := e.MaxAge
	if maxAge <= 0 {
		maxAge = gap
	}
	continuous := r.LastEvaluation > 0 && now-r.LastEvaluation <= 120 && now >= r.LastEvaluation
	r.LastEvaluation = now
	if !e.Known || math.IsInf(e.Value, 0) || math.IsNaN(e.Value) || e.ObservedAt <= 0 || e.ObservedAt > now || now-e.ObservedAt > maxAge {
		r.State, r.Reason, r.Value, r.ObservedAt = "unknown", e.Reason, nil, nil
		if r.Reason == "" {
			r.Reason = "Fresh observation is unavailable; existing incidents are not resolved"
		}
		r.PendingSince = 0
		r.EvidenceSource, r.EvidenceRevision = "", 0
		if r.IncidentID == 0 {
			r.LastEvidence, r.LastSequence, r.Since = 0, 0, nil
		}
		return
	}
	r.Value, r.ObservedAt = &e.Value, &e.ObservedAt
	r.EvidenceSource, r.EvidenceRevision = e.Source, e.PlanRevision
	// A newer observation: a later reading time, or for speed tests a later
	// attempt, since two tests can finish within the same second.
	newer := e.ObservedAt > r.LastEvidence
	if r.Condition == SpeedBelowPlan {
		newer = e.Sequence > r.LastSequence
	}
	breached := e.Value > r.Threshold
	switch r.Condition {
	case "device_offline":
		breached = e.Value == 1
	case SpeedBelowPlan:
		breached = e.Value < r.Threshold
	}
	if !breached {
		if r.IncidentID != 0 && !newer {
			r.State, r.Reason = "unknown", "A newer observation is required to confirm recovery"
			return
		}
		r.PendingSince, r.LastEvidence, r.LastSequence = 0, e.ObservedAt, e.Sequence
		r.State, r.Reason, r.Since = "clear", "Latest observation is within the rule threshold", nil
		if r.Condition == SpeedBelowPlan {
			r.Reason = speedReason(e, r.Threshold, false)
		}
		if r.IncidentID != 0 {
			for i := range s.Incidents {
				if s.Incidents[i].ID != r.IncidentID {
					continue
				}
				// A clock stepped back since the incident opened never dates
				// the recovery before it.
				resolvedAt := max(now, s.Incidents[i].StartedAt)
				s.Incidents[i].State, s.Incidents[i].ResolvedAt, s.Incidents[i].Value = "resolved", &resolvedAt, &e.Value
				queue(s, &s.Incidents[i], "resolved", now)
			}
			r.IncidentID, r.NotifiedSource = 0, ""
		}
		return
	}
	if r.IncidentID != 0 {
		r.LastEvidence, r.LastSequence = max(r.LastEvidence, e.ObservedAt), max(r.LastSequence, e.Sequence)
		r.State, r.Reason = "firing", "Condition remains past the threshold"
		if r.Condition == SpeedBelowPlan {
			r.Reason = speedReason(e, r.Threshold, true)
		}
		if r.Condition == SpeedBelowPlan && e.Source != r.NotifiedSource {
			refreshSpeedNotice(s, r, e, now)
		}
		return
	}
	if !continuous || r.PendingSince == 0 || e.ObservedAt-r.LastEvidence > gap || e.ObservedAt < r.LastEvidence {
		r.PendingSince = e.ObservedAt
	}
	r.LastEvidence, r.LastSequence = e.ObservedAt, e.Sequence
	r.State, r.Reason, r.Since = "pending", "Waiting for sustained, fresh evidence", &r.PendingSince
	// A below-plan rule has no hold, so it decides on the latest test even when
	// it judged that test before: a test it found clear under another threshold
	// or an older share calculation still opens an incident now. It never fires
	// twice on one test, because only a newer clear test resolves an incident.
	if (!newer && r.Condition != SpeedBelowPlan) || e.ObservedAt-r.PendingSince < r.HoldSeconds {
		return
	}
	r.State, r.Reason = "firing", "Condition persisted for the configured duration"
	if r.Condition == SpeedBelowPlan {
		r.Reason = speedReason(e, r.Threshold, true)
	}
	s.NextIncidentID++
	r.IncidentID = s.NextIncidentID
	incident := Incident{ID: r.IncidentID, RuleID: r.ID, RuleName: r.Name, DeviceID: r.DeviceID,
		DeviceName: e.DeviceName, Condition: r.Condition, Category: r.Category, Urgency: r.Urgency,
		State: "firing", StartedAt: now, Value: &e.Value, DeliveryState: "not_configured"}
	if r.LastNotification == 0 || now-r.LastNotification >= r.CooldownSeconds {
		queued := false
		if r.Condition == SpeedBelowPlan {
			queued = queueSpeedFiring(s, &incident, e, now)
		} else {
			queue(s, &incident, "firing", now)
			queued = incident.DeliveryState == "pending"
		}
		if queued {
			r.LastNotification = now
		}
	} else {
		incident.DeliveryState = "cooldown"
	}
	if r.Condition == SpeedBelowPlan {
		r.NotifiedSource = e.Source
	}
	s.Incidents = append(s.Incidents, incident)
}

// speedReason states what one test measured against the threshold. A test is
// a single measurement, so the reason never claims the line stayed below the
// plan between tests.
func speedReason(e Evidence, threshold float64, below bool) string {
	share := fmt.Sprintf("%.0f%%", e.Value)
	if e.Value >= speedtest.MaxPlanPercent {
		share = "1,000% or more"
	}
	if below {
		return fmt.Sprintf("The latest completed test measured %s of plan, below the %.0f%% threshold", share, threshold)
	}
	return fmt.Sprintf("The latest completed test measured %s of plan, at or above the %.0f%% threshold", share, threshold)
}

// queueSpeedFiring queues a below-plan firing notice resting on e. Its event
// ID names the test, so a notice about another test is never deduplicated
// against this one. It reports whether a notice was queued.
func queueSpeedFiring(s *PersistentState, incident *Incident, e Evidence, now int64) bool {
	queue(s, incident, "firing", now)
	if incident.DeliveryState != "pending" {
		return false
	}
	q := &s.Queue[len(s.Queue)-1]
	q.Notification.EventID = speedEventID(incident.ID, e.Sequence)
	q.Speed = speedProvenance(e)
	return true
}

func speedEventID(incident, sequence int64) string {
	return fmt.Sprintf("oonfeewrt-alert-%d-firing-test-%d", incident, sequence)
}

func speedProvenance(e Evidence) *SpeedProvenance {
	return &SpeedProvenance{JobID: e.Source, Sequence: e.Sequence, PlanRevision: e.PlanRevision, ValidUntilMS: e.ValidUntilMS}
}

// refreshSpeedNotice moves an open below-plan incident's undelivered firing
// notice onto a newer test that confirms the breach. A queued notice never
// claimed takes the new result, provenance and event ID. One already claimed
// may have reached the receiver, so it is never changed: it is cancelled and
// a new notice queued for the new test, as one that was cancelled or failed
// is, once per confirming test. A notice already sent, or held back by
// cooldown or by missing delivery configuration, is left alone.
func refreshSpeedNotice(s *PersistentState, r *RuleRecord, e Evidence, now int64) {
	for i := range s.Incidents {
		incident := &s.Incidents[i]
		if incident.ID != r.IncidentID {
			continue
		}
		for j := range s.Queue {
			q := &s.Queue[j]
			if q.Notification.Incident.ID != incident.ID || q.Notification.Event != "firing" {
				continue
			}
			if q.ClaimedAt == 0 {
				incident.Value, q.Notification.Incident.Value = &e.Value, &e.Value
				q.Notification.EventID = speedEventID(incident.ID, e.Sequence)
				q.Speed = speedProvenance(e)
				r.NotifiedSource = e.Source
				return
			}
			finishDelivery(s, *q, "cancelled", "A newer speed test confirmed the incident; its result is notified instead")
			s.Queue = append(s.Queue[:j], s.Queue[j+1:]...)
			break
		}
		if incident.DeliveryState != "failed" && incident.DeliveryState != "cancelled" {
			return
		}
		incident.Value = &e.Value
		if queueSpeedFiring(s, incident, e, now) {
			r.NotifiedSource, r.LastNotification = e.Source, now
		}
		return
	}
}

// speedNoticeCurrent reports whether a queued below-plan firing notice still
// rests on current evidence, reading the evidence again at the moment of the
// attempt: the rule still fires on the same incident, the clock is within the
// result's freshness, and the latest completed test is the same test, compared
// with the same plan revision, still below the threshold. A retry after the
// result turned stale or the plan changed is dropped instead of being sent
// late. Other events and conditions pass. For a current below-plan notice it
// also returns the share it verified, the value the notice should carry.
func (m *Manager) speedNoticeCurrent(ctx context.Context, s PersistentState, q QueuedDelivery, at time.Time) (bool, *float64, error) {
	n := q.Notification
	if n.Event != "firing" || n.Incident.Condition != SpeedBelowPlan {
		return true, nil, nil
	}
	if q.Speed == nil {
		return false, nil, nil
	}
	for _, r := range s.Rules {
		if r.ID != n.Incident.RuleID {
			continue
		}
		if !r.Enabled || r.State != "firing" || r.IncidentID != n.Incident.ID {
			return false, nil, nil
		}
		if at.UnixMilli() > q.Speed.ValidUntilMS {
			return false, nil, nil
		}
		evidence, err := m.Source(ctx, []RuleRecord{r}, at)
		if err != nil {
			return false, nil, err
		}
		e := evidence[r.ID]
		if !e.Known || e.Source != q.Speed.JobID || e.PlanRevision != q.Speed.PlanRevision || e.Value >= r.Threshold {
			return false, nil, nil
		}
		return true, &e.Value, nil
	}
	return false, nil, nil
}

func queue(s *PersistentState, incident *Incident, event string, now int64) {
	if !s.Delivery.Enabled || !s.Delivery.Configured {
		incident.DeliveryState = "not_configured"
		return
	}
	if len(s.Queue) >= 100 {
		incident.DeliveryState, incident.DeliveryError = "failed", "Notification queue is full"
		return
	}
	incident.DeliveryState, incident.DeliveryError = "pending", ""
	s.Queue = append(s.Queue, QueuedDelivery{Notification: Notification{
		EventID: fmt.Sprintf("oonfeewrt-alert-%d-%s", incident.ID, event), Event: event, At: now, Incident: *incident,
	}, NextAttempt: now, ExpiresAt: now + 1800})
}

func finishDelivery(s *PersistentState, q QueuedDelivery, state, detail string) {
	for i := range s.Incidents {
		if s.Incidents[i].ID == q.Notification.Incident.ID && s.Incidents[i].State == q.Notification.Event {
			s.Incidents[i].DeliveryState, s.Incidents[i].DeliveryError = state, detail
		}
	}
}

// MaxStateBytes is the largest encoded state the controller_alert_state
// table accepts (schema 31; 2097152 before). The 64 KiB above the old bound
// is the headroom the category and urgency upgrade needs: it adds at most
// 43 bytes to each of 50 rules, 500 incidents and 100 queued notices, so any
// state the old bound admitted still fits once classified, with
// RestoreReserveBytes to spare.
const MaxStateBytes = 2162688

// RestoreReserveBytes is kept free by every ordinary save for the rewrite a
// portable restore makes (PauseForRestore). That rewrite empties the queue
// and clears evidence, which only shrinks the state; what can grow is each
// rule's state and reason, at most 50 × (8 + len(restoreReason)) bytes, and
// each incident with a queued notice gains a cancellation note no longer
// than the notice that is dropped. So a state this controller saved always
// fits once paused, and a backup that would not is refused at preview.
const RestoreReserveBytes = 8192

// MaxSavedStateBytes is the bound EncodeState applies to ordinary saves.
const MaxSavedStateBytes = MaxStateBytes - RestoreReserveBytes

const restoreReason = "Waiting for fresh evaluation after controller restore; existing incidents remain open"

// PauseForRestore is the rewrite a portable restore applies to the restored
// state: delivery off, the queue cancelled without replay, and every rule
// back to awaiting fresh evidence. Open incidents stay open.
func PauseForRestore(s *PersistentState) {
	s.Delivery.Enabled, s.EvaluatedAt = false, nil
	for _, queued := range s.Queue {
		for i := range s.Incidents {
			if s.Incidents[i].ID == queued.Notification.Incident.ID {
				s.Incidents[i].DeliveryState = "cancelled"
				s.Incidents[i].DeliveryError = "Pending delivery cancelled by controller restore; no historical replay was sent"
			}
		}
	}
	s.Queue = nil
	for i := range s.Rules {
		rule := &s.Rules[i]
		rule.PendingSince, rule.LastEvaluation = 0, 0
		rule.Since, rule.Value, rule.ObservedAt = nil, nil, nil
		if rule.IncidentID == 0 {
			rule.LastEvidence = 0
		}
		rule.State, rule.Reason = "disabled", "Rule is disabled"
		if rule.Enabled {
			rule.State, rule.Reason = "unknown", restoreReason
		}
	}
}

func activeIncidents(s PersistentState) map[int64]bool {
	active := make(map[int64]bool)
	for _, r := range s.Rules {
		if r.IncidentID != 0 {
			active[r.IncidentID] = true
		}
	}
	for _, q := range s.Queue {
		active[q.Notification.Incident.ID] = true
	}
	return active
}

func prune(s *PersistentState) {
	if len(s.Incidents) <= 500 {
		return
	}
	active := activeIncidents(*s)
	remove := len(s.Incidents) - 500
	keep := s.Incidents[:0]
	for _, incident := range s.Incidents {
		if remove > 0 && !active[incident.ID] {
			remove--
			continue
		}
		keep = append(keep, incident)
	}
	s.Incidents = keep
}

// EncodeState is the stored form of s, or an error when it exceeds
// MaxSavedStateBytes. Nothing is dropped to make it fit.
func EncodeState(s *PersistentState) ([]byte, error) {
	return encodeWithin(s, MaxSavedStateBytes)
}

// EncodeRestoredState is the stored form of a state PauseForRestore
// rewrote, which may use the reserve up to MaxStateBytes.
func EncodeRestoredState(s *PersistentState) ([]byte, error) {
	return encodeWithin(s, MaxStateBytes)
}

func encodeWithin(s *PersistentState, limit int) ([]byte, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, errors.New("alert state could not be encoded")
	}
	if len(raw) > limit {
		return nil, errors.New("alert state exceeds its size limit")
	}
	return raw, nil
}
