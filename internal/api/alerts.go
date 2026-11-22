package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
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
	writeJSON(w, http.StatusOK, collection)
}

func (s *Server) handleSaveAlertRule(w http.ResponseWriter, r *http.Request) {
	var config alerts.Config
	if !decodeJSON(w, r, &config) {
		return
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

func (s *Server) alertEvidence(ctx context.Context, rules []alerts.RuleRecord, now time.Time) (map[int64]alerts.Evidence, error) {
	out := make(map[int64]alerts.Evidence, len(rules))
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
	_, gateway := s.dashboardGatewayTopology(ctx, devices, now)
	wan := s.dashboardWANTelemetry(ctx, gateway, now)
	memory, memoryErr := s.memoryReadings(ctx, rules, now)
	roams, roamErr := s.roamRates(ctx, rules)
	var speed *alerts.Evidence
	for _, rule := range rules {
		if rule.Condition == alerts.SpeedBelowPlan {
			if speed == nil {
				e, err := s.speedBelowPlanEvidence(ctx, now)
				if err != nil {
					return nil, err
				}
				speed = &e
			}
			out[rule.ID] = *speed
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
			// The same rule as WAN: consecutive five-minute buckets, so a
			// missing bucket restarts a hold instead of being bridged, and a
			// bucket counts while it is fresh under the Dashboard's rule, so
			// the moment before the next one is published breaks nothing.
			evidence.Known, evidence.Value, evidence.ObservedAt = true, reading.value, reading.asOf/1000
			evidence.MaxGap, evidence.MaxAge = 300, int64(dashboardWANFreshness/time.Second)
		case alerts.RoamRate:
			evidence.Reason, evidence.Known, evidence.Value, evidence.ObservedAt = roamRateEvidence(roams, roamErr, device.ID, byID)
			// The router log is read about once a minute. A log read more
			// than five minutes ago is stale, and a longer step between two
			// reads restarts a hold rather than being bridged.
			evidence.MaxGap, evidence.MaxAge = roamEvidenceMaxAge, roamEvidenceMaxAge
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

type memoryReading struct {
	value float64
	asOf  int64 // Unix milliseconds: the end of the bucket.
}

// memoryReadings is the newest complete five-minute sys_mem_pct bucket of
// each device a memory_use rule targets that ended at most
// dashboardWANFreshness ago (the WAN rule). The newest bucket is chosen
// first and only then checked: when it holds no samples or no valid share,
// the device is absent rather than answered by an older bucket, and absence
// leaves its rules unknown. One store query serves every rule.
func (s *Server) memoryReadings(ctx context.Context, rules []alerts.RuleRecord, now time.Time) (map[int64]memoryReading, error) {
	var ids []int64
	for _, rule := range rules {
		if rule.Condition == alerts.MemoryUse && !slices.Contains(ids, rule.DeviceID) {
			ids = append(ids, rule.DeviceID)
		}
	}
	out := map[int64]memoryReading{}
	if len(ids) == 0 {
		return out, nil
	}
	// The bucket in progress is never read: To is the start of the current one.
	to := now.Truncate(telemetry.DefaultWindow)
	from := to.Add(-dashboardWANFreshness - telemetry.DefaultWindow)
	key := ""
	rows, _, bucketMS, err := s.Store.QueryObservabilityRollups(ctx, store.ObservabilityRollupQuery{
		DeviceIDs: ids, Kinds: []string{string(telemetry.KindMemPct)}, Key: &key,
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
		if row.Kind != string(telemetry.KindMemPct) || row.Key != "" || row.TS%bucketMS != 0 || age < 0 || age > dashboardWANFreshness.Milliseconds() {
			continue
		}
		if prior, ok := newest[row.DeviceID]; !ok || row.TS > prior.TS {
			newest[row.DeviceID] = row
		}
	}
	for id, row := range newest {
		if row.Cnt <= 0 || math.IsNaN(row.Avg) || math.IsInf(row.Avg, 0) || row.Avg < 0 || row.Avg > 100 {
			continue
		}
		out[id] = memoryReading{value: row.Avg, asOf: row.TS + bucketMS}
	}
	return out, nil
}

// speedBelowPlanEvidence reads the newest speed-test attempt against the
// contracted plan it ran under. Only a completed, recent test whose plan is
// still the plan in force is evidence; anything else leaves the rule unknown,
// which never opens an incident and never resolves one. Its value is the
// lower of the download and upload shares of the plan, in percent.
func (s *Server) speedBelowPlanEvidence(ctx context.Context, now time.Time) (alerts.Evidence, error) {
	// The incident's target names the vantage point, so the Alerts screen and
	// a webhook notification both say where the comparison was measured.
	e := alerts.Evidence{DeviceName: "Measured from the controller host"}
	if s.SpeedTests == nil {
		e.Reason = "Speed tests are unavailable on this controller"
		return e, nil
	}
	// One read of the newest attempt in any state: a test that starts or
	// finishes meanwhile can never slip between a history and an active read.
	job, err := s.SpeedTests.Latest(ctx)
	if err != nil {
		return e, err
	}
	plan, err := s.Store.InternetPlan(ctx)
	if err != nil {
		return e, err
	}
	// Without a plan in force no test can be compared, so a new test alone is
	// not the next step.
	if plan.DownloadMbps == nil && plan.UploadMbps == nil {
		e.Reason = speedNoPlanReason
		return e, nil
	}
	if job == nil {
		e.Reason = "No speed test has finished yet; run one to compare with the plan"
		return e, nil
	}
	// A newer attempt is under way: the last result is no longer the latest
	// word on the line, and this one has not given its own yet.
	if job.State != "completed" && job.State != "failed" {
		e.Reason = "A speed test is running; the rule waits for its result"
		return e, nil
	}
	if job.State != "completed" {
		e.Reason = "The latest speed test did not complete; a failed test is never evidence, and no incident is opened or resolved from it. Run a new test"
		return e, nil
	}
	// Milliseconds, and the measured finish, never the finished_at lifted to
	// the creation time after a clock step: a finish later than now is in the
	// future, and a result one millisecond past 24 hours is stale.
	nowMS := now.UnixMilli()
	finished := job.MeasuredFinishedAt
	if finished == nil || *finished > nowMS {
		e.Reason = "The latest speed test has no usable finish time; check the controller clock"
		return e, nil
	}
	if nowMS-*finished > alerts.SpeedEvidenceMaxAge*1000 {
		e.Reason = "The latest speed test is more than 24 hours old; a stale test is never evidence. Run a new test"
		return e, nil
	}
	if job.ContractedDownloadMbps == nil && job.ContractedUploadMbps == nil {
		e.Reason = "No contracted plan was set when the latest test ran; run a new test to compare with the plan in force"
		return e, nil
	}
	// The revision, not only the rates: a plan changed and changed back is a
	// new plan, and a result from before the change does not speak for it.
	if job.ContractedPlanRevision != plan.UpdatedAt ||
		!speedtest.SameRates(job.ContractedDownloadMbps, job.ContractedUploadMbps, plan.DownloadMbps, plan.UploadMbps) {
		e.Reason = "The contracted plan changed after the latest test; run a new test to compare with the plan in force"
		return e, nil
	}
	down, downOK := speedtest.Share(job.DownloadMbps, job.ContractedDownloadMbps)
	up, upOK := speedtest.Share(job.UploadMbps, job.ContractedUploadMbps)
	switch {
	case downOK && upOK:
		e.Value = min(down, up)
	case downOK:
		e.Value = down
	case upOK:
		e.Value = up
	default:
		e.Reason = "The latest test measured no rate the plan sets. Run a new test"
		return e, nil
	}
	e.Known, e.ObservedAt, e.MaxGap = true, *finished/1000, alerts.SpeedEvidenceMaxAge
	e.ValidUntilMS = *finished + alerts.SpeedEvidenceMaxAge*1000
	e.Source, e.Sequence, e.PlanRevision = job.ID, job.Sequence, job.ContractedPlanRevision
	return e, nil
}

// speedNoPlanReason is the below-plan rule's reason while no contracted plan
// is set; the Dashboard and Alerts screens name the same next step.
const speedNoPlanReason = "No internet plan is set. Set one in Settings → Site, then run a new speed test"
