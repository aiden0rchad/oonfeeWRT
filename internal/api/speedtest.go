package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

type startSpeedTestRequest struct {
	AcknowledgeDataUse bool   `json:"acknowledge_data_use"`
	PlanID             string `json:"plan_id"`
}

type speedTestLimits struct {
	MaxHistory int `json:"max_history"`
}

type speedTestDescriptor struct {
	PlanID             string `json:"plan_id"`
	Provider           string `json:"provider"`
	Method             string `json:"method"`
	Provenance         string `json:"provenance"`
	Endpoint           string `json:"endpoint"`
	DownloadEndpoint   string `json:"download_endpoint"`
	UploadEndpoint     string `json:"upload_endpoint"`
	EstimatedBytes     int64  `json:"estimated_bytes"`
	MaxDurationSeconds int64  `json:"max_duration_seconds"`
}

type speedTestDisclosure struct {
	VantagePoint          string `json:"vantage_point"`
	RouterManagementCalls bool   `json:"router_management_calls"`
	RouterChanges         bool   `json:"router_changes"`
	SaturationWarning     string `json:"saturation_warning"`
	Privacy               string `json:"privacy"`
	// ProviderNote is what the reader must know about the chosen provider
	// before a run; empty for Cloudflare.
	ProviderNote string `json:"provider_note"`
}

type speedTestsResponse struct {
	Jobs       []speedtest.Job     `json:"jobs"`
	Active     *speedtest.Job      `json:"active"`
	Test       speedTestDescriptor `json:"test"`
	Limits     speedTestLimits     `json:"limits"`
	Disclosure speedTestDisclosure `json:"disclosure"`
	// The owner's provider setting. Test describes it, or is empty when the
	// setting cannot be used.
	Provider speedTestProviderView `json:"provider"`
	// The contracted plan in force now. Each job carries the plan it ran under.
	ContractedPlan speedtest.ContractedPlan `json:"contracted_plan"`
	// What the below-plan alert would decide now, from the controller's own
	// clock and rules, so the Dashboard never re-derives eligibility.
	BelowPlanEvidence belowPlanEvidence `json:"below_plan_evidence"`
}

// belowPlanEvidence is the below-plan alert's evidence decision: whether a
// test is usable, the completed test it judged (usable or not; null when
// there is none), and otherwise why none is usable.
type belowPlanEvidence struct {
	Usable bool    `json:"usable"`
	JobID  *string `json:"job_id"`
	Reason string  `json:"reason"`
}

type internetPlanRequest struct {
	DownloadMbps *float64 `json:"download_mbps"`
	UploadMbps   *float64 `json:"upload_mbps"`
}

func (s *Server) handleSpeedTests(w http.ResponseWriter, r *http.Request) {
	limit := speedtest.MaxHistory
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > speedtest.MaxListLimit {
			writeErr(w, http.StatusBadRequest,
				fmt.Sprintf("limit must be between 1 and %d", speedtest.MaxListLimit))
			return
		}
		limit = parsed
	}
	jobs, active, err := s.SpeedTests.List(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read speed tests")
		return
	}
	plan, err := s.Store.InternetPlan(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the contracted plan")
		return
	}
	evidence, judged, err := s.speedBelowPlanEvidence(r.Context(), s.now())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the below-plan evidence")
		return
	}
	below := belowPlanEvidence{Usable: evidence.Known, Reason: evidence.Reason}
	if judged != "" {
		below.JobID = &judged
	}
	// The setting and the disclosure are read under the lock a provider change
	// is written under, so a Save between them cannot pair the old address
	// with the new plan. An unusable setting leaves the disclosure empty,
	// which the card shows as unavailable with Run disabled; Start refuses it
	// too.
	var setting store.SpeedTestProviderSetting
	var settingErr error
	var test speedTestDescriptor
	d, err := s.SpeedTests.Describe(r.Context(), func() {
		setting, settingErr = s.Store.SpeedTestProvider(r.Context())
	})
	if settingErr != nil && setting.Provider == "" {
		writeErr(w, http.StatusInternalServerError, "could not read the speed-test provider")
		return
	}
	if err == nil {
		test = speedTestDescriptor{Provider: d.Provider, Method: d.Method,
			PlanID:     d.PlanID(),
			Provenance: d.Provenance, Endpoint: d.Endpoint, EstimatedBytes: d.EstimatedBytes,
			DownloadEndpoint: d.DownloadEndpoint, UploadEndpoint: d.UploadEndpoint,
			MaxDurationSeconds: int64(d.MaxDuration / time.Second)}
	} else if settingErr == nil {
		settingErr = err
	}
	writeJSON(w, http.StatusOK, speedTestsResponse{
		Jobs: jobs, Active: active, ContractedPlan: plan, BelowPlanEvidence: below,
		Test:       test,
		Limits:     speedTestLimits{MaxHistory: speedtest.MaxHistory},
		Provider:   providerView(setting, settingErr),
		Disclosure: disclosureFor(test.Provider),
	})
}

// handleSetInternetPlan stores the contracted download and upload rates. It is
// controller data: nothing is rendered or sent to a router, and no Preview or
// Apply is involved. The store audits the change with the write. The write
// waits for any alert evaluation in progress, so a below-plan transition is
// never saved from evidence read against the plan this write replaces.
func (s *Server) handleSetInternetPlan(w http.ResponseWriter, r *http.Request) {
	var req internetPlanRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := (speedtest.ContractedPlan{DownloadMbps: req.DownloadMbps, UploadMbps: req.UploadMbps}).Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	var plan speedtest.ContractedPlan
	err := s.Alerts.Exclusive(func() (err error) {
		plan, _, err = s.Store.SetInternetPlan(r.Context(), req.DownloadMbps, req.UploadMbps,
			sess.adminID, sess.username, s.now().UnixMilli())
		return err
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save the contracted plan")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleStartSpeedTest(w http.ResponseWriter, r *http.Request) {
	var req startSpeedTestRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.AcknowledgeDataUse {
		writeErr(w, http.StatusBadRequest, "acknowledge_data_use must be true")
		return
	}
	if strings.TrimSpace(req.PlanID) == "" {
		writeErr(w, http.StatusBadRequest, "plan_id is required")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	release, ok := s.beginOperation(w, operationSpeedTest)
	if !ok {
		return
	}
	job, err := s.SpeedTests.StartWithCompletion(r.Context(), true, req.PlanID,
		sess.adminID, sess.username, release)
	if err != nil {
		release()
	}
	if errors.Is(err, speedtest.ErrPlanChanged) {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if errors.Is(err, speedtest.ErrActive) {
		_, active, _ := s.SpeedTests.List(r.Context(), 1)
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "a speed test is already active", "active": active,
		})
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not start speed test")
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusBadRequest, "invalid speed test id")
		return
	}
	job, err := s.SpeedTests.Job(r.Context(), id)
	if errors.Is(err, speedtest.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "speed test not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read speed test")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleCancelSpeedTest(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !decodeJSON(w, r, &req) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 128 {
		writeErr(w, http.StatusBadRequest, "invalid speed test id")
		return
	}
	job, err := s.SpeedTests.Cancel(r.Context(), id)
	switch {
	case errors.Is(err, speedtest.ErrNotFound):
		writeErr(w, http.StatusNotFound, "speed test not found")
	case errors.Is(err, speedtest.ErrTerminal):
		writeErr(w, http.StatusConflict, "speed test is already finished")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not cancel speed test")
	default:
		writeJSON(w, http.StatusAccepted, job)
	}
}

// CloseJobs must complete before the database and controller log close.
func (s *Server) CloseJobs(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	remaining := func() time.Duration {
		left := time.Until(deadline)
		if left < 0 {
			return 0
		}
		return left
	}
	ok := true
	if s.SpeedTests != nil && !s.SpeedTests.Close(remaining()) {
		ok = false
	}
	if s.diagnostics != nil && !s.diagnostics.close(remaining()) {
		ok = false
	}
	if s.backups != nil && !s.backups.close(remaining()) {
		ok = false
	}
	if s.restores != nil && !s.restores.close(remaining()) {
		ok = false
	}
	if !s.controllerUpdates().close(remaining()) {
		ok = false
	}
	return ok
}
