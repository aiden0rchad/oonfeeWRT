package alerts

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// UpgradeState fills in what state stored before categories and urgency
// existed lacks. Every urgency then was the condition's default, so each
// rule and incident takes its own condition's category and default urgency:
// a recovered incident keeps the class of the condition it recorded even
// when its rule has since moved to another one. A queued notice takes the
// class of the incident it reports. It never changes a value already set, so
// it is a no-op on current state. Stores call it after decoding and before
// ValidatePersistentState, which then requires both on every record and
// that they agree.
func UpgradeState(s *PersistentState) {
	for i := range s.Rules {
		r := &s.Rules[i]
		if r.Category == "" {
			r.Category = CategoryOf(r.Condition)
		}
		if r.Urgency == "" {
			r.Urgency = DefaultUrgency(r.Condition)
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
		notice := &s.Queue[i].Notification.Incident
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
	}
}

// ValidatePersistentState is also used at the imported-backup trust boundary.
// It intentionally permits removed device targets: those remain unknown, not
// silently rebound to the next router that reuses the old inventory ID.
func ValidatePersistentState(s PersistentState) error {
	invalid := errors.New("stored alert state is invalid")
	if len(s.Rules) > MaxRules || len(s.Incidents) > 500 || len(s.Queue) > 100 || s.NextRuleID < 0 || s.NextIncidentID < 0 || s.NextRuleID == math.MaxInt64 || s.NextIncidentID == math.MaxInt64 {
		return invalid
	}
	if len(s.DestinationCiphertext) > 16384 || s.Delivery.Configured != (len(s.DestinationCiphertext) != 0) || (s.Delivery.Enabled && !s.Delivery.Configured) || len(s.Delivery.Host) > 253 || len(s.Delivery.LastError) > 512 {
		return invalid
	}
	ruleIDs := map[int64]bool{}
	for _, r := range s.Rules {
		if r.Config.Validate() != nil || r.Category != CategoryOf(r.Condition) || r.ID <= 0 || r.ID > s.NextRuleID || ruleIDs[r.ID] || r.TargetIdentity == "" || len(r.TargetIdentity) > 128 || len(r.Reason) > 512 ||
			(r.Condition == SpeedBelowPlan) != (r.TargetIdentity == ControllerHostIdentity) {
			return invalid
		}
		ruleIDs[r.ID] = true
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
		if incident.Condition == SpeedBelowPlan {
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
	// incident still has the rule's class, and a queued notice the class of
	// the incident it reports.
	for _, rule := range s.Rules {
		if rule.IncidentID == 0 {
			continue
		}
		if incident, ok := incidents[rule.IncidentID]; !ok || incident.Category != rule.Category || incident.Urgency != rule.Urgency {
			return invalid
		}
	}
	for _, q := range s.Queue {
		n := q.Notification
		incident, ok := incidents[n.Incident.ID]
		if !ok || !classified(n.Incident) || n.Incident.Category != incident.Category || n.Incident.Urgency != incident.Urgency || (n.Event != "firing" && n.Event != "resolved") || q.Attempts < 0 || q.Attempts > 3 || q.NextAttempt < 0 || q.ExpiresAt < n.At || n.At <= 0 ||
			len(q.Claim) > 64 || q.ClaimedAt < 0 || (q.Claim != "" && q.ClaimedAt == 0) {
			return invalid
		}
		// A below-plan firing notice names the test it rests on, in its event
		// ID and its provenance; every other notice has neither.
		if n.Event == "firing" && n.Incident.Condition == SpeedBelowPlan {
			if q.Speed == nil || q.Speed.JobID == "" || len(q.Speed.JobID) > 64 || q.Speed.Sequence <= 0 ||
				q.Speed.ValidUntilMS <= 0 || n.EventID != speedEventID(n.Incident.ID, q.Speed.Sequence) {
				return invalid
			}
		} else if q.Speed != nil || n.EventID != fmt.Sprintf("oonfeewrt-alert-%d-%s", n.Incident.ID, n.Event) {
			return invalid
		}
	}
	return nil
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
