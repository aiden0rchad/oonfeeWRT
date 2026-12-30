package api

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	collection, err := s.Alerts.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read alert state")
		return
	}
	var macs []string
	for _, rule := range collection.Rules {
		if rule.Condition == alerts.ClientOffline {
			macs = append(macs, rule.MAC)
		}
	}
	names := s.clientNames(r.Context(), macs)
	for i := range collection.Rules {
		collection.Rules[i].ClientName = names[collection.Rules[i].MAC]
	}
	writeJSON(w, http.StatusOK, collection)
}

func (s *Server) handleSaveAlertRule(w http.ResponseWriter, r *http.Request) {
	var config alerts.Config
	if !decodeJSON(w, r, &config) {
		return
	}
	// A client rule follows the MAC in the form the controller stores it.
	if config.Condition == alerts.ClientOffline {
		if mac, err := net.ParseMAC(strings.TrimSpace(config.MAC)); err == nil {
			config.MAC = mac.String()
		}
	}
	if err := config.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var id int64
	if r.PathValue("id") != "" {
		var ok bool
		id, ok = pathID(w, r, "id")
		if !ok {
			return
		}
	}
	// A port rule judges a switch's ports, so its device must have them.
	if config.Condition == alerts.PortFlapping || config.Condition == alerts.PortDegraded || config.Condition == alerts.PortGhost {
		device, err := s.Store.DeviceByID(r.Context(), config.DeviceID)
		if err == nil && device.Adopted() && DeviceSwitchPorts(device) == "" {
			writeErr(w, http.StatusBadRequest, "port rules need a device with the switch function whose ports the controller reads")
			return
		}
		// Only a DSA switch port has an interface of its own for the
		// forwarding table to name: on a swconfig switch, or one whose kind is
		// not yet known, a ghost rule could never decide.
		if err == nil && device.Adopted() && config.Condition == alerts.PortGhost && DeviceSwitchPorts(device) != capability.SwitchPortsDSA {
			writeErr(w, http.StatusBadRequest, "ghost rules need a switch the controller has confirmed as DSA: a swconfig switch port has no interface of its own, so the forwarding table cannot place a MAC on it")
			return
		}
	}
	// The manager asks, under its lock, for the rule's stored device and for the submitted one.
	resolve := func(deviceID int64) (string, error) {
		device, err := s.Store.DeviceByID(r.Context(), deviceID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return "", alerts.ErrTargetGone
		case err != nil:
			return "", err
		case !device.Adopted():
			return "", alerts.ErrTargetNotAdopted
		}
		return strings.ToLower(device.MAC), nil
	}
	rule, err := s.Alerts.SaveRule(r.Context(), id, config, resolve)
	if !writeAlertRuleErr(w, err) {
		return
	}
	if rule.Condition == alerts.ClientOffline {
		s.clientWitnesses.follow(rule.MAC)
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	writeJSON(w, status, rule)
}

// handleSetAlertRuleEnabled changes only Enabled, against the rule as the controller holds it then: the way to
// disable or enable a rule whose other settings cannot change, without writing back settings read earlier.
func (s *Server) handleSetAlertRuleEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled is required")
		return
	}
	rule, err := s.Alerts.SetRuleEnabled(r.Context(), id, *body.Enabled)
	if writeAlertRuleErr(w, err) {
		writeJSON(w, http.StatusOK, rule)
	}
}

// writeAlertRuleErr answers a failed rule write and reports whether err was nil.
func writeAlertRuleErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, alerts.ErrNotFound), errors.Is(err, alerts.ErrTargetGone):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, alerts.ErrTargetNotAdopted):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, alerts.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "could not save alert rule")
	}
	return false
}

func (s *Server) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	err := s.Alerts.DeleteRule(r.Context(), id)
	if errors.Is(err, alerts.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not delete alert rule")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleAlertDelivery(w http.ResponseWriter, r *http.Request) {
	var request alerts.DeliveryRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.URL != nil && strings.TrimSpace(*request.URL) != "" {
		if _, err := alerts.ValidateWebhookURL(strings.TrimSpace(*request.URL)); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if request.BearerToken != nil && (len(*request.BearerToken) > 4096 || strings.ContainsAny(*request.BearerToken, "\r\n\x00")) {
		writeErr(w, http.StatusBadRequest, "bearer token must be at most 4096 characters without line breaks")
		return
	}
	result, err := s.Alerts.SetDelivery(r.Context(), request)
	if err != nil {
		// All destination errors are deliberately redacted; query strings can
		// contain webhook credentials, including on URL parser failures.
		writeErr(w, http.StatusBadRequest, "could not save delivery: configure a public HTTPS URL and ensure the controller keyring is available")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleSaveAlertChannel creates (POST) or changes (PUT {id}) an ntfy or Telegram channel. Saving sends nothing.
func (s *Server) handleSaveAlertChannel(w http.ResponseWriter, r *http.Request) {
	var request alerts.ChannelRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	var id int64
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(w, r, "id"); !ok {
			return
		}
	}
	channel, err := s.Alerts.SaveChannel(r.Context(), id, request)
	if !writeAlertChannelErr(w, err) {
		return
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	writeJSON(w, status, channel)
}

func (s *Server) handleDeleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	channel, err := s.Alerts.DeleteChannel(r.Context(), id)
	if writeAlertChannelErr(w, err) {
		writeJSON(w, http.StatusOK, channel)
	}
}

// alertChannelTestResult is the outcome of one explicit test send. A refused or failed send is still a 200: the
// request was carried out, and Error says what the channel answered. It carries no channel snapshot: a test
// changes nothing about the channel.
type alertChannelTestResult struct {
	Sent  bool   `json:"sent"`
	Error string `json:"error"`
}

// handleTestAlertChannel sends one test notification to a channel, enabled or not. Nothing is queued or retried.
// Only a DeliveryError (what the destination answered, or why nothing could be sent to it) is a 200; any other
// error is the controller's own, such as an unreadable alert state.
func (s *Server) handleTestAlertChannel(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	err := s.Alerts.TestChannel(r.Context(), id)
	if errors.Is(err, alerts.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "alert channel not found")
		return
	}
	result := alertChannelTestResult{Sent: err == nil}
	if delivery, ok := errors.AsType[alerts.DeliveryError](err); ok {
		result.Error = string(delivery)
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not send the test: the alert state could not be read")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleSetPrivateNtfy turns the owner's private-ntfy setting on or off (D24). The change and its audit record
// commit together; a request that changes nothing writes nothing, and says so in changed, so the form never
// claims an audit entry another session's change already made.
func (s *Server) handleSetPrivateNtfy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Allowed *bool `json:"allowed"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Allowed == nil {
		writeErr(w, http.StatusBadRequest, "allowed is required")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	view, changed, err := s.Alerts.SetPrivateNtfy(r.Context(), *body.Allowed, sess.adminID, sess.username)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save the private ntfy setting")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		alerts.PrivateNtfyView
		Changed bool `json:"changed"`
	}{view, changed})
}

// handleAlertPushKey returns the controller's VAPID public key, which a browser needs to subscribe, creating the key
// pair on first use. It is a POST because that first use writes the sealed private key. Nothing is sent.
func (s *Server) handleAlertPushKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.Alerts.PushKey(r.Context())
	if errors.Is(err, alerts.ErrConflict) {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not create the push key: check that the controller keyring is available")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"public_key": key})
}

// handleSubscribeAlertPush stores this browser's push subscription as a channel of its own: 201 when it is new, 200
// when the controller already had it. Nothing is sent; Send test on its card is the only send outside an incident.
// Unsubscribing is DELETE /api/v1/alerts/channels/{id}, which deletes the stored endpoint and keys.
func (s *Server) handleSubscribeAlertPush(w http.ResponseWriter, r *http.Request) {
	var request alerts.PushSubscriptionRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	channel, created, err := s.Alerts.SubscribePush(r.Context(), request)
	if !writeAlertChannelErr(w, err) {
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, channel)
}

// writeAlertChannelErr answers a failed channel write and reports whether err was nil. Only an InputError's text
// is shown: it names the field and holds no secret.
func writeAlertChannelErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, alerts.ErrNotFound):
		writeErr(w, http.StatusNotFound, "alert channel not found")
	case errors.Is(err, alerts.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		if input, ok := errors.AsType[alerts.InputError](err); ok {
			writeErr(w, http.StatusBadRequest, input.Error())
			return false
		}
		writeErr(w, http.StatusInternalServerError, "could not save the channel: check that the controller keyring is available")
	}
	return false
}

func (s *Server) alertEvidence(ctx context.Context, rules []alerts.RuleRecord, now time.Time) (map[int64]alerts.Evidence, error) {
	out := make(map[int64]alerts.Evidence, len(rules))
	followed := followedMACs(rules)
	// A send check passes one rule; only an evaluation's full set says which
	// clients are no longer followed.
	if !alerts.Partial(ctx) {
		s.clientWitnesses.keep(followed)
	}
	if len(rules) == 0 {
		return out, nil
	}
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*store.Device, len(devices))
	for _, device := range devices {
		byID[device.ID] = device
	}
	// The gateway and its WAN telemetry serve only WAN rules. A tick or send
	// check with none, such as a below-plan rule alone, never builds the
	// topology and so never reads the Fleet's cached router state.
	var gateway *dashboardWANGateway
	var wan dashboardWAN
	if slices.ContainsFunc(rules, func(rule alerts.RuleRecord) bool {
		return rule.Condition == "wan_latency" || rule.Condition == "wan_loss"
	}) {
		_, gateway = s.dashboardGatewayTopology(ctx, devices, now)
		wan = s.dashboardWANTelemetry(ctx, gateway, now)
	}
	memory, memoryErr := s.shareReadings(ctx, rules, byID, alerts.MemoryUse, telemetry.KindMemPct, 0, 100, now)
	cpu, cpuErr := s.shareReadings(ctx, rules, byID, alerts.CPUUse, telemetry.KindCPUPct, 0, 100, now)
	temp, tempErr := s.shareReadings(ctx, rules, byID, alerts.TemperatureHigh, telemetry.KindTempC, alerts.TemperatureMinC, alerts.TemperatureMaxC, now)
	roams, roamErr := s.roamRates(ctx, rules)
	var speed *alerts.Evidence
	names := s.clientNames(ctx, followed)
	if err := s.portEvidence(ctx, rules, byID, now, out); err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if _, decided := out[rule.ID]; decided {
			continue
		}
		if rule.Condition == alerts.SpeedBelowPlan {
			if speed == nil {
				e, _, err := s.speedBelowPlanEvidence(ctx, now)
				if err != nil {
					return nil, err
				}
				speed = &e
			}
			out[rule.ID] = *speed
			continue
		}
		if rule.Condition == alerts.ClientOffline {
			out[rule.ID] = s.clientOfflineEvidence(rule.TargetIdentity, names[rule.TargetIdentity], devices, now)
			continue
		}
		evidence := alerts.Evidence{Reason: "Device or current observation is unavailable"}
		device := byID[rule.DeviceID]
		if device == nil || !device.Adopted() || !strings.EqualFold(device.MAC, rule.TargetIdentity) {
			out[rule.ID] = evidence
			continue
		}
		evidence.DeviceName = device.Name
		if evidence.DeviceName == "" {
			evidence.DeviceName = "Device " + itoa(int(device.ID))
		}
		switch rule.Condition {
		case "device_offline":
			if s.Fleet == nil {
				break
			}
			if device.LastSeen != nil && *device.LastSeen > now.Unix() {
				evidence.Reason = "The last observation is in the future; check the controller clock before inferring device state"
				break
			}
			if device.Paused() {
				evidence.Reason = "Polling of this device is paused; it is not polled, so no offline alarm is inferred and no incident is resolved"
				break
			}
			if _, tracked := s.Fleet.Tier(device.ID); !tracked || s.Fleet.Quiesced(device.ID) {
				evidence.Reason = "Polling is not active or is temporarily suspended; no offline alarm is inferred"
				break
			}
			status := s.viewDevice(device, now).Status
			if status != "online" && status != "offline" {
				break
			}
			evidence.Known, evidence.ObservedAt, evidence.MaxGap = true, now.Unix(), 120
			if status == "offline" {
				evidence.Value = 1
			}
		case "wan_latency", "wan_loss":
			if gateway == nil || gateway.DeviceID != device.ID {
				evidence.Reason = "This device is not the currently observed managed WAN gateway"
				break
			}
			metric := wan.Metrics.Latency
			if rule.Condition == "wan_loss" {
				metric = wan.Metrics.Loss
			}
			if metric.Status != "fresh" || metric.Value == nil || metric.AsOf == nil || math.IsNaN(*metric.Value) || math.IsInf(*metric.Value, 0) || *metric.Value < 0 || (rule.Condition == "wan_loss" && *metric.Value > 100) {
				break
			}
			// Consecutive five-minute buckets are required: a step longer
			// than one bucket restarts a hold. A bucket stays evidence while
			// the Dashboard calls it fresh (two buckets), because the next
			// one is published shortly after its end, not at it.
			evidence.Known, evidence.Value, evidence.ObservedAt = true, *metric.Value, *metric.AsOf/1000
			evidence.MaxGap, evidence.MaxAge = 300, int64(dashboardWANFreshness/time.Second)
		case alerts.MemoryUse:
			if memoryErr != nil {
				evidence.Reason = "Stored memory readings could not be read; existing incidents are not resolved"
				break
			}
			reading, ok := memory[device.ID]
			if !ok {
				evidence.Reason = "No fresh, valid five-minute memory reading is stored for this device; existing incidents are not resolved"
				break
			}
			// Full polls can be slower than a bucket while a device is busy.
			evidence.Known, evidence.Value, evidence.ObservedAt = true, reading.value, reading.asOf/1000
			evidence.MaxGap, evidence.MaxAge = reading.maxGap, reading.maxAge
		case alerts.CPUUse:
			if cpuErr != nil {
				evidence.Reason = "Stored CPU readings could not be read; existing incidents are not resolved"
				break
			}
			reading, ok := cpu[device.ID]
			if !ok {
				// A router whose /proc/stat read is refused or missing, or that
				// only took a first reading after a restart, stores nothing for
				// the bucket: unknown, never a 0 % that would resolve a rule.
				evidence.Reason = "No fresh, valid five-minute CPU reading is stored for this device (the router may not allow the read, or has just restarted); existing incidents are not resolved"
				break
			}
			evidence.Known, evidence.Value, evidence.ObservedAt = true, reading.value, reading.asOf/1000
			evidence.MaxGap, evidence.MaxAge = reading.maxGap, reading.maxAge
		case alerts.TemperatureHigh:
			if tempErr != nil {
				evidence.Reason = "Stored temperature readings could not be read; existing incidents are not resolved"
				break
			}
			// A stored bucket can become complete after the device stopped
			// giving a temperature, or while a newly listed zone is unread.
			// While polling is paused, or the newest poll has no measured
			// temperature, that bucket opens and resolves nothing.
			if device.Paused() {
				evidence.Reason = "Polling of this device is paused, so there is no current temperature; existing incidents are not resolved"
				break
			}
			// Only a current measured poll lets a bucket count. With none since
			// the controller started (a restart, or a first poll that failed),
			// or none within the full-poll freshness bound, the rule is unknown.
			if s.Fleet == nil {
				evidence.Reason = "Polling is not active, so there is no current temperature; existing incidents are not resolved"
				break
			}
			_, maxAge := s.pollBucketBounds(device.ID, device.Paused(), telemetry.DefaultWindow, dashboardWANFreshness)
			v, ok := s.Fleet.Vitals(device.ID)
			gap := ""
			switch {
			case !ok:
				gap = "No poll since the controller started has given a temperature yet"
			case now.Sub(v.At) > maxAge:
				gap = "The device's last temperature is more than ten minutes old"
				if maxAge != dashboardWANFreshness {
					gap = "The device's last temperature is too old for its current polling interval"
				}
			case v.Temp.State != collector.TempMeasured:
				gap = "The newest poll has no temperature (" + v.Temp.Reason + ")"
			}
			if gap != "" {
				evidence.Reason = gap + "; existing incidents are not resolved"
				break
			}
			reading, ok := temp[device.ID]
			if !ok {
				// No sensor, a refused read, or no usable value: nothing is
				// stored, so the rule is unknown, never resolved by a 0 °C.
				evidence.Reason = "No fresh, valid five-minute temperature is stored for this device (it may have no sensor, or the router may not allow the read); existing incidents are not resolved"
				break
			}
			evidence.Known, evidence.Value, evidence.ObservedAt = true, reading.value, reading.asOf/1000
			evidence.MaxGap, evidence.MaxAge = reading.maxGap, reading.maxAge
		case alerts.RoamRate:
			evidence.Reason, evidence.Known, evidence.Value, evidence.ObservedAt = roamRateEvidence(roams, roamErr, device.ID, byID)
			// The router log is read about once a minute. A log read more
			// than five minutes ago is stale, and a longer step between two
			// reads restarts a hold rather than being bridged.
			evidence.MaxGap, evidence.MaxAge = roamEvidenceMaxAge, roamEvidenceMaxAge
		case alerts.WireGuardStale:
			// One read every five minutes; a read too old to show is too old
			// to judge, and a longer step between reads restarts a hold.
			evidence.Known, evidence.Value, evidence.ObservedAt, evidence.MaxAge, evidence.Reason =
				s.wireGuardStaleEvidence(ctx, device.ID, rule.TargetIdentity, now)
			evidence.MaxGap = evidence.MaxAge
		}
		out[rule.ID] = evidence
	}
	return out, nil
}

// roamEvidenceMaxAge is the oldest a router-log read may be and still carry
// the roam count, in seconds.
const roamEvidenceMaxAge = 300

// roamRates reads the roam evidence of every device a roam_rate rule targets,
// in one store transaction.
func (s *Server) roamRates(ctx context.Context, rules []alerts.RuleRecord) (store.RoamEvidence, error) {
	var ids []int64
	for _, rule := range rules {
		if rule.Condition == alerts.RoamRate && !slices.Contains(ids, rule.DeviceID) {
			ids = append(ids, rule.DeviceID)
		}
	}
	return s.Store.RoamRates(ctx, ids, alerts.RoamRateWindow)
}

// roamRateEvidence turns one access point's roam count into evidence, or into
// the reason it is none. A roam is recorded by the access point the client
// roamed to, so the count needs every Wi-Fi router's log read without a break
// over the whole hour. Missing, partial, truncated or silent history never
// opens or resolves an incident: each of those leaves the rule unknown.
func roamRateEvidence(rates store.RoamEvidence, err error, deviceID int64,
	devices map[int64]*store.Device) (reason string, known bool, value float64, observedAt int64) {
	if err != nil {
		return "Stored roaming history could not be read; existing incidents are not resolved", false, 0, 0
	}
	if !rates.Read[deviceID] {
		return "This access point's router log has not been read yet, so no roam count is known; existing incidents are not resolved", false, 0, 0
	}
	if !rates.Wireless[deviceID] {
		return "No Wi-Fi association line from this device is retained (a wired router, or hostapd not logging), so a count of zero would prove nothing; existing incidents are not resolved", false, 0, 0
	}
	if rates.Unread != 0 {
		name := "Device " + itoa(int(rates.Unread))
		if d := devices[rates.Unread]; d != nil && d.Name != "" {
			name = d.Name
		}
		return "The router log of " + name + ", a Wi-Fi router a client can roam to or from, has not been read without a break since its last read, so a roam may be missing from the count; existing incidents are not resolved", false, 0, 0
	}
	windowStart := rates.EndMS - alerts.RoamRateWindow.Milliseconds()
	if rates.StartMS > windowStart {
		return "Not every Wi-Fi router's log has been read without a break for the whole last hour; the count resumes an hour after the gap. Existing incidents are not resolved", false, 0, 0
	}
	// A Wi-Fi router removed inside the hour stops counting as unread, but
	// its last minutes before the removal were never read.
	if rates.RemovedMS > windowStart {
		return "A Wi-Fi router was removed less than an hour ago, so a roam to or from it in its last minutes may be missing from the count; the count resumes an hour after the removal. Existing incidents are not resolved", false, 0, 0
	}
	// Roams count by the controller time their page was read, so retention
	// is measured on that clock too: a row stamped long ago by a router with
	// a wrong clock but read inside the hour still empties the count.
	if rates.PrunedReadThroughMS > windowStart {
		return "Retention has removed roaming history inside the last hour, so the count is incomplete; existing incidents are not resolved", false, 0, 0
	}
	return "", true, float64(rates.Roams[deviceID]), rates.EndMS / 1000
}

type shareReading struct {
	value          float64
	asOf           int64 // Unix milliseconds: the end of the bucket.
	maxGap, maxAge int64 // Seconds, following the device's full-poll cadence.
}

// pollBucketBounds allows a slow full poll to skip buckets without losing a
// hold. One extra bucket covers completion and flush timing; missed polls still
// expire. Paused devices and unknown intervals retain the original bounds.
func (s *Server) pollBucketBounds(deviceID int64, paused bool, minGap, minAge time.Duration) (time.Duration, time.Duration) {
	if paused || s.Fleet == nil {
		return minGap, minAge
	}
	o, ok := s.Fleet.Overhead(deviceID)
	if !ok {
		return minGap, minAge
	}
	interval := o.Interval
	if interval <= 0 && o.IntervalSeconds > 0 {
		interval = time.Duration(o.IntervalSeconds * float64(time.Second))
	}
	return bucketBounds(interval, minGap, minAge)
}

func bucketBounds(interval, minGap, minAge time.Duration) (time.Duration, time.Duration) {
	bucket := telemetry.DefaultWindow
	if interval <= bucket {
		return minGap, minAge
	}
	gap := max(minGap, ((interval-1)/bucket+1)*bucket+bucket)
	return gap, max(minAge, gap+bucket)
}

// shareReadings is the newest complete five-minute bucket of a device-wide
// gauge (sys_mem_pct for memory_use, sys_cpu_pct for cpu_use, sys_temp_c for
// temperature_high) for each device a rule of that condition targets, ended
// within the freshness bound for its full-poll cadence. The newest bucket is
// chosen first and only then checked: when it holds no samples or a value
// outside [lo, hi], the device is absent rather than answered by an older
// bucket, and absence leaves its rules unknown. One store query serves every
// rule of the condition.
func (s *Server) shareReadings(ctx context.Context, rules []alerts.RuleRecord, devices map[int64]*store.Device, condition string, kind telemetry.Kind, lo, hi float64, now time.Time) (map[int64]shareReading, error) {
	var ids []int64
	bounds := map[int64][2]time.Duration{}
	lookback := dashboardWANFreshness
	for _, rule := range rules {
		if rule.Condition == condition && !slices.Contains(ids, rule.DeviceID) {
			ids = append(ids, rule.DeviceID)
			device := devices[rule.DeviceID]
			gap, age := s.pollBucketBounds(rule.DeviceID, device == nil || device.Paused(), telemetry.DefaultWindow, dashboardWANFreshness)
			bounds[rule.DeviceID] = [2]time.Duration{gap, age}
			lookback = max(lookback, age)
		}
	}
	out := map[int64]shareReading{}
	if len(ids) == 0 {
		return out, nil
	}
	// The bucket in progress is never read: To is the start of the current one.
	to := now.Truncate(telemetry.DefaultWindow)
	from := to.Add(-lookback - telemetry.DefaultWindow)
	key := ""
	rows, _, bucketMS, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: ids, Kinds: []string{string(kind)}, Key: &key,
		From: from.UnixMilli(), To: to.UnixMilli(),
	})
	if err != nil {
		return nil, err
	}
	if bucketMS != dashboardWANBucketMS {
		return out, nil
	}
	newest := map[int64]store.ObservabilityRollup{}
	for _, row := range rows {
		age := now.UnixMilli() - (row.TS + bucketMS)
		if row.Kind != string(kind) || row.Key != "" || row.TS%bucketMS != 0 || age < 0 || age > bounds[row.DeviceID][1].Milliseconds() {
			continue
		}
		if prior, ok := newest[row.DeviceID]; !ok || row.TS > prior.TS {
			newest[row.DeviceID] = row
		}
	}
	for id, row := range newest {
		if row.Cnt <= 0 || math.IsNaN(row.Avg) || math.IsInf(row.Avg, 0) || row.Avg < lo || row.Avg > hi {
			continue
		}
		out[id] = shareReading{value: row.Avg, asOf: row.TS + bucketMS,
			maxGap: int64(bounds[id][0] / time.Second), maxAge: int64(bounds[id][1] / time.Second)}
	}
	return out, nil
}

// speedBelowPlanEvidence reads the newest completed speed test that measured
// the internet connection against the contracted plan it ran under. Tests
// run only when someone starts and acknowledges one; nothing runs them on a
// schedule. A failed, cancelled or running attempt is not a result, and a
// LibreSpeed result measured the path to the owner's own server, not the
// internet, so both are skipped: neither replaces the last such test nor
// counts as one, and so never opens or resolves an incident. Only a
// completed test that is recent and ran under the plan still in force is
// evidence; anything else leaves the rule unknown, which never opens an
// incident and never resolves one, and its reason says why.
// Its value is the lower of the download and upload shares of the plan, each
// a whole percentage rounded down (speedtest.PlanPercent). It also returns
// the ID of the completed test it judged, usable or not, so a reader showing
// that decision beside a test can tell whether it is about the same test.
func (s *Server) speedBelowPlanEvidence(ctx context.Context, now time.Time) (alerts.Evidence, string, error) {
	// The incident's target names the vantage point, so the Alerts screen and
	// a webhook notification both say where the comparison was measured.
	e := alerts.Evidence{DeviceName: "Measured from the controller host"}
	if s.SpeedTests == nil {
		e.Reason = "Speed tests are unavailable on this controller"
		return e, "", nil
	}
	job, err := s.SpeedTests.LatestComparable(ctx)
	if err != nil {
		return e, "", err
	}
	plan, err := s.Store.InternetPlan(ctx)
	if err != nil {
		return e, "", err
	}
	// Without a plan in force no test can be compared, so a new test alone is
	// not the next step.
	if plan.DownloadMbps == nil && plan.UploadMbps == nil {
		e.Reason = speedNoPlanReason
		if job != nil {
			return e, job.ID, nil
		}
		return e, "", nil
	}
	if job == nil {
		e.Reason = "No completed Cloudflare speed test is in the retained history (only Cloudflare results are compared with the plan; a test against the Owner's own LibreSpeed server never is); nothing runs tests on a schedule, so run one against Cloudflare to compare with the plan"
		return e, "", nil
	}
	// Milliseconds, and the measured finish, never the finished_at lifted to
	// the creation time after a clock step: a finish later than now is in the
	// future, and a result one millisecond past 24 hours is stale. A finish
	// before the first whole second of the epoch has no observation time the
	// rule accepts, so it is no more usable here than there.
	nowMS := now.UnixMilli()
	finished := job.MeasuredFinishedAt
	if finished == nil || *finished > nowMS || *finished < 1000 {
		e.Reason = "The latest completed Cloudflare speed test has no usable finish time; check the controller clock"
		return e, job.ID, nil
	}
	if nowMS-*finished > alerts.SpeedEvidenceMaxAge*1000 {
		e.Reason = "The latest completed Cloudflare speed test is more than 24 hours old; a stale test is never evidence, and nothing runs tests on a schedule. Run a new test against Cloudflare"
		return e, job.ID, nil
	}
	if job.ContractedDownloadMbps == nil && job.ContractedUploadMbps == nil {
		e.Reason = "No contracted plan was set when the latest completed Cloudflare test ran, so it is not compared with the plan set since; run a new test against Cloudflare"
		return e, job.ID, nil
	}
	// The revision, not only the rates: a plan changed and changed back is a
	// new plan, and a result from before the change does not speak for it.
	if job.ContractedPlanRevision != plan.UpdatedAt ||
		!speedtest.SameRates(job.ContractedDownloadMbps, job.ContractedUploadMbps, plan.DownloadMbps, plan.UploadMbps) {
		e.Reason = "The contracted plan changed after the latest completed Cloudflare test, so that result is not compared with the new plan; run a new test against Cloudflare"
		return e, job.ID, nil
	}
	down, downOK := speedtest.PlanPercent(job.DownloadMbps, job.ContractedDownloadMbps)
	up, upOK := speedtest.PlanPercent(job.UploadMbps, job.ContractedUploadMbps)
	// A short single stream can finish before TCP reaches the line rate.
	// Every compared direction must be long enough to open or resolve a rule.
	if downOK && (job.BytesDownloaded <= 0 || float64(job.BytesDownloaded)*8 < *job.DownloadMbps*1_000_000) ||
		upOK && (job.BytesUploaded <= 0 || float64(job.BytesUploaded)*8 < *job.UploadMbps*1_000_000) {
		e.Reason = "The latest completed Cloudflare test was too short to compare with the plan; each compared direction must transfer for at least one second. Existing incidents are not resolved"
		return e, job.ID, nil
	}
	switch {
	case downOK && upOK:
		e.Value = float64(min(down, up))
	case downOK:
		e.Value = float64(down)
	case upOK:
		e.Value = float64(up)
	default:
		e.Reason = "The latest completed Cloudflare test measured no rate the plan sets. Run a new test against Cloudflare"
		return e, job.ID, nil
	}
	e.Known, e.ObservedAt, e.MaxGap = true, *finished/1000, alerts.SpeedEvidenceMaxAge
	e.ValidUntilMS = *finished + alerts.SpeedEvidenceMaxAge*1000
	e.Source, e.Sequence, e.PlanRevision = job.ID, job.Sequence, job.ContractedPlanRevision
	return e, job.ID, nil
}

// speedNoPlanReason is the below-plan rule's reason while no contracted plan
// is set; the Dashboard and Alerts screens name the same next step.
const speedNoPlanReason = "No internet plan is set. Set one in Settings → Site, then run a new speed test"
