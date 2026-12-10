package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// adguardHistoryRanges are the chart windows the history endpoint serves.
// The longest is the store's retention, so no window promises hours that
// cannot be there.
var adguardHistoryRanges = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
	"90d": store.DefaultAdGuardHistoryRetention,
}

type adguardHourView struct {
	// Hour is the start of the hour, in unix milliseconds. Every figure
	// covers exactly that one hour (bucket_s).
	Hour    int64 `json:"hour"`
	Queries int64 `json:"queries"`
	Blocked int64 `json:"blocked"`
}

// adguardHistoryView is the owner's schedule, its latest poll and the stored
// hours of one range. Times are unix milliseconds.
type adguardHistoryView struct {
	Enabled         bool              `json:"enabled"`
	IntervalSeconds int64             `json:"interval_s"`
	Revision        int64             `json:"revision"`
	ChangedAt       *int64            `json:"changed_at"`
	ChangedBy       string            `json:"changed_by"`
	LastAttemptAt   *int64            `json:"last_attempt_at"`
	LastSuccessAt   *int64            `json:"last_success_at"`
	LastOutcome     string            `json:"last_outcome"`
	BucketSeconds   int64             `json:"bucket_s"`
	RetentionDays   int64             `json:"retention_days"`
	Range           string            `json:"range"`
	From            int64             `json:"from"`
	To              int64             `json:"to"`
	Points          []adguardHourView `json:"points"`
}

func millis(seconds *int64) *int64 {
	if seconds == nil {
		return nil
	}
	ms := *seconds * 1000
	return &ms
}

func adguardHistorySettingView(setting store.AdGuardHistorySetting) adguardHistoryView {
	return adguardHistoryView{
		Enabled: setting.Enabled, IntervalSeconds: setting.IntervalSeconds, Revision: setting.Revision,
		ChangedAt: millis(setting.ChangedAt), ChangedBy: setting.ChangedBy,
		LastAttemptAt: millis(setting.LastAttemptAt), LastSuccessAt: millis(setting.LastSuccessAt),
		LastOutcome:   setting.LastOutcome,
		BucketSeconds: 3600, RetentionDays: int64(store.DefaultAdGuardHistoryRetention / (24 * time.Hour)),
		Points: []adguardHourView{},
	}
}

// handleAdGuardHistory reads the schedule and stored hours. It reads only the
// controller's database: it never contacts AdGuard Home or a router.
func (s *Server) handleAdGuardHistory(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("range")
	if name == "" {
		name = "24h"
	}
	span, ok := adguardHistoryRanges[name]
	if !ok {
		writeErr(w, http.StatusBadRequest, "range must be 24h, 7d, 30d or 90d")
		return
	}
	setting, err := s.Store.AdGuardHistorySetting(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the AdGuard Home history schedule")
		return
	}
	// The window ends at the start of the current hour, which no poll can
	// have stored yet.
	to := s.now().Unix()
	to -= to % 3600
	from := to - int64(span/time.Second)
	hours, err := s.Store.AdGuardHistory(r.Context(), from, to)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the AdGuard Home history")
		return
	}
	view := adguardHistorySettingView(setting)
	view.Range, view.From, view.To = name, from*1000, to*1000
	for _, h := range hours {
		view.Points = append(view.Points, adguardHourView{Hour: h.Hour * 1000, Queries: h.Queries, Blocked: h.Blocked})
	}
	writeJSON(w, http.StatusOK, view)
}

// handleSetAdGuardHistory sets the owner's schedule. The change and its audit
// rows commit together; a request that changes nothing writes nothing and
// says so in changed. revision is the one the owner's form was opened with:
// a stale one changes nothing and is refused with 409. Before answering, a
// change, and any answer that the schedule is off (a concurrent owner may
// have turned it off first), stops the poll in progress and waits for it, so
// no request of the old schedule is sent after the owner has the answer.
func (s *Server) handleSetAdGuardHistory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled         *bool  `json:"enabled"`
		IntervalSeconds *int64 `json:"interval_s"`
		Revision        *int64 `json:"revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil || body.IntervalSeconds == nil || body.Revision == nil {
		writeErr(w, http.StatusBadRequest, "enabled, interval_s and revision are required")
		return
	}
	if !store.AdGuardHistoryIntervalAllowed(*body.IntervalSeconds) {
		writeErr(w, http.StatusBadRequest, "interval_s must be 900, 3600 or 21600")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	setting, changed, err := s.Store.SetAdGuardHistory(r.Context(), accountActor(sess, r), *body.Revision, *body.Enabled, *body.IntervalSeconds)
	switch {
	case errors.Is(err, store.ErrAdGuardHistoryChanged):
		writeErr(w, http.StatusConflict, "the history schedule was changed since this form was opened; nothing was changed. Review the current schedule and try again")
		return
	case errors.Is(err, store.ErrAdGuardHistoryNotConfigured):
		writeErr(w, http.StatusConflict, "save an AdGuard Home connection before turning history on")
		return
	case errors.Is(err, store.ErrAdGuardHistoryConnectionUnreadable):
		writeErr(w, http.StatusConflict, "the saved AdGuard Home connection cannot be read; remove it and save it again before turning history on")
		return
	case errors.Is(err, store.ErrAccountActorInactive) || errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only an enabled owner can change the AdGuard Home history schedule")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save the AdGuard Home history schedule")
		return
	}
	if changed || !setting.Enabled {
		s.interruptAdGuardHistory()
	}
	writeJSON(w, http.StatusOK, struct {
		adguardHistoryView
		Changed bool `json:"changed"`
	}{adguardHistorySettingView(setting), changed})
}

// interruptAdGuardHistory stops a history poll in progress and makes the
// poller read the schedule and connection again. Call it after a change has
// committed and before answering.
func (s *Server) interruptAdGuardHistory() {
	if s.AdGuardHistory != nil {
		s.AdGuardHistory.Interrupt()
	}
}

// newAdGuardHistoryPoller wires the poller to the store and the checker. It
// has no Fleet reference, so it cannot make a router call.
func newAdGuardHistoryPoller(db *store.DB, checker *integrations.AdGuardChecker, now func() time.Time) *integrations.AdGuardHistoryPoller {
	return &integrations.AdGuardHistoryPoller{
		Load: func(ctx context.Context) (integrations.AdGuardHistorySchedule, error) {
			setting, err := db.AdGuardHistorySetting(ctx)
			if err != nil || !setting.Enabled {
				return integrations.AdGuardHistorySchedule{}, err
			}
			config, err := db.LoadAdGuardConfig(ctx)
			if err != nil {
				return integrations.AdGuardHistorySchedule{}, err
			}
			// Hours are stored only for the server the schedule was turned on
			// for; a connection that is not it is not polled.
			if config != nil && (config.SourceID == "" || config.SourceID != setting.SourceID) {
				return integrations.AdGuardHistorySchedule{}, errors.New("the AdGuard Home connection is not the one history was turned on for")
			}
			return integrations.AdGuardHistorySchedule{Enabled: true, IntervalSeconds: setting.IntervalSeconds,
				Revision: setting.Revision, LastAttemptAt: setting.LastAttemptAt, LastOutcome: setting.LastOutcome, Config: config}, nil
		},
		Read: checker.ReadHistory,
		Record: func(ctx context.Context, revision, attemptedAt int64, read integrations.AdGuardHistoryRead) error {
			hours := make([]store.AdGuardHour, len(read.Hours))
			for i, h := range read.Hours {
				hours[i] = store.AdGuardHour{Hour: h.Hour, Queries: h.Queries, Blocked: h.Blocked}
			}
			_, err := db.RecordAdGuardHistoryPoll(ctx, revision, attemptedAt, read.Outcome, hours)
			return err
		},
		Now: now,
	}
}
