package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// snmpTargetView is a saved target and its latest reading. The community is
// never in it.
type snmpTargetView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Enabled   bool   `json:"enabled"`
	Readable  bool   `json:"readable"`
	Revision  int64  `json:"revision"`
	ChangedAt int64  `json:"changed_at"`
	ChangedBy string `json:"changed_by"`
	// State is off, waiting (no attempt yet), ok or failing.
	State       string                    `json:"state"`
	AttemptedAt *int64                    `json:"attempted_at"`
	Error       string                    `json:"error,omitempty"`
	Reading     *integrations.SNMPReading `json:"reading"`
}

func (s *Server) handleSNMP(w http.ResponseWriter, r *http.Request) {
	targets, err := s.Store.SNMPTargets(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the SNMP targets")
		return
	}
	views := []snmpTargetView{}
	for _, target := range targets {
		view := snmpTargetView{ID: target.ID, Enabled: target.Enabled, Revision: target.Revision,
			ChangedAt: target.ChangedAt * 1000, ChangedBy: target.ChangedBy, State: "off"}
		if target.Config != nil {
			view.Readable = true
			view.Name, view.Host, view.Port = target.Config.Name, target.Config.Host, target.Config.Port
		}
		if target.Enabled {
			view.State = "waiting"
			if s.SNMP != nil {
				if status, ok := s.SNMP.Status(target.ID, target.Revision); ok {
					view.State, view.Error, view.Reading = "ok", status.Error, status.Reading
					view.AttemptedAt = &status.AttemptedAt
					if status.Error != "" {
						view.State = "failing"
					}
				}
			}
		}
		views = append(views, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": views, "max_targets": integrations.MaxSNMPTargets,
		"interval_s": int(integrations.SNMPInterval.Seconds())})
}

type snmpTargetRequest struct {
	Name      string  `json:"name"`
	Host      string  `json:"host"`
	Port      int     `json:"port"`
	Community *string `json:"community"`
	Enabled   *bool   `json:"enabled"`
	Revision  *int64  `json:"revision"`
}

const snmpTargetChangedMessage = "this SNMP device was changed or removed since the form was opened; nothing was changed. Review it and try again"

func (s *Server) handleAddSNMP(w http.ResponseWriter, r *http.Request) {
	var request snmpTargetRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Community == nil || request.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "community and enabled are required")
		return
	}
	config := integrations.SNMPConfig{Name: request.Name, Host: request.Host, Port: request.Port, Community: *request.Community}
	if err := config.Normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.lockSiteMutation(w, r) {
		return
	}
	defer s.siteMu.Unlock()
	session, _ := sessionFrom(r.Context())
	_, err := s.Store.AddSNMPTarget(r.Context(), config, *request.Enabled, session.username)
	if errors.Is(err, store.ErrSNMPTargetLimit) {
		writeErr(w, http.StatusConflict, "at most "+strconv.Itoa(integrations.MaxSNMPTargets)+" SNMP devices can be saved")
		return
	}
	s.finishSNMPChange(w, r, err)
}

func (s *Server) handleSaveSNMP(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var request snmpTargetRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Revision == nil || request.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "revision and enabled are required")
		return
	}
	if !s.lockSiteMutation(w, r) {
		return
	}
	defer s.siteMu.Unlock()
	targets, err := s.Store.SNMPTargets(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the SNMP targets")
		return
	}
	var before *store.SNMPTarget
	for i := range targets {
		if targets[i].ID == id {
			before = &targets[i]
		}
	}
	if before == nil || before.Revision != *request.Revision {
		writeErr(w, http.StatusConflict, snmpTargetChangedMessage)
		return
	}
	config := integrations.SNMPConfig{Name: request.Name, Host: request.Host, Port: request.Port}
	// A saved community is reused only for the address it was given for: it
	// must not be sent to a new address the owner did not type it for.
	if request.Community != nil {
		config.Community = *request.Community
	} else if before.Config != nil {
		config.Community = before.Config.Community
	}
	if err := config.Normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if request.Community == nil && (before.Config == nil || config.Host != before.Config.Host || config.Port != before.Config.Port) {
		writeErr(w, http.StatusBadRequest, "enter the community again when changing the address or port")
		return
	}
	session, _ := sessionFrom(r.Context())
	s.finishSNMPChange(w, r, s.Store.SaveSNMPTarget(r.Context(), id, *request.Revision, config, *request.Enabled, session.username))
}

func (s *Server) handleDeleteSNMP(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "revision is required")
		return
	}
	if !s.lockSiteMutation(w, r) {
		return
	}
	defer s.siteMu.Unlock()
	session, _ := sessionFrom(r.Context())
	s.finishSNMPChange(w, r, s.Store.DeleteSNMPTarget(r.Context(), id, revision, session.username))
}

// finishSNMPChange answers a change with the list as it now is and has the
// poller start over with it.
func (s *Server) finishSNMPChange(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrSNMPTargetChanged) {
		writeErr(w, http.StatusConflict, snmpTargetChangedMessage)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "the SNMP device could not be encrypted, saved, or audited")
		return
	}
	if s.SNMP != nil {
		s.SNMP.Interrupt()
	}
	s.handleSNMP(w, r)
}

// newSNMPPoller wires the poller to the store. It has no Fleet reference, so
// it cannot make a router call.
func newSNMPPoller(db *store.DB, reader *integrations.SNMPReader) *integrations.SNMPPoller {
	return &integrations.SNMPPoller{
		Load: func(ctx context.Context) ([]integrations.SNMPTarget, error) {
			targets, err := db.SNMPTargets(ctx)
			if err != nil {
				return nil, err
			}
			out := []integrations.SNMPTarget{}
			for _, target := range targets {
				if target.Enabled && target.Config != nil {
					out = append(out, integrations.SNMPTarget{ID: target.ID, Revision: target.Revision, Config: *target.Config})
				}
			}
			return out, nil
		},
		Read: reader.Read,
	}
}
