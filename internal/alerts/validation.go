package alerts

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// UpgradeState fills in what state stored before categories and urgency
// existed lacks. Every urgency then was the condition's default, so each
// rule and incident takes its own condition's category and default urgency:
// a recovered incident keeps the class of the condition it recorded even
// when its rule has since moved to another one. A queued notice takes the
// class of the incident it reports.
//
// It also rounds a below-plan threshold stored before thresholds had to be
// whole up to the next whole percentage: the measured share is now a whole
// percentage rounded down, so below 80.5 becomes below 81, which warns on
// every share the old threshold warned on plus those from 80.5 up to 81;
// rounding down would drop some. Only a threshold that was valid before (1
// to 100) is rounded; anything else is left for ValidatePersistentState to
// refuse, so a damaged backup never becomes valid by rounding. A rule whose
// threshold moved and that has no open incident forgets which test it last
// decided on, so the latest test is decided once more against the new
// threshold rather than left pending until another test runs. A below-plan
// notice never claimed takes its value as a whole share, rounded down and
// bounded at speedtest.MaxPlanPercent as the share is now (a firing notice is
// given the freshly verified share again before it is sent); one already
// claimed may have reached its receiver, so it keeps the exact payload a
// resend must repeat.
//
// Otherwise it never changes a value already set, so it is a no-op on
// current state. Stores call it after decoding and before
// ValidatePersistentState, which then requires both classes on every record
// and that they agree, and a whole below-plan threshold.
func UpgradeState(s *PersistentState) {
	for i := range s.Rules {
		r := &s.Rules[i]
		if r.Category == "" {
			r.Category = CategoryOf(r.Condition)
		}
		if r.Urgency == "" {
			r.Urgency = DefaultUrgency(r.Condition)
		}
		if r.Condition == SpeedBelowPlan && r.Threshold >= 1 && r.Threshold <= 100 && r.Threshold != math.Trunc(r.Threshold) {
			r.Threshold = math.Ceil(r.Threshold)
			if r.IncidentID == 0 {
				r.LastEvidence, r.LastSequence, r.PendingSince = 0, 0, 0
			}
		}
	}
	classes := make(map[int64]*Incident, len(s.Incidents))
	for i := range s.Incidents {
		incident := &s.Incidents[i]
		if incident.Category == "" {
			incident.Category = CategoryOf(incident.Condition)
		}
		if incident.Urgency == "" {
			incident.Urgency = DefaultUrgency(incident.Condition)
		}
		classes[incident.ID] = incident
	}
	for i := range s.Queue {
		q := &s.Queue[i]
		notice := &q.Notification.Incident
		category, urgency := CategoryOf(notice.Condition), DefaultUrgency(notice.Condition)
		if source := classes[notice.ID]; source != nil {
			category, urgency = source.Category, source.Urgency
		}
		if notice.Category == "" {
			notice.Category = category
		}
		if notice.Urgency == "" {
			notice.Urgency = urgency
		}
		if notice.Condition == SpeedBelowPlan && q.Claim == "" && q.ClaimedAt == 0 && notice.Value != nil &&
			!math.IsNaN(*notice.Value) && !math.IsInf(*notice.Value, 0) && *notice.Value >= 0 {
			whole := min(math.Floor(*notice.Value), speedtest.MaxPlanPercent)
			notice.Value = &whole
		}
	}
}

// ValidatePersistentState is also used at the imported-backup trust boundary.
// It intentionally permits removed device targets: those remain unknown, not
// silently rebound to the next router that reuses the old inventory ID.
func ValidatePersistentState(s PersistentState) error {
	invalid := errors.New("stored alert state is invalid")
	if len(s.Rules) > MaxRules || len(s.Incidents) > MaxIncidents || len(s.Queue) > 100 || s.NextRuleID < 0 || s.NextIncidentID < 0 || s.NextRuleID == math.MaxInt64 || s.NextIncidentID == math.MaxInt64 {
		return invalid
	}
	if len(s.DestinationCiphertext) > 16384 || s.Delivery.Configured != (len(s.DestinationCiphertext) != 0) || (s.Delivery.Enabled && !s.Delivery.Configured) || len(s.Delivery.Host) > 253 || len(s.Delivery.LastError) > 512 {
		return invalid
	}
	ruleIDs := map[int64]bool{}
	followed := map[string]bool{}
	for _, r := range s.Rules {
		if r.Config.Validate() != nil || r.Category != CategoryOf(r.Condition) || r.ID <= 0 || r.ID > s.NextRuleID || ruleIDs[r.ID] || r.TargetIdentity == "" || len(r.TargetIdentity) > 128 || len(r.Reason) > 512 ||
			(r.Condition == SpeedBelowPlan) != (r.TargetIdentity == ControllerHostIdentity) ||
			r.Condition == ClientOffline && (r.TargetIdentity != r.MAC || followed[r.MAC]) {
			return invalid
		}
		ruleIDs[r.ID] = true
		if r.Condition == ClientOffline {
			followed[r.MAC] = true
		}
		switch r.State {
		case "disabled", "unknown", "pending", "firing", "clear":
		default:
			return invalid
		}
		if r.LastEvidence < 0 || r.LastEvaluation < 0 || r.PendingSince < 0 || r.LastNotification < 0 || r.IncidentID < 0 || (r.Value != nil && (math.IsNaN(*r.Value) || math.IsInf(*r.Value, 0))) {
			return invalid
		}
	}
	incidents := map[int64]Incident{}
	classified := func(incident Incident) bool {
		return incident.Category != "" && incident.Category == CategoryOf(incident.Condition) && validUrgency(incident.Urgency)
	}
	for _, incident := range s.Incidents {
		deviceOK := incident.DeviceID > 0
		if incident.Condition == SpeedBelowPlan || incident.Condition == ClientOffline {
			deviceOK = incident.DeviceID == 0
		}
		if incident.ID <= 0 || incident.ID > s.NextIncidentID || incidents[incident.ID].ID != 0 || incident.RuleID <= 0 || incident.RuleID > s.NextRuleID || !deviceOK || !classified(incident) || len(incident.RuleName) > 320 || len(incident.DeviceName) > 1024 || len(incident.DeliveryError) > 512 || incident.StartedAt <= 0 {
			return invalid
		}
		incidents[incident.ID] = incident
		if incident.State != "firing" && incident.State != "resolved" {
			return invalid
		}
		if incident.State == "resolved" && (incident.ResolvedAt == nil || *incident.ResolvedAt < incident.StartedAt) {
			return invalid
		}
		if incident.State == "firing" && incident.ResolvedAt != nil {
			return invalid
		}
		if incident.Value != nil && (math.IsNaN(*incident.Value) || math.IsInf(*incident.Value, 0)) {
			return invalid
		}
	}
	// A rule cannot be edited while its incident is open, so the open
	// incident is that rule's own, still firing, and still has the rule's
	// class, and a queued notice the class of the incident it reports.
	for _, rule := range s.Rules {
		if rule.IncidentID == 0 {
			continue
		}
		if incident, ok := incidents[rule.IncidentID]; !ok || incident.RuleID != rule.ID || incident.State != "firing" ||
			incident.Category != rule.Category || incident.Urgency != rule.Urgency {
			return invalid
		}
	}
	if !validNotices(s.Queue, incidents) {
		return invalid
	}
	// A grant of private ntfy servers is valid only with the change that made
	// it recorded: an unattributed grant is never trusted, from a backup or
	// anywhere else.
	if otherChannels(s) > MaxChannels || len(s.Channels)-otherChannels(s) > MaxPushSubscriptions ||
		s.NextChannelID < 0 || s.NextChannelID == math.MaxInt64 ||
		s.PrivateNtfyChangedAt < 0 || len(s.PrivateNtfyChangedBy) > 256 ||
		s.PrivateNtfyAllowed && (s.PrivateNtfyChangedAt == 0 || s.PrivateNtfyChangedBy == "") {
		return invalid
	}
	// The VAPID public key is stored exactly when its sealed private key is,
	// is a P-256 point as browsers take it, and exists whenever a push
	// subscription does: every subscription was made against it.
	if (s.VAPIDPublicKey == "") != (len(s.VAPIDCiphertext) == 0) || len(s.VAPIDCiphertext) > 512 ||
		s.VAPIDPublicKey == "" && len(s.Channels) > otherChannels(s) {
		return invalid
	}
	if s.VAPIDPublicKey != "" {
		point, err := base64.RawURLEncoding.DecodeString(s.VAPIDPublicKey)
		if err != nil || len(point) != 65 {
			return invalid
		}
		if _, err := ecdh.P256().NewPublicKey(point); err != nil {
			return invalid
		}
	}
	if len(s.PushRemoved) > maxPushRemoved {
		return invalid
	}
	for _, r := range s.PushRemoved {
		if validChannelName(r.Name) != nil || r.Host == "" || len(r.Host) > 253 || r.At <= 0 {
			return invalid
		}
	}
	channels := map[int64]bool{}
	for _, c := range s.Channels {
		if c.ID <= 0 || c.ID > s.NextChannelID || channels[c.ID] || (c.Kind != ChannelNtfy && c.Kind != ChannelTelegram && c.Kind != ChannelPush) ||
			validChannelName(c.Name) != nil || !c.Status.Configured || len(c.Ciphertext) == 0 || len(c.Ciphertext) > 16384 ||
			c.Status.Host == "" || len(c.Status.Host) > 253 || len(c.Status.LastError) > 512 || len(c.Queue) > ChannelQueueLimit ||
			(c.Kind == ChannelTelegram && c.Status.Host != TelegramHost) || !validNotices(c.Queue, incidents) ||
			(c.Kind == ChannelPush) != (c.EndpointID != "") || c.EndpointID != "" && !pushEndpointIDPattern.MatchString(c.EndpointID) {
			return invalid
		}
		channels[c.ID] = true
	}
	// A rule's per-channel clocks name existing channels, once each.
	for _, r := range s.Rules {
		seen := map[int64]bool{}
		for _, c := range r.Channels {
			if !channels[c.Channel] || seen[c.Channel] || c.LastNotification < 0 || len(c.NotifiedSource) > 64 {
				return invalid
			}
			seen[c.Channel] = true
		}
	}
	for _, incident := range s.Incidents {
		seen := map[int64]bool{}
		for _, o := range incident.Channels {
			if !channels[o.Channel] || seen[o.Channel] {
				return invalid
			}
			seen[o.Channel] = true
			switch o.State {
			case "pending", "sent", "failed", "cancelled", "cooldown":
			default:
				return invalid
			}
		}
	}
	return nil
}

// validNotices checks one outbox's notices against the incidents they report.
func validNotices(queue []QueuedDelivery, incidents map[int64]Incident) bool {
	classified := func(incident Incident) bool {
		return incident.Category != "" && incident.Category == CategoryOf(incident.Condition) && validUrgency(incident.Urgency)
	}
	for _, q := range queue {
		n := q.Notification
		incident, ok := incidents[n.Incident.ID]
		if !ok || !classified(n.Incident) || n.Incident.Category != incident.Category || n.Incident.Urgency != incident.Urgency || (n.Event != "firing" && n.Event != "resolved") || q.Attempts < 0 || q.Attempts > 3 || q.NextAttempt < 0 || q.ExpiresAt < n.At || n.At <= 0 ||
			len(q.Claim) > 64 || q.ClaimedAt < 0 || (q.Claim != "" && q.ClaimedAt == 0) || len(n.Incident.Channels) != 0 {
			return false
		}
		// A below-plan firing notice names the test it rests on, in its event
		// ID and its provenance; every other notice has neither.
		if n.Event == "firing" && n.Incident.Condition == SpeedBelowPlan {
			if q.Speed == nil || q.Speed.JobID == "" || len(q.Speed.JobID) > 64 || q.Speed.Sequence <= 0 ||
				q.Speed.ValidUntilMS <= 0 || n.EventID != speedEventID(n.Incident.ID, q.Speed.Sequence) {
				return false
			}
		} else if q.Speed != nil || n.EventID != fmt.Sprintf("oonfeewrt-alert-%d-%s", n.Incident.ID, n.Event) {
			return false
		}
	}
	return true
}

// ValidateDestination authenticates the contents after Keeper.Unseal without
// returning any secret string to recovery reports, handlers or logs.
func ValidateDestination(plain []byte, host string) error {
	var d destination
	if json.Unmarshal(plain, &d) != nil {
		return errors.New("stored webhook destination is invalid")
	}
	u, err := ValidateWebhookURL(d.URL)
	if err != nil || u.Hostname() != host || len(d.Token) > 4096 || strings.ContainsAny(d.Token, "\r\n\x00") {
		return errors.New("stored webhook destination is invalid")
	}
	return nil
}
