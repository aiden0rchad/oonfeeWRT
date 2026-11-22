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

var ErrNotFound = errors.New("alert rule not found")
var ErrConflict = errors.New("alert rule cannot be changed in its current state")

type Config struct {
	Name            string  `json:"name"`
	Condition       string  `json:"condition"`
	DeviceID        int64   `json:"device_id"`
	Threshold       float64 `json:"threshold"`
	HoldSeconds     int64   `json:"hold_seconds"`
	CooldownSeconds int64   `json:"cooldown_seconds"`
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
	case SpeedBelowPlan:
		if c.Threshold < 1 || c.Threshold > 100 {
			return errors.New("below-plan threshold must be between 1 and 100 percent of the plan")
		}
	default:
		return errors.New("condition must be device_offline, wan_latency, wan_loss, or speed_below_plan")
	}
	return nil
}

type Rule struct {
	Config
	ID         int64    `json:"id"`
	State      string   `json:"state"`
	Since      *int64   `json:"since"`
	Value      *float64 `json:"value"`
	ObservedAt *int64   `json:"observed_at"`
	Reason     string   `json:"reason"`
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
	ID            int64    `json:"id"`
	RuleID        int64    `json:"rule_id"`
	RuleName      string   `json:"rule_name"`
	DeviceID      int64    `json:"device_id"`
	DeviceName    string   `json:"device_name"`
	Condition     string   `json:"condition"`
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
	Rules       []Rule     `json:"rules"`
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
	MaxGap     int64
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
	out := Collection{Rules: []Rule{}, Incidents: []Incident{}, Delivery: s.Delivery, EvaluatedAt: s.EvaluatedAt}
	for _, incident := range s.Incidents {
		if incident.State == "firing" {
			out.Counts.OpenIncidents++
		}
	}
	for _, rule := range s.Rules {
		out.Rules = append(out.Rules, rule.Rule)
	}
	for i := len(s.Incidents) - 1; i >= 0 && len(out.Incidents) < 100; i-- {
		out.Incidents = append(out.Incidents, s.Incidents[i])
	}
	return out, nil
}

func (m *Manager) SaveRule(ctx context.Context, id int64, config Config, identity string) (Rule, error) {
	if err := config.Validate(); err != nil {
		return Rule{}, err
	}
	if identity == "" {
		return Rule{}, errors.New("device identity is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return Rule{}, err
	}
	index := -1
	for i := range s.Rules {
		if s.Rules[i].ID == id {
			index = i
			break
		}
	}
	if id != 0 && index < 0 {
		return Rule{}, ErrNotFound
	}
	if id == 0 {
		if len(s.Rules) >= MaxRules {
			return Rule{}, fmt.Errorf("%w: a maximum of 50 alert rules is supported", ErrConflict)
		}
		s.NextRuleID++
		id = s.NextRuleID
		index = len(s.Rules)
		s.Rules = append(s.Rules, RuleRecord{})
	} else if s.Rules[index].IncidentID != 0 {
		previous := s.Rules[index].Config
		previous.Enabled = config.Enabled
		if previous != config || s.Rules[index].TargetIdentity != identity {
			return Rule{}, fmt.Errorf("%w: an active rule can be disabled, but its condition cannot be edited until recovery", ErrConflict)
		}
		s.Rules[index].Enabled = config.Enabled
		s.Rules[index].State, s.Rules[index].Reason = "disabled", "Rule is disabled; the incident has not been marked recovered"
		if config.Enabled {
			s.Rules[index].State, s.Rules[index].Reason = "unknown", "Waiting for fresh evidence"
		} else {
			m.cancelQueuedDeliveries(&s, id)
		}
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return Rule{}, err
		}
		return s.Rules[index].Rule, nil
	}
	state := "unknown"
	if !config.Enabled {
		state = "disabled"
	}
	rule := Rule{Config: config, ID: id, State: state, Reason: "Waiting for the next evaluation"}
	lastNotification := s.Rules[index].LastNotification
	s.Rules[index] = RuleRecord{Rule: rule, TargetIdentity: identity, LastNotification: lastNotification}
	if !config.Enabled {
		m.cancelQueuedDeliveries(&s, id)
	}
	if err := m.Store.SaveAlertState(ctx, s); err != nil {
		return Rule{}, err
	}
	return rule, nil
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
		current, err := m.speedNoticeCurrent(ctx, s, q, at)
		if err != nil {
			return deliveryClaim{}, false, err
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
		// A below-plan notice is never sent after its result turns stale: the
		// request is cancelled at the result's last fresh millisecond.
		timeout := 5 * time.Second
		if q.Speed != nil {
			timeout = min(timeout, time.Duration(q.Speed.ValidUntilMS-at.UnixMilli())*time.Millisecond)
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
	if r.Condition == "device_offline" && e.Value != 0 && e.Value != 1 || (r.Condition == "wan_loss" || r.Condition == SpeedBelowPlan) && (e.Value < 0 || r.Condition == "wan_loss" && e.Value > 100) {
		e.Known, e.Reason = false, "The observed value is outside the condition's valid range"
	}
	gap := e.MaxGap
	if gap <= 0 {
		gap = 120
	}
	continuous := r.LastEvaluation > 0 && now-r.LastEvaluation <= 120 && now >= r.LastEvaluation
	r.LastEvaluation = now
	if !e.Known || math.IsInf(e.Value, 0) || math.IsNaN(e.Value) || e.ObservedAt <= 0 || e.ObservedAt > now || now-e.ObservedAt > gap {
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
	if !newer || e.ObservedAt-r.PendingSince < r.HoldSeconds {
		return
	}
	r.State, r.Reason = "firing", "Condition persisted for the configured duration"
	s.NextIncidentID++
	r.IncidentID = s.NextIncidentID
	incident := Incident{ID: r.IncidentID, RuleID: r.ID, RuleName: r.Name, DeviceID: r.DeviceID,
		DeviceName: e.DeviceName, Condition: r.Condition, State: "firing", StartedAt: now,
		Value: &e.Value, DeliveryState: "not_configured"}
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
// result's freshness, and the newest test is the same test, compared with the
// same plan revision, still below the threshold. A retry after the result
// turned stale, a newer attempt failed or the plan changed is dropped instead
// of being sent late. Other events and conditions pass.
func (m *Manager) speedNoticeCurrent(ctx context.Context, s PersistentState, q QueuedDelivery, at time.Time) (bool, error) {
	n := q.Notification
	if n.Event != "firing" || n.Incident.Condition != SpeedBelowPlan {
		return true, nil
	}
	if q.Speed == nil {
		return false, nil
	}
	for _, r := range s.Rules {
		if r.ID != n.Incident.RuleID {
			continue
		}
		if !r.Enabled || r.State != "firing" || r.IncidentID != n.Incident.ID {
			return false, nil
		}
		if at.UnixMilli() > q.Speed.ValidUntilMS {
			return false, nil
		}
		evidence, err := m.Source(ctx, []RuleRecord{r}, at)
		if err != nil {
			return false, err
		}
		e := evidence[r.ID]
		return e.Known && e.Source == q.Speed.JobID && e.PlanRevision == q.Speed.PlanRevision &&
			e.Value < r.Threshold, nil
	}
	return false, nil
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

func prune(s *PersistentState) {
	if len(s.Incidents) <= 500 {
		return
	}
	active := make(map[int64]bool)
	for _, r := range s.Rules {
		if r.IncidentID != 0 {
			active[r.IncidentID] = true
		}
	}
	for _, q := range s.Queue {
		active[q.Notification.Incident.ID] = true
	}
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
