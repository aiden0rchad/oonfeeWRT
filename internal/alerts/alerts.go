// Package alerts evaluates controller-local rules using existing observations.
// It never polls, configures, restarts, or installs anything on a router.
package alerts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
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

// CPUUse compares a device's stored five-minute CPU share (telemetry
// sys_cpu_pct, busy over total between /proc/stat readings) with a threshold
// in percent. Evidence follows the memory rule exactly.
const CPUUse = "cpu_use"

// TemperatureHigh compares a device's stored five-minute temperature
// (telemetry sys_temp_c, the hottest valid thermal zone) with a threshold in
// °C. Evidence follows the memory rule exactly; a device with no sensor, a
// refused read or no usable value stores nothing and stays unknown.
const (
	TemperatureHigh = "temperature_high"
	// TemperatureMinC and TemperatureMaxC bound both a stored reading and a
	// threshold: the collector keeps only zone readings in this range.
	TemperatureMinC = -40
	TemperatureMaxC = 150
)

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

// ClientOffline follows one client by its MAC (owner opt-in, Phase 12): it
// is offline when no managed device holds a current presence proof for it,
// the same test as the Clients screen's Online column, while every device
// that last saw it is still reachable and has read again the source that saw
// it. A client whose witnesses cannot be read is unknown, never offline. Its
// rules carry device ID 0 and the MAC as their identity; a locally
// administered (randomised) MAC is refused, since the client may replace it
// at any time.
const (
	ClientOffline = "client_offline"
	// ClientOfflineDefaultHold is the hold the client panel's opt-in uses:
	// twice the Clients screen's 15-minute online window, so a phone that
	// leaves Wi-Fi while asleep and rejoins for its next background sync
	// does not alert. An association list that answers without the client
	// makes it offline at once, so the hold is the whole silence.
	ClientOfflineDefaultHold = 30 * 60
)

// The port conditions (Phase 29, D35). Each targets one switch device and
// judges every port it reports; a rule's value counts what is wrong now and
// its evidence reason names the ports. All three are built on what the polls
// already store: the Phase 28b link, speed and error series and the bridge
// forwarding table the topology keeps. None reads a router.
//
// PortFlapping counts the link changes observed between consecutive port
// reads, five minutes apart, in the last PortFlapWindow, on the port with the
// most. A link that drops and returns between two reads is not seen, so the
// count is a floor, and a gap in the readings is never bridged. The value is
// that count; the rule fires above a threshold of at least 2, so one drop and
// return (two changes) never fires.
//
// PortDegraded counts the ports whose link is up below the speed expected of
// them (the owner's override, else the highest the port negotiated in the
// last seven days), or whose receive and transmit errors in the last
// PortFlapWindow exceed the rule's threshold. It fires when any port is.
//
// PortGhost counts the MACs the bridge forwarding table holds on a port whose
// link is down, or on a port the owner expects nothing on, in a read at least
// one forwarding-table read cycle after that began (D35: longer than one poll
// window), excluding ports opted out. It fires when any is, for longer than
// the hold, which is at least one port-read window.
const (
	PortFlapping   = "port_flapping"
	PortDegraded   = "port_degraded"
	PortGhost      = "port_ghost"
	PortFlapWindow = time.Hour
	// PortHoldMin is one port-read window (collector.SwitchPortsInterval):
	// a hold shorter than the reads that carry the evidence could not be met.
	PortHoldMin = 5 * 60
	// PortFlapMax and PortErrorsMax bound the thresholds. Twelve five-minute
	// buckets in an hour show at most 12 changes, so a flapping rule above 11
	// could never fire.
	PortFlapMax   = 11
	PortErrorsMax = 1_000_000_000
)

// WireGuardStale counts a device's WireGuard peers that have an owner-set
// stale threshold and, in the current polled read, a latest handshake older
// than it or none since the peer was configured (Phase 33). A peer without a
// threshold is never counted: an idle peer does not handshake, so no default
// could tell idle from down, and a handshake age is not proof of
// connectivity either way. It fires when any peer is, for longer than the
// hold, which is at least one WireGuard read interval. The threshold is
// zero: each peer's lives on the peer.
const (
	WireGuardStale = "wireguard_stale"
	// WireGuardHoldMin is one WireGuard read interval
	// (collector.WireGuardInterval).
	WireGuardHoldMin = 5 * 60
)

func portCondition(condition string) bool {
	return condition == PortFlapping || condition == PortDegraded || condition == PortGhost
}

// portCountCondition fires on any count above zero; its threshold, if any,
// is applied inside the evidence.
func portCountCondition(condition string) bool {
	return condition == PortDegraded || condition == PortGhost
}

// MaxIncidentDetail bounds the words an incident keeps about what fired it.
const MaxIncidentDetail = 400

// Urgency ranks a rule and every incident it opens (owner decision D23).
// It changes how an incident is drawn and ordered, never the hold, cooldown
// or evidence rules.
const (
	UrgencyCritical = "critical"
	UrgencyWarning  = "warning"
	UrgencyInfo     = "info"
)

// The six categories of D23. A rule's category
// follows from its condition and is never chosen apart from it, so a rule
// cannot be filed where its evidence does not come from.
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
// overlap, transmit power, 802.11r/k/v), not any one client. Client offline
// is client: its subject is the one client a rule follows. The port
// conditions are port: their subject is a switch's ports.
var conditionClasses = map[string]struct{ category, urgency string }{
	"device_offline": {CategoryDevice, UrgencyCritical},
	"wan_latency":    {CategoryInternet, UrgencyWarning},
	"wan_loss":       {CategoryInternet, UrgencyWarning},
	SpeedBelowPlan:   {CategoryInternet, UrgencyWarning},
	MemoryUse:        {CategorySystem, UrgencyWarning},
	CPUUse:           {CategorySystem, UrgencyWarning},
	TemperatureHigh:  {CategorySystem, UrgencyWarning},
	RoamRate:         {CategoryWiFi, UrgencyWarning},
	ClientOffline:    {CategoryClient, UrgencyWarning},
	PortFlapping:     {CategoryPort, UrgencyWarning},
	PortDegraded:     {CategoryPort, UrgencyWarning},
	PortGhost:        {CategoryPort, UrgencyWarning},
	WireGuardStale:   {CategoryDevice, UrgencyWarning},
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
	Name      string `json:"name"`
	Condition string `json:"condition"`
	DeviceID  int64  `json:"device_id"`
	// MAC is the client a client_offline rule follows, lower-case and
	// colon-separated; empty for every other condition.
	MAC             string  `json:"mac,omitempty"`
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
	switch c.Condition {
	case SpeedBelowPlan:
		if c.DeviceID != 0 {
			return errors.New("speed_below_plan is measured from the controller host; device_id must be zero")
		}
		// One completed test is the evidence: it is itself a measurement over
		// seconds, and tests never repeat on their own, so a hold could only
		// be met by a second manual run.
		if c.HoldSeconds != 0 {
			return errors.New("speed_below_plan hold_seconds must be zero; each acknowledged test is evaluated once")
		}
	case ClientOffline:
		if c.DeviceID != 0 {
			return errors.New("client_offline follows a client by its MAC; device_id must be zero")
		}
		if err := ValidClientMAC(c.MAC); err != nil {
			return err
		}
		if c.HoldSeconds < 60 || c.HoldSeconds > 86400 {
			return errors.New("hold_seconds must be between 60 and 86400")
		}
	default:
		if c.DeviceID <= 0 {
			return errors.New("device_id must be positive")
		}
		if c.HoldSeconds < 60 || c.HoldSeconds > 86400 {
			return errors.New("hold_seconds must be between 60 and 86400")
		}
		if portCondition(c.Condition) && c.HoldSeconds < PortHoldMin {
			return fmt.Errorf("a port rule's hold_seconds must be at least %d, one port-read window", PortHoldMin)
		}
		if c.Condition == WireGuardStale && c.HoldSeconds < WireGuardHoldMin {
			return fmt.Errorf("a WireGuard rule's hold_seconds must be at least %d, one WireGuard read interval", WireGuardHoldMin)
		}
	}
	if c.Condition != ClientOffline && c.MAC != "" {
		return errors.New("mac is only for client_offline rules")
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
	case "device_offline", ClientOffline:
		if c.Threshold != 0 {
			return fmt.Errorf("%s threshold must be zero", c.Condition)
		}
	case "wan_latency":
		if c.Threshold <= 0 || c.Threshold > 60000 {
			return errors.New("WAN latency threshold must be greater than zero and at most 60000 ms")
		}
	case "wan_loss":
		if c.Threshold <= 0 || c.Threshold > 100 {
			return errors.New("WAN loss threshold must be greater than zero and at most 100 percent")
		}
	case MemoryUse, CPUUse:
		// A share is at most 100 % and the rule fires above the threshold,
		// so 100 could never fire.
		if c.Threshold <= 0 || c.Threshold >= 100 {
			if c.Condition == CPUUse {
				return errors.New("CPU threshold must be greater than zero and below 100 percent")
			}
			return errors.New("memory threshold must be greater than zero and below 100 percent")
		}
	case TemperatureHigh:
		// A whole degree, above zero and below the top of the valid range,
		// which no reading can exceed.
		if c.Threshold < 1 || c.Threshold >= TemperatureMaxC || c.Threshold != math.Trunc(c.Threshold) {
			return fmt.Errorf("temperature threshold must be a whole number of °C from 1 to %d", TemperatureMaxC-1)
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
	case PortFlapping:
		// Above 2, so one drop and return (two changes) never fires.
		if c.Threshold < 2 || c.Threshold > PortFlapMax || c.Threshold != math.Trunc(c.Threshold) {
			return fmt.Errorf("flapping threshold must be a whole number of link changes from 2 to %d", PortFlapMax)
		}
	case PortDegraded:
		if c.Threshold < 1 || c.Threshold > PortErrorsMax || c.Threshold != math.Trunc(c.Threshold) {
			return fmt.Errorf("degraded-link threshold must be a whole number of errors in an hour from 1 to %d", PortErrorsMax)
		}
	case PortGhost:
		if c.Threshold != 0 {
			return errors.New("port_ghost threshold must be zero")
		}
	case WireGuardStale:
		if c.Threshold != 0 {
			return errors.New("wireguard_stale threshold must be zero; each peer's stale threshold is set on the peer")
		}
	default:
		return errors.New("condition must be device_offline, client_offline, wan_latency, wan_loss, memory_use, cpu_use, temperature_high, roam_rate, speed_below_plan, port_flapping, port_degraded, port_ghost, or wireguard_stale")
	}
	return nil
}

// ErrRandomisedMAC is why a client with a locally administered MAC cannot be
// followed: the device chose the address and may replace it at any time
// (per network, per day, or on every join), so a rule would lose the client
// and then report a departure that never happened.
var ErrRandomisedMAC = errors.New("this client uses a randomised (locally administered) MAC address, which the device can replace at any time, so an offline alert cannot follow it")

// ValidClientMAC accepts the 48-bit unicast, globally unique MAC of one
// client in the controller's stored form: lower-case, colon-separated.
func ValidClientMAC(mac string) error {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 || hw.String() != mac {
		return errors.New("mac must be a 48-bit MAC address written as six lower-case, colon-separated pairs")
	}
	if hw[0]&0x01 != 0 {
		return errors.New("mac must be a client's own (unicast) address, not a group address")
	}
	if hw[0]&0x02 != 0 {
		return ErrRandomisedMAC
	}
	if mac == "00:00:00:00:00:00" {
		return errors.New("mac must be a client's own address, not all zeros")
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
	// ClientName is the stored name of the client a client_offline rule
	// follows, "" when it has none; the API fills it in.
	ClientName string `json:"client_name,omitempty"`
	// TargetIdentity is the identity the rule was saved for (a device's
	// lower-case MAC, a client's MAC, or ControllerHostIdentity), so a caller
	// can tell whether a device ID still names that device. Never encoded.
	TargetIdentity string `json:"-"`
}

func viewOf(r RuleRecord) RuleView {
	view := RuleView{Rule: r.Rule, TargetIdentity: r.TargetIdentity}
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
	// Channels holds each ntfy or Telegram channel's own cooldown clock and
	// below-plan marker. LastNotification and NotifiedSource stay the
	// webhook's alone, as they were before channels, so no channel's sends,
	// requeues or failures move the webhook's or another channel's.
	Channels []RuleChannel `json:"channels,omitempty"`
}

// RuleChannel is one channel's cooldown clock and below-plan marker for a
// rule: the LastNotification and NotifiedSource of that channel alone.
type RuleChannel struct {
	Channel          int64  `json:"channel"`
	LastNotification int64  `json:"last_notification,omitempty"`
	NotifiedSource   string `json:"notified_source,omitempty"`
}

// channelClock is the rule's record for one channel, added when missing.
func (r *RuleRecord) channelClock(channel int64) *RuleChannel {
	for i := range r.Channels {
		if r.Channels[i].Channel == channel {
			return &r.Channels[i]
		}
	}
	r.Channels = append(r.Channels, RuleChannel{Channel: channel})
	return &r.Channels[len(r.Channels)-1]
}

// notified reports whether the outbox's last below-plan firing notice for
// the open incident already rests on source.
func (r *RuleRecord) notified(channel int64, source string) bool {
	if channel == 0 {
		return r.NotifiedSource == source
	}
	for _, c := range r.Channels {
		if c.Channel == channel {
			return c.NotifiedSource == source
		}
	}
	return false
}

// setNotified records the test an outbox's firing notice now carries.
func (r *RuleRecord) setNotified(channel int64, source string) {
	if channel == 0 {
		r.NotifiedSource = source
	} else {
		r.channelClock(channel).NotifiedSource = source
	}
}

// lastNotification is the outbox's cooldown clock.
func (r *RuleRecord) lastNotification(channel int64) int64 {
	if channel == 0 {
		return r.LastNotification
	}
	for _, c := range r.Channels {
		if c.Channel == channel {
			return c.LastNotification
		}
	}
	return 0
}

// notifiedAt starts the outbox's cooldown clock.
func (r *RuleRecord) notifiedAt(channel, now int64) {
	if channel == 0 {
		r.LastNotification = now
	} else {
		r.channelClock(channel).LastNotification = now
	}
}

// clipDetail cuts s to MaxIncidentDetail bytes on a rune boundary.
func clipDetail(s string) string {
	if len(s) <= MaxIncidentDetail {
		return s
	}
	cut := MaxIncidentDetail - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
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
	// Detail is, for a port incident, the evidence's words when it opened:
	// which ports and what each showed. At most MaxIncidentDetail bytes.
	Detail string `json:"detail,omitempty"`
	// Channels is each ntfy or Telegram channel's state for the latest event
	// queued; DeliveryState stays the webhook's. A channel that was off when
	// the event was queued has no entry. Notices carry no copy of it, so the
	// webhook payload is unchanged.
	Channels []ChannelOutcome `json:"channels,omitempty"`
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
// outboxes: the webhook's (Queue) and one per channel. Neither URLs, tokens,
// topics nor chat IDs are stored in plaintext.
type PersistentState struct {
	Rules                 []RuleRecord     `json:"rules"`
	Incidents             []Incident       `json:"incidents"`
	Queue                 []QueuedDelivery `json:"queue"`
	Delivery              Delivery         `json:"delivery"`
	DestinationCiphertext []byte           `json:"destination_ciphertext"`
	EvaluatedAt           *int64           `json:"evaluated_at"`
	NextRuleID            int64            `json:"next_rule_id"`
	NextIncidentID        int64            `json:"next_incident_id"`
	Channels              []Channel        `json:"channels,omitempty"`
	NextChannelID         int64            `json:"next_channel_id,omitempty"`
	// The owner's private-ntfy setting (D24), off by default, and who last
	// changed it. It opens private addresses to ntfy channels alone.
	PrivateNtfyAllowed   bool   `json:"private_ntfy_allowed,omitempty"`
	PrivateNtfyChangedAt int64  `json:"private_ntfy_changed_at,omitempty"`
	PrivateNtfyChangedBy string `json:"private_ntfy_changed_by,omitempty"`
	// The controller's VAPID key pair (RFC 8292) for Web Push, created on
	// first use: the public key as browsers take it, the private key sealed
	// by the keyring under VAPIDContext.
	VAPIDPublicKey  string `json:"vapid_public_key,omitempty"`
	VAPIDCiphertext []byte `json:"vapid_ciphertext,omitempty"`
	// PushRemoved is the newest push subscriptions the controller removed
	// because their push service reported them gone.
	PushRemoved []PushRemoval `json:"push_removed,omitempty"`
}

type Collection struct {
	Counts struct {
		OpenIncidents int `json:"open_incidents"`
	} `json:"counts"`
	Rules       []RuleView      `json:"rules"`
	Incidents   []Incident      `json:"incidents"`
	Delivery    Delivery        `json:"delivery"`
	Channels    []ChannelView   `json:"channels"`
	PrivateNtfy PrivateNtfyView `json:"private_ntfy"`
	Push        PushView        `json:"push"`
	EvaluatedAt *int64          `json:"evaluated_at"`
}

type Repository interface {
	LoadAlertState(context.Context) (PersistentState, error)
	SaveAlertState(context.Context, PersistentState) error
	// SaveAlertStateAudited saves the state and appends the audit record in
	// one transaction: both commit or neither does.
	SaveAlertStateAudited(context.Context, PersistentState, Audit) error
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
	// HoldFrom is when a client_offline rule's client was last seen, or a
	// port_ghost rule's oldest current ghost became one, or a
	// witness it needs first answered again after a failed read if that is
	// later, in Unix seconds. A time after a hold began restarts the hold from
	// it, so a phone that wakes and sleeps again between two evaluations, or a
	// read that fails and recovers between them, is given the whole hold again.
	HoldFrom int64
}

// Source decides the given rules. An evaluation passes every rule; a check
// before a send passes only the notice's rule, and its context says so
// (Partial), so a source that keeps state per rule must not forget the state
// of the rules left out.
type Source func(context.Context, []RuleRecord, time.Time) (map[int64]Evidence, error)

type partialKey struct{}

// Partial reports whether a Source call carries only some of the rules.
func Partial(ctx context.Context) bool {
	partial, _ := ctx.Value(partialKey{}).(bool)
	return partial
}

type Sender func(context.Context, string, string, Notification) error

type Manager struct {
	mu     sync.Mutex
	Store  Repository
	Keys   func() Keeper
	Source Source
	Send   Sender
	// SendChannel delivers to an ntfy, Telegram or push channel.
	SendChannel ChannelSender
	Now         func() time.Time
	// inflight holds the sends in progress, by claim token, so a write that
	// invalidates one can stop it before the write commits.
	inflight map[string]*inflightSend
	// withdrawing holds the sends the write in progress withdrew, so a write
	// that fails to commit can mark them uncertain (save, settle).
	withdrawing []*inflightSend
	// Transitions, when set, is called as an evaluation starts, under the
	// manager's lock, and returns where that evaluation's opened and
	// resolved incidents go once it is saved, or nil for nowhere. Taking it
	// first lets the MQTT publisher refuse transitions that began before
	// publishing was turned on or its broker changed. Neither call may wait
	// or call back in: the publisher only queues what it is given.
	Transitions func() func([]Incident)
	// RuleChanged, when set, is called under the manager's lock after a
	// rule is created, edited, enabled, disabled or deleted and the change
	// is saved, with the device and condition it had before and has after
	// (both, when an edit moved it). It must not wait or call back in.
	RuleChanged func(deviceID int64, condition string)
}

// inflightSend is a claimed notice, or a test, whose request is running
// outside the lock. A write that makes it wrong to send withdraws it: its
// context is cancelled before the write commits, so no request starts
// afterwards. channel is 0 for the webhook. attempted marks a withdrawal that
// counts as a failed attempt (private ntfy servers were blocked while the
// notice may already have reached its private server); uncertain marks one
// whose write then failed, so the notice is still queued though the request
// may have reached its receiver. Any other withdrawal is no attempt.
//
// An ntfy send passes the dispatch gate after resolving its server and before
// connecting: gated and private record that it passed and whether its
// addresses needed the private-ntfy setting. revoked marks a send that had
// not passed the gate when the setting was turned off; the gate then refuses
// it a private server.
type inflightSend struct {
	channel   int64
	kind      string
	ruleID    int64
	speed     *SpeedProvenance
	incident  int64
	test      bool
	cancel    context.CancelFunc
	withdrawn bool
	attempted bool
	uncertain bool
	gated     bool
	private   bool
	revoked   bool
}

func New(repository Repository, source Source, keys func() Keeper) *Manager {
	return &Manager{Store: repository, Source: source, Keys: keys, Send: SendWebhook,
		SendChannel: DefaultChannelTransport().Send, Now: time.Now, inflight: map[string]*inflightSend{}}
}

// withdraw stops the sends in progress that match. The caller holds m.mu and
// commits its write afterwards, through save or settle.
func (m *Manager) withdraw(match func(*inflightSend) bool) {
	for _, send := range m.inflight {
		if !send.withdrawn && match(send) {
			send.withdrawn = true
			send.cancel()
			m.withdrawing = append(m.withdrawing, send)
		}
	}
}

// save commits a write made under m.mu; see settle.
func (m *Manager) save(ctx context.Context, s PersistentState) error {
	return m.settle(m.Store.SaveAlertState(ctx, s))
}

// settle ends a write made under m.mu with its commit's result. When the
// commit failed, every send the write withdrew is uncertain: its request may
// already have reached the receiver while its notice, which the write meant
// to change or remove, is still queued, so the notice keeps its lease rather
// than being due again at once.
func (m *Manager) settle(err error) error {
	if err != nil {
		for _, send := range m.withdrawing {
			send.uncertain = true
		}
	}
	m.withdrawing = nil
	return err
}

// dispatch is the gate an ntfy send passes between resolving its server and
// connecting. It refuses a withdrawn send, and a private server to a send the
// private-ntfy setting was turned off under; otherwise it records whether the
// send needed the setting, which decides whether turning it off withdraws it.
func (m *Manager) dispatch(send *inflightSend) func(bool) bool {
	return func(private bool) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		if send.withdrawn || private && send.revoked {
			return false
		}
		send.gated, send.private = true, private
		return true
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
	return m.settle(fn())
}

func (m *Manager) List(ctx context.Context) (Collection, error) {
	out, _, err := m.list(ctx, true, 100)
	return out, err
}

// ListIncidents is List with its incidents filtered before they are cut to
// limit, newest first: resolved ones only when includeResolved. more says
// further incidents matched.
func (m *Manager) ListIncidents(ctx context.Context, includeResolved bool, limit int) (_ Collection, more bool, _ error) {
	return m.list(ctx, includeResolved, limit)
}

func (m *Manager) list(ctx context.Context, includeResolved bool, limit int) (Collection, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return Collection{}, false, err
	}
	out := Collection{Rules: []RuleView{}, Incidents: []Incident{}, Delivery: s.Delivery, Channels: []ChannelView{},
		PrivateNtfy: privateNtfyView(s), Push: pushView(s), EvaluatedAt: s.EvaluatedAt}
	for _, c := range s.Channels {
		out.Channels = append(out.Channels, channelView(c))
	}
	for _, incident := range s.Incidents {
		if incident.State == "firing" {
			out.Counts.OpenIncidents++
		}
	}
	for _, rule := range s.Rules {
		out.Rules = append(out.Rules, viewOf(rule))
	}
	more := false
	for i := len(s.Incidents) - 1; i >= 0; i-- {
		if !includeResolved && s.Incidents[i].ResolvedAt != nil {
			continue
		}
		if len(out.Incidents) == limit {
			more = true
			break
		}
		out.Incidents = append(out.Incidents, s.Incidents[i])
	}
	return out, more, nil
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
	// A client rule follows the client it was made for: the panel of another
	// client makes another rule.
	if index >= 0 {
		previous := s.Rules[index].Config
		if (previous.Condition == ClientOffline || config.Condition == ClientOffline) &&
			(previous.Condition != config.Condition || previous.MAC != config.MAC) {
			return RuleView{}, fmt.Errorf("%w: a client offline rule keeps its condition and client; remove it and opt the other client in from its panel", ErrConflict)
		}
	}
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
	case config.Condition == ClientOffline:
		// One rule per client: a second would only double every notice.
		for i, r := range s.Rules {
			if i != index && r.Condition == ClientOffline && r.TargetIdentity == config.MAC {
				return RuleView{}, fmt.Errorf("%w: rule %d already follows this client", ErrConflict, r.ID)
			}
		}
		identity = config.MAC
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
		if err := m.save(ctx, s); err != nil {
			return RuleView{}, err
		}
		m.ruleChanged(s.Rules[index].Rule)
		return viewOf(s.Rules[index]), nil
	}
	before := s.Rules[index].Rule
	m.replaceRule(&s, index, id, config, identity)
	if err := m.save(ctx, s); err != nil {
		return RuleView{}, err
	}
	m.ruleChanged(before)
	m.ruleChanged(s.Rules[index].Rule)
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
		if err := m.save(ctx, s); err != nil {
			return RuleView{}, err
		}
		m.ruleChanged(s.Rules[index].Rule)
		return viewOf(s.Rules[index]), nil
	}
	return RuleView{}, ErrNotFound
}

// storedTargetLost reports whether rule index (none for -1) has a device that can no longer be confirmed as the one
// it was saved for.
func storedTargetLost(s PersistentState, index int, resolve TargetResolver) (bool, error) {
	// The controller host and a client's MAC are identities no device
	// removal can take away.
	if index < 0 || s.Rules[index].Condition == SpeedBelowPlan || s.Rules[index].Condition == ClientOffline {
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
		m.cancelRuleDeliveries(s, rule.ID)
	}
}

// replaceRule stores config as rule id at index, starting its evaluation afresh and keeping only its cooldown.
func (m *Manager) replaceRule(s *PersistentState, index int, id int64, config Config, identity string) {
	state := "unknown"
	if !config.Enabled {
		state = "disabled"
	}
	rule := Rule{Config: config, Category: CategoryOf(config.Condition), ID: id, State: state, Reason: "Waiting for the next evaluation"}
	var clocks []RuleChannel
	for _, c := range s.Rules[index].Channels {
		if c.LastNotification != 0 {
			clocks = append(clocks, RuleChannel{Channel: c.Channel, LastNotification: c.LastNotification})
		}
	}
	s.Rules[index] = RuleRecord{Rule: rule, TargetIdentity: identity, LastNotification: s.Rules[index].LastNotification,
		Channels: clocks}
	if !config.Enabled {
		m.cancelRuleDeliveries(s, id)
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
		m.cancelRuleDeliveries(&s, id)
		if err := m.save(ctx, s); err != nil {
			return err
		}
		m.ruleChanged(rule.Rule)
		return nil
	}
	return ErrNotFound
}

// ruleChanged tells RuleChanged about a saved change to rule r; a rule
// slot that was empty (a new rule's "before") is skipped.
func (m *Manager) ruleChanged(r Rule) {
	if m.RuleChanged != nil && r.ID != 0 {
		m.RuleChanged(r.DeviceID, r.Condition)
	}
}

// WithRules runs fn with the stored rules under the manager's lock, so no
// rule is created, changed, enabled, disabled or deleted while fn runs. fn
// must not call back into the manager.
func (m *Manager) WithRules(ctx context.Context, fn func([]RuleRecord) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	return fn(s.Rules)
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
		m.cancelQueued(&s, 0, 0)
		if err := m.save(ctx, s); err != nil {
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
	m.cancelQueued(&s, 0, 0)
	if err := m.save(ctx, s); err != nil {
		return Delivery{}, err
	}
	return s.Delivery, nil
}

// outbox is one notification outbox: the webhook's (channel 0) or an ntfy or
// Telegram channel's. Each is claimed, sent and reconciled on its own, so a
// dead or slow one never holds up another.
type outbox struct {
	channel int64
	kind    string
	queue   *[]QueuedDelivery
	status  *Delivery
}

// outboxes lists the webhook's outbox first, then each channel's.
func (s *PersistentState) outboxes() []outbox {
	boxes := []outbox{{queue: &s.Queue, status: &s.Delivery}}
	for i := range s.Channels {
		c := &s.Channels[i]
		boxes = append(boxes, outbox{channel: c.ID, kind: c.Kind, queue: &c.Queue, status: &c.Status})
	}
	return boxes
}

func (s *PersistentState) outbox(channel int64) (outbox, bool) {
	if channel == 0 {
		return outbox{queue: &s.Queue, status: &s.Delivery}, true
	}
	if c := s.channel(channel); c != nil {
		return outbox{channel: c.ID, kind: c.Kind, queue: &c.Queue, status: &c.Status}, true
	}
	return outbox{}, false
}

// cancelQueued cancels the notices of one outbox: all of them for a zero rule
// ID, otherwise that rule's. Failed attempts that are still queued are
// cancelled too; unrelated completed delivery history is preserved. A
// matching send in progress is withdrawn before the caller commits.
func (m *Manager) cancelQueued(s *PersistentState, channel, ruleID int64) {
	m.withdraw(func(send *inflightSend) bool {
		return send.channel == channel && (ruleID == 0 || send.ruleID == ruleID)
	})
	box, ok := s.outbox(channel)
	if !ok {
		return
	}
	keep := (*box.queue)[:0]
	for _, queued := range *box.queue {
		if ruleID != 0 && queued.Notification.Incident.RuleID != ruleID {
			keep = append(keep, queued)
		} else {
			finish(s, channel, queued, "cancelled", "Pending delivery cancelled by a configuration change; no historical replay was sent")
		}
	}
	*box.queue = keep
}

// cancelRuleDeliveries cancels a rule's notices in every outbox.
func (m *Manager) cancelRuleDeliveries(s *PersistentState, ruleID int64) {
	for _, box := range s.outboxes() {
		m.cancelQueued(s, box.channel, ruleID)
	}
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

// Tick evaluates every rule, then drains each outbox concurrently: the
// webhook's and every channel's run side by side, so a dead or slow channel
// only ever delays its own notices. It waits for its drains only until ctx
// ends, so a sender that ignores cancellation never stops a later tick; its
// notice stays claimed and in flight, so no later drain sends it again or
// gets past it.
func (m *Manager) Tick(ctx context.Context) error {
	channels, err := m.evaluateRules(ctx)
	if err != nil {
		return err
	}
	ids := append([]int64{0}, channels...)
	results := make(chan error, len(ids))
	for _, id := range ids {
		go func() { results <- m.drain(ctx, id) }()
	}
	errs := make([]error, 0, len(ids))
	for range ids {
		select {
		case err := <-results:
			errs = append(errs, err)
		case <-ctx.Done():
			return errors.Join(append(errs, ctx.Err())...)
		}
	}
	return errors.Join(errs...)
}

// drain sends up to two due notices from one outbox. I/O runs without the
// lock, so a rule, plan or delivery write never waits on a network call.
// Each attempt is claimed and recorded first, under the lock; a write that
// makes the notice wrong to send withdraws the claim, cancelling its request,
// before the write commits; and the outcome is reconciled only against the
// claim that produced it. A channel's outcome is recorded under its own
// bounded context even when the tick's has ended, so a send that finished
// late, confirmed perhaps, is never left to be sent again once its lease
// ends. The webhook records its outcome under the tick's context, exactly as
// f876ba4 did, so its retry behaviour is unchanged.
func (m *Manager) drain(ctx context.Context, channel int64) error {
	for sent := 0; sent < 2; sent++ {
		c, ok, err := m.claimDelivery(ctx, channel)
		if err != nil || !ok {
			return err
		}
		sendErr := c.destinationErr
		if sendErr == nil {
			if channel == 0 {
				sendErr = m.Send(c.ctx, c.destination.URL, c.destination.Token, c.delivery.Notification)
			} else {
				sendErr = m.SendChannel(c.ctx, c.target, c.delivery.Notification)
			}
		}
		c.cancel()
		record, cancel := ctx, context.CancelFunc(func() {})
		if channel != 0 {
			record, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		}
		err = m.reconcileDelivery(record, c, sendErr)
		cancel()
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// evaluateRules reads the evidence and persists every rule's transition
// before any notification it queued is sent. It returns the channel IDs.
func (m *Manager) evaluateRules(ctx context.Context) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var sink func([]Incident)
	if m.Transitions != nil {
		sink = m.Transitions()
	}
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return nil, err
	}
	at := m.Now()
	now := at.Unix()
	evidence, err := m.Source(ctx, s.Rules, at)
	if err != nil {
		return nil, err
	}
	// Each rule's channel clocks as found, so a channel notice refused for
	// space gives back the clock and marker its queuing set, and the channel
	// notices as found, so the ones this evaluation queued or refreshed in
	// place (a refresh gives a notice a new event ID but keeps its time) are
	// known by more than their time.
	before := make(map[int64][]RuleChannel, len(s.Rules))
	for _, r := range s.Rules {
		before[r.ID] = append([]RuleChannel(nil), r.Channels...)
	}
	found := make(map[noticeKey]bool)
	for _, c := range s.Channels {
		for _, q := range c.Queue {
			found[noticeKey{c.ID, q.Notification.EventID}] = true
		}
	}
	was := make(map[int64]string, len(s.Incidents))
	for _, incident := range s.Incidents {
		was[incident.ID] = incident.State
	}
	for i := range s.Rules {
		evaluate(&s, &s.Rules[i], evidence[s.Rules[i].ID], now)
	}
	s.EvaluatedAt = &now
	m.prune(&s)
	m.fitChannelNotices(&s, before, found)
	// A below-plan notice being sent that this evaluation no longer backs
	// (the rule recovered, went unknown or moved on to another test) is
	// withdrawn before the transition commits, in every outbox.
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
	channels := make([]int64, 0, len(s.Channels))
	for _, c := range s.Channels {
		channels = append(channels, c.ID)
	}
	if err := m.save(ctx, s); err != nil {
		return channels, err
	}
	if sink != nil {
		var changed []Incident
		for _, incident := range s.Incidents {
			if state, ok := was[incident.ID]; !ok || state != incident.State {
				incident.Channels = nil
				changed = append(changed, incident)
			}
		}
		if len(changed) > 0 {
			sink(changed)
		}
	}
	return channels, nil
}

type deliveryClaim struct {
	channel        int64
	kind           string
	delivery       QueuedDelivery
	destination    destination
	target         ChannelTarget
	destinationErr error
	token          string
	ctx            context.Context
	cancel         context.CancelFunc
	// revision is the channel's sealed destination as claimed: a push
	// service's "gone" applies to the stored subscription only while it is
	// still this one.
	revision []byte
}

// claimDelivery takes the notice at the head of one outbox when it is due,
// after dropping any that expired, were disabled or no longer rest on current
// evidence, and records the claim before the network call. The stable
// event_id and an unchanged payload let receivers deduplicate a resend. An
// outbox with a send still running in this process claims nothing, whatever
// is at its head now, so its sends never overlap; one left claimed by a
// controller that stopped mid-send is claimed again once its lease
// (NextAttempt) ends, without counting the unfinished attempt. Every outbox
// follows the same rules: three attempts, 30 minutes, the same lease.
func (m *Manager) claimDelivery(ctx context.Context, channel int64) (deliveryClaim, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, send := range m.inflight {
		if !send.test && send.channel == channel {
			return deliveryClaim{}, false, nil
		}
	}
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return deliveryClaim{}, false, err
	}
	box, ok := s.outbox(channel)
	if !ok {
		return deliveryClaim{}, false, nil
	}
	at := m.Now()
	now := at.Unix()
	// Notices dropped on the way to a due one are saved together, once, so
	// clearing a backlog never holds the lock for one write per notice. They
	// are saved before an evidence read error is returned too, under their own
	// bounded context, so a tick whose deadline ended the read still commits
	// them, as f876ba4 did by saving each drop at once.
	dropped := false
	idle := func() (deliveryClaim, bool, error) {
		if !dropped {
			return deliveryClaim{}, false, nil
		}
		flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return deliveryClaim{}, false, m.Store.SaveAlertState(flush, s)
	}
	for len(*box.queue) > 0 {
		q := (*box.queue)[0]
		if q.NextAttempt > now {
			return idle()
		}
		q.Claim = ""
		if !box.status.Enabled || q.ExpiresAt < now || q.Attempts >= 3 {
			finish(&s, channel, q, "failed", "Delivery expired or was disabled; no historical replay was sent")
			*box.queue = (*box.queue)[1:]
			dropped = true
			continue
		}
		current, verified, err := m.speedNoticeCurrent(ctx, s, q, at)
		if err != nil {
			_, _, saveErr := idle()
			return deliveryClaim{}, false, errors.Join(err, saveErr)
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
			finish(&s, channel, q, "cancelled", "The speed test behind this incident is no longer current evidence; nothing was sent")
			*box.queue = (*box.queue)[1:]
			dropped = true
			continue
		}
		token, err := claimToken()
		if err != nil {
			return deliveryClaim{}, false, err
		}
		q.Claim, q.ClaimedAt, q.NextAttempt = token, now, now+300
		(*box.queue)[0] = q
		box.status.LastAttemptAt = &now
		if err := m.Store.SaveAlertState(ctx, s); err != nil {
			return deliveryClaim{}, false, err
		}
		claim := deliveryClaim{channel: channel, kind: box.kind, delivery: q, token: token}
		if channel == 0 {
			claim.destination, claim.destinationErr = m.destination(s)
		} else {
			var d channelSecret
			d, claim.destinationErr = m.channelSecret(*s.channel(channel))
			claim.revision = s.channel(channel).Ciphertext
			claim.target = targetOf(box.kind, d, s.PrivateNtfyAllowed)
			if claim.destinationErr == nil {
				claim.destinationErr = m.withPushKey(s, &claim.target)
			}
		}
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
				finish(&s, channel, q, "cancelled", "The speed test behind this incident is no longer current evidence; nothing was sent")
				*box.queue = (*box.queue)[1:]
				dropped = true
				continue
			}
			timeout = min(timeout, time.UnixMilli(q.Speed.ValidUntilMS+1).Sub(at))
		}
		claim.ctx, claim.cancel = context.WithTimeout(ctx, timeout)
		if m.inflight == nil {
			m.inflight = map[string]*inflightSend{}
		}
		send := &inflightSend{channel: channel, kind: box.kind, ruleID: q.Notification.Incident.RuleID,
			speed: q.Speed, incident: q.Notification.Incident.ID, cancel: claim.cancel}
		m.inflight[token] = send
		if channel != 0 {
			claim.target.Dispatch = m.dispatch(send)
		}
		return claim, true, nil
	}
	return idle()
}

func claimToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate delivery claim: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// webhookFailure is the webhook's last error. Error text from its transport
// is untrusted and often includes URLs, so none of it is kept.
const webhookFailure = "Webhook delivery failed. Check the public HTTPS endpoint, TLS certificate, authentication and response status."

// channelFailure is a channel's last error: the sender's own text when it is
// a DeliveryError, which holds no secret, otherwise a fixed sentence. It is
// cut to the 512 bytes a stored last error may hold, on a character
// boundary, so no answer can make the outcome impossible to save.
func channelFailure(kind string, err error) string {
	if delivery, ok := errors.AsType[DeliveryError](err); ok {
		return truncateUTF8(string(delivery), 512)
	}
	switch kind {
	case ChannelTelegram:
		return "Telegram delivery failed. Check the bot token, the chat ID and the controller keyring."
	case ChannelPush:
		return "Push delivery failed. Check the controller keyring, or turn push off and on again in that browser."
	}
	return "ntfy delivery failed. Check the server URL, the topic, the access token and the controller keyring."
}

// restrictedFailure is the last error of an ntfy notice withdrawn because
// private ntfy servers were blocked while it was being sent.
const restrictedFailure = "The send was stopped because private ntfy servers were blocked while it was in progress. It counts as a failed attempt; the next attempt applies the new setting."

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
	attempted := withdrawn && send.attempted
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return err
	}
	box, ok := s.outbox(c.channel)
	if !ok {
		// The channel was deleted during the send, with its notices.
		return nil
	}
	now := m.Now().Unix()
	index := -1
	for i, q := range *box.queue {
		if q.Notification.EventID == c.delivery.Notification.EventID && q.Claim == c.token {
			index = i
			break
		}
	}
	switch {
	case c.kind == ChannelPush && errors.Is(sendErr, ErrPushGone) && bytes.Equal(s.channel(c.channel).Ciphertext, c.revision):
		// The push service says the subscription no longer exists. Retrying
		// cannot help, so the subscription is removed with its queue, and the
		// removal is kept for the Delivery tab. It applies while the stored
		// destination is still the one this send used, even when a write
		// withdrew this send for another reason (its incident was pruned, its
		// evidence moved on): a browser that subscribed again is kept.
		m.dropGonePush(&s, c.channel, now)
	case sendErr != nil && withdrawn && !attempted:
		// A write withdrew it before it was delivered: not an attempt. A
		// notice the write left queued is checked again at the next claim,
		// at once. For a channel whose write failed to commit, the request
		// may have reached the receiver, so the notice keeps its lease; the
		// webhook's is due at once whatever the write did, as in f876ba4.
		if index >= 0 {
			(*box.queue)[index].Claim = ""
			if !send.uncertain || c.channel == 0 {
				(*box.queue)[index].NextAttempt = now
			}
		}
	case sendErr != nil:
		// A failure, or a withdrawal that may have followed a delivery: it
		// counts and keeps the claim's lease, so a server that took the
		// notice is not sent it again at once.
		box.status.LastError = webhookFailure
		if attempted {
			box.status.LastError = restrictedFailure
		} else if c.channel != 0 {
			box.status.LastError = channelFailure(c.kind, sendErr)
		}
		if index >= 0 {
			q := &(*box.queue)[index]
			q.Claim = ""
			q.Attempts++
			finish(&s, c.channel, *q, "failed", box.status.LastError)
			if q.Attempts >= 3 {
				*box.queue = append((*box.queue)[:index], (*box.queue)[index+1:]...)
			}
		}
	default:
		// The receiver accepted it, even when a write withdrew it as the
		// response arrived. A newer notice queued for the same incident and
		// event keeps its own state.
		box.status.LastSuccessAt = &now
		box.status.LastError = ""
		if index >= 0 {
			*box.queue = append((*box.queue)[:index], (*box.queue)[index+1:]...)
		}
		if !queuedFor(*box.queue, c.delivery.Notification) {
			finish(&s, c.channel, c.delivery, "sent", "")
		}
	}
	// Through m.save, so sends this write withdrew (a gone subscription's
	// other notices) are settled with its commit.
	return m.save(ctx, s)
}

func queuedFor(queue []QueuedDelivery, n Notification) bool {
	for _, q := range queue {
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
	percentOnly := r.Condition == "wan_loss" || r.Condition == MemoryUse || r.Condition == CPUUse
	offline := r.Condition == "device_offline" || r.Condition == ClientOffline
	counted := r.Condition == SpeedBelowPlan || r.Condition == RoamRate || portCondition(r.Condition) || r.Condition == WireGuardStale
	if offline && e.Value != 0 && e.Value != 1 || (percentOnly || counted) && (e.Value < 0 || percentOnly && e.Value > 100) ||
		r.Condition == TemperatureHigh && (e.Value < TemperatureMinC || e.Value > TemperatureMaxC) {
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
	// A client rule's evidence says in words who saw the client and when, or
	// which devices that last saw it are reachable, and a port rule's names
	// the ports and what each shows; that is its reason in every known state
	// but the wait for a newer observation.
	if (r.Condition == ClientOffline || portCondition(r.Condition) || r.Condition == WireGuardStale) && e.Reason != "" {
		defer func() {
			if r.State != "unknown" {
				r.Reason = e.Reason
			}
		}()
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
	case "device_offline", ClientOffline:
		breached = e.Value == 1
	case SpeedBelowPlan:
		breached = e.Value < r.Threshold
	case PortDegraded, PortGhost, WireGuardStale:
		breached = e.Value >= 1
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
			for c := range r.Channels {
				r.Channels[c].NotifiedSource = ""
			}
		}
		return
	}
	if r.IncidentID != 0 {
		r.LastEvidence, r.LastSequence = max(r.LastEvidence, e.ObservedAt), max(r.LastSequence, e.Sequence)
		r.State, r.Reason = "firing", "Condition remains past the threshold"
		if r.Condition == SpeedBelowPlan {
			r.Reason = speedReason(e, r.Threshold, true)
		}
		if r.Condition == SpeedBelowPlan && !notifiedEverywhere(s, r, e.Source) {
			refreshSpeedNotice(s, r, e, now)
		}
		return
	}
	if !continuous || r.PendingSince == 0 || e.ObservedAt-r.LastEvidence > gap || e.ObservedAt < r.LastEvidence {
		r.PendingSince = e.ObservedAt
	}
	if (r.Condition == ClientOffline || r.Condition == PortGhost) && e.HoldFrom > r.PendingSince {
		r.PendingSince = min(e.HoldFrom, e.ObservedAt)
		// A ghost that became one only after the last read seen past the
		// threshold was first confirmed by this read: its hold starts here,
		// never backdated to when it could have qualified between reads.
		if r.Condition == PortGhost && e.HoldFrom > r.LastEvidence {
			r.PendingSince = e.ObservedAt
		}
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
	if portCondition(r.Condition) || r.Condition == WireGuardStale {
		incident.Detail = clipDetail(e.Reason)
	}
	queueFiring(s, r, &incident, e, now)
	if r.Condition == SpeedBelowPlan {
		for _, box := range s.outboxes() {
			r.setNotified(box.channel, e.Source)
		}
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

// queueFiring queues a new incident's firing notice in every outbox that
// takes it. Each outbox has its own cooldown clock: the webhook's
// (LastNotification) gates and starts on the webhook alone, exactly as before
// channels existed, and each channel's on that channel alone. A clock starts
// only when its outbox queued a notice. A below-plan notice's event ID names
// the test, so a notice about another test is never deduplicated against
// this one.
func queueFiring(s *PersistentState, r *RuleRecord, incident *Incident, e Evidence, now int64) {
	incident.Channels = nil
	for _, box := range s.outboxes() {
		if clock := r.lastNotification(box.channel); clock != 0 && now-clock < r.CooldownSeconds {
			if box.channel == 0 {
				incident.DeliveryState = "cooldown"
			} else if box.status.Enabled {
				setOutcome(incident, box.channel, "cooldown")
			}
			continue
		}
		queued := false
		if r.Condition == SpeedBelowPlan {
			queued = enqueueSpeed(s, box, incident, e, now)
		} else {
			enqueue(box, incident, "firing", now)
			queued = outcomeOf(*incident, box.channel) == "pending"
		}
		if queued {
			r.notifiedAt(box.channel, now)
		}
	}
}

// notifiedEverywhere reports whether every outbox's below-plan marker for the
// open incident already names source, so no outbox has a confirming test
// left to act on.
func notifiedEverywhere(s *PersistentState, r *RuleRecord, source string) bool {
	for _, box := range s.outboxes() {
		if !r.notified(box.channel, source) {
			return false
		}
	}
	return true
}

// enqueueSpeed queues a below-plan firing notice resting on e in one outbox.
func enqueueSpeed(s *PersistentState, box outbox, incident *Incident, e Evidence, now int64) bool {
	enqueue(box, incident, "firing", now)
	if outcomeOf(*incident, box.channel) != "pending" {
		return false
	}
	q := &(*box.queue)[len(*box.queue)-1]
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
// notice onto a newer test that confirms the breach, in each outbox on its
// own. A queued notice never claimed takes the new result, provenance and
// event ID. One already claimed may have reached the receiver, so it is never
// changed: it is cancelled and a new notice queued for the new test, as one
// that was cancelled or failed is, once per confirming test. A notice already
// sent, or held back by cooldown or by missing delivery configuration, is
// left alone. Each outbox's marker records the test it acted on and only its
// own, so an outbox that could not act yet (a full queue) acts on the same
// test later, whatever the others did; the webhook's marker and clock move
// exactly as they did before channels existed.
func refreshSpeedNotice(s *PersistentState, r *RuleRecord, e Evidence, now int64) {
	for i := range s.Incidents {
		incident := &s.Incidents[i]
		if incident.ID != r.IncidentID {
			continue
		}
		for _, box := range s.outboxes() {
			if r.notified(box.channel, e.Source) {
				continue
			}
			moved := false
			for j := range *box.queue {
				q := &(*box.queue)[j]
				if q.Notification.Incident.ID != incident.ID || q.Notification.Event != "firing" {
					continue
				}
				if q.ClaimedAt == 0 {
					incident.Value, q.Notification.Incident.Value = &e.Value, &e.Value
					q.Notification.EventID = speedEventID(incident.ID, e.Sequence)
					q.Speed = speedProvenance(e)
					r.setNotified(box.channel, e.Source)
					moved = true
					break
				}
				finish(s, box.channel, *q, "cancelled", "A newer speed test confirmed the incident; its result is notified instead")
				*box.queue = append((*box.queue)[:j], (*box.queue)[j+1:]...)
				break
			}
			if state := outcomeOf(*incident, box.channel); moved || state != "failed" && state != "cancelled" {
				continue
			}
			incident.Value = &e.Value
			if enqueueSpeed(s, box, incident, e, now) {
				r.setNotified(box.channel, e.Source)
				r.notifiedAt(box.channel, now)
			}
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
		evidence, err := m.Source(context.WithValue(ctx, partialKey{}, true), []RuleRecord{r}, at)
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

// queue queues a new event of incident in every outbox. The incident's
// channel states start afresh: they describe its latest event, as its
// webhook DeliveryState does.
func queue(s *PersistentState, incident *Incident, event string, now int64) {
	incident.Channels = nil
	for _, box := range s.outboxes() {
		enqueue(box, incident, event, now)
	}
}

// enqueue queues one event in one outbox and records its state on incident.
// The notice carries the incident without its channel states.
func enqueue(box outbox, incident *Incident, event string, now int64) {
	if box.channel == 0 {
		if !box.status.Enabled || !box.status.Configured {
			incident.DeliveryState = "not_configured"
			return
		}
		if len(*box.queue) >= 100 {
			incident.DeliveryState, incident.DeliveryError = "failed", "Notification queue is full"
			return
		}
		incident.DeliveryState, incident.DeliveryError = "pending", ""
	} else {
		if !box.status.Enabled {
			setOutcome(incident, box.channel, "")
			return
		}
		if len(*box.queue) >= ChannelQueueLimit {
			setOutcome(incident, box.channel, "failed")
			return
		}
		setOutcome(incident, box.channel, "pending")
	}
	notice := *incident
	notice.Channels = nil
	*box.queue = append(*box.queue, QueuedDelivery{Notification: Notification{
		EventID: fmt.Sprintf("oonfeewrt-alert-%d-%s", incident.ID, event), Event: event, At: now, Incident: notice,
	}, NextAttempt: now, ExpiresAt: now + 1800})
}

// outcomeOf is the state of incident's latest event in one outbox, "" for a
// channel that did not take it.
func outcomeOf(incident Incident, channel int64) string {
	if channel == 0 {
		return incident.DeliveryState
	}
	for _, o := range incident.Channels {
		if o.Channel == channel {
			return o.State
		}
	}
	return ""
}

// setOutcome records a channel's state on incident; "" removes it.
func setOutcome(incident *Incident, channel int64, state string) {
	for i, o := range incident.Channels {
		if o.Channel == channel {
			if state == "" {
				incident.Channels = append(incident.Channels[:i], incident.Channels[i+1:]...)
			} else {
				incident.Channels[i].State = state
			}
			return
		}
	}
	if state != "" {
		incident.Channels = append(incident.Channels, ChannelOutcome{Channel: channel, State: state})
	}
}

// finish records a notice's final state on the incident it reports, while
// that incident is still in the event the notice was for.
func finish(s *PersistentState, channel int64, q QueuedDelivery, state, detail string) {
	if channel == 0 {
		finishDelivery(s, q, state, detail)
		return
	}
	for i := range s.Incidents {
		if s.Incidents[i].ID == q.Notification.Incident.ID && s.Incidents[i].State == q.Notification.Event {
			setOutcome(&s.Incidents[i], channel, state)
		}
	}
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

// channelStateFull is a channel's last error when its newest notices were
// refused to keep the alert state within its save limit.
const channelStateFull = "Alert storage is full, so the newest notices for this channel were not queued. The webhook and the incidents were kept."

// ClaimReserve is the room each outbox keeps free after an evaluation, while
// channels exist, for the claims and outcomes of the sends until the next:
// a claim token with its times and lease, a last attempt and success, a last
// error at its 512-byte cap with every byte escaped as JSON may escape it,
// and the outcome a finished notice writes back onto each incident its queue
// holds. Claims and outcomes replace earlier ones, so this does not add up
// from tick to tick.
const ClaimReserve = 512 + 6*512 + ChannelQueueLimit*48

// fitChannelNotices keeps an evaluation's save, while channels exist, within
// MaxSavedStateBytes less ClaimReserve for the webhook and for each channel,
// so the claims and outcomes that follow still save. Channel material goes
// first and alone, until the state fits or none is left: channel notices,
// newest first from the longest channel queue (channelToShed), refused as a
// full outbox refuses them, each one the evaluation
// queued or refreshed (absent from found) taking back the cooldown clock and
// below-plan marker its queuing set on its rule (before holds them as the
// evaluation found them); then channel outcomes on incidents, oldest incident
// first; then channel last errors, cut to channelStateFull and at last
// cleared. The webhook's queue and state, the incidents and the rules' own
// fields are never touched, so the channels can never take from a transition
// or a webhook delivery more than they held before it: their configuration
// and their rules' clocks.
func (m *Manager) fitChannelNotices(s *PersistentState, before map[int64][]RuleChannel, found map[noticeKey]bool) {
	if len(s.Channels) == 0 {
		return
	}
	limit := MaxSavedStateBytes - ClaimReserve*(len(s.Channels)+1)
	for {
		raw, err := json.Marshal(s)
		if err != nil || len(raw) <= limit || !m.shedChannelBytes(s, before, found, len(raw)-limit) {
			return
		}
	}
}

// noticeKey names a queued channel notice: its channel and event ID.
type noticeKey struct {
	channel int64
	eventID string
}

// shedChannelBytes removes channel material, in fitChannelNotices's order,
// until about over encoded bytes are gone. It reports false when there was
// none left to remove.
func (m *Manager) shedChannelBytes(s *PersistentState, before map[int64][]RuleChannel, found map[noticeKey]bool, over int) bool {
	shed := false
	for over > 0 {
		next := channelToShed(s)
		if next < 0 {
			break
		}
		c := &s.Channels[next]
		q := c.Queue[len(c.Queue)-1]
		encoded, _ := json.Marshal(q)
		over -= len(encoded)
		c.Queue = c.Queue[:len(c.Queue)-1]
		// A send of it in progress is stopped: the notice is recorded as
		// failed for space, so it must not then be delivered.
		if q.Claim != "" {
			m.withdraw(func(send *inflightSend) bool { return m.inflight[q.Claim] == send })
		}
		finish(s, c.ID, q, "failed", "")
		if !found[noticeKey{c.ID, q.Notification.EventID}] {
			restoreRuleChannel(s, before, q.Notification.Incident.RuleID, c.ID)
		}
		c.Status.LastError = channelStateFull
		shed = true
	}
	for i := 0; i < len(s.Incidents) && over > 0; i++ {
		if outcomes := s.Incidents[i].Channels; len(outcomes) > 0 {
			encoded, _ := json.Marshal(outcomes)
			over -= len(encoded)
			s.Incidents[i].Channels = nil
			shed = true
		}
	}
	for _, keep := range []string{channelStateFull, ""} {
		for i := 0; i < len(s.Channels) && over > 0; i++ {
			if c := &s.Channels[i]; len(c.Status.LastError) > len(keep) {
				over -= len(c.Status.LastError) - len(keep)
				c.Status.LastError = keep
				shed = true
			}
		}
	}
	return shed
}

// restoreRuleChannel puts a rule's record for one channel back as before
// holds it, removing it when it had none.
func restoreRuleChannel(s *PersistentState, before map[int64][]RuleChannel, ruleID, channel int64) {
	for i := range s.Rules {
		r := &s.Rules[i]
		if r.ID != ruleID {
			continue
		}
		var kept []RuleChannel
		for _, c := range r.Channels {
			if c.Channel != channel {
				kept = append(kept, c)
			}
		}
		for _, c := range before[ruleID] {
			if c.Channel == channel {
				kept = append(kept, c)
			}
		}
		r.Channels = kept
	}
}

// channelToShed is the index of the channel to refuse a notice from next, or
// -1 when no channel has one: the one holding the most waiting notices, so a
// dead channel's backlog goes before a healthy channel's only notice whatever
// order the channels were added in; among equals, one whose oldest notice
// has already failed, then the one whose last notice is the newest. Its
// last notice is the one refused.
func channelToShed(s *PersistentState) int {
	next, most, failing, at := -1, 0, false, int64(0)
	for i, c := range s.Channels {
		n := len(c.Queue)
		if n == 0 {
			continue
		}
		last, fails := c.Queue[n-1].Notification.At, c.Queue[0].Attempts > 0
		if next < 0 || n > most || n == most && (fails && !failing || fails == failing && last >= at) {
			next, most, failing, at = i, n, fails, last
		}
	}
	return next
}

const restoreReason = "Waiting for fresh evaluation after controller restore; existing incidents remain open"

// PauseForRestore is the rewrite a portable restore applies to the restored
// state: the webhook and every channel off, every outbox cancelled without
// replay, every browser push subscription removed (a browser removed after
// the backup was made must not become reachable again; each browser turns
// push on afresh), private ntfy servers blocked again (the owner of the
// restored controller opts in afresh, with its own audit record), and every
// rule back to awaiting fresh evidence. Open incidents stay open.
func PauseForRestore(s *PersistentState) {
	s.Delivery.Enabled, s.EvaluatedAt = false, nil
	s.PrivateNtfyAllowed, s.PrivateNtfyChangedAt, s.PrivateNtfyChangedBy = false, 0, ""
	for _, queued := range s.Queue {
		for i := range s.Incidents {
			if s.Incidents[i].ID == queued.Notification.Incident.ID {
				s.Incidents[i].DeliveryState = "cancelled"
				s.Incidents[i].DeliveryError = "Pending delivery cancelled by controller restore; no historical replay was sent"
			}
		}
	}
	s.Queue = nil
	for c := range s.Channels {
		channel := &s.Channels[c]
		channel.Status.Enabled = false
		for _, queued := range channel.Queue {
			for i := range s.Incidents {
				if s.Incidents[i].ID == queued.Notification.Incident.ID {
					setOutcome(&s.Incidents[i], channel.ID, "cancelled")
				}
			}
		}
		channel.Queue = nil
	}
	for c := len(s.Channels) - 1; c >= 0; c-- {
		if s.Channels[c].Kind == ChannelPush {
			dropChannel(s, s.Channels[c].ID)
		}
	}
	s.PushRemoved = nil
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

// MaxIncidents is how many incidents the stored state keeps.
const MaxIncidents = 500

// channelIncidentsFull is a channel's last error after prune dropped its
// notices so the incident history could stay within MaxIncidents.
const channelIncidentsFull = "The controller keeps 500 incidents, so this channel's waiting notices for the oldest closed incidents were dropped. The webhook and open incidents were kept."

// prune keeps at most MaxIncidents incidents, dropping the oldest that
// nothing still needs. An open incident or one the webhook still has a
// notice for is never dropped; together those are at most MaxRules plus the
// webhook's 100 notices, far below the bound. Eight browsers and four
// channels can between them hold notices for more incidents than the bound
// leaves, which would make every evaluation unsaveable and stop every
// outbox, the webhook's too. So when too few incidents are free, the oldest
// incidents only channel notices hold give up those notices (and any send of
// them in progress) and are dropped with the rest.
func (m *Manager) prune(s *PersistentState) {
	if len(s.Incidents) <= MaxIncidents {
		return
	}
	kept := make(map[int64]bool)
	for _, r := range s.Rules {
		if r.IncidentID != 0 {
			kept[r.IncidentID] = true
		}
	}
	for _, q := range s.Queue {
		kept[q.Notification.Incident.ID] = true
	}
	held := make(map[int64]bool)
	for _, c := range s.Channels {
		for _, q := range c.Queue {
			held[q.Notification.Incident.ID] = true
		}
	}
	remove := len(s.Incidents) - MaxIncidents
	free := 0
	for _, incident := range s.Incidents {
		if !kept[incident.ID] && !held[incident.ID] {
			free++
		}
	}
	shed := make(map[int64]bool)
	for _, incident := range s.Incidents {
		if free >= remove {
			break
		}
		if !kept[incident.ID] && held[incident.ID] {
			shed[incident.ID] = true
			free++
		}
	}
	if len(shed) > 0 {
		m.withdraw(func(send *inflightSend) bool { return send.channel != 0 && !send.test && shed[send.incident] })
		for i := range s.Channels {
			c := &s.Channels[i]
			before := len(c.Queue)
			keep := c.Queue[:0]
			for _, q := range c.Queue {
				if !shed[q.Notification.Incident.ID] {
					keep = append(keep, q)
				}
			}
			c.Queue = keep
			if len(keep) < before {
				c.Status.LastError = channelIncidentsFull
			}
		}
	}
	keep := s.Incidents[:0]
	for _, incident := range s.Incidents {
		if remove > 0 && !kept[incident.ID] && (!held[incident.ID] || shed[incident.ID]) {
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
