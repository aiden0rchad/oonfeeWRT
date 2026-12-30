package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

type AdGuardChecker interface {
	Check(context.Context, integrations.AdGuardConfig) integrations.AdGuardResult
}

type WireGuardReader interface {
	ReadWireGuard(context.Context, int64) (integrations.WireGuardResult, error)
}

// adGuardConfigView is the saved connection without its password. Revision
// is the AdGuard Home settings revision (the history schedule's) it was read
// at; a save or removal must send it back.
type adGuardConfigView struct {
	Configured     bool   `json:"configured"`
	URL            string `json:"url"`
	Username       string `json:"username"`
	HasPassword    bool   `json:"has_password"`
	TLSFingerprint string `json:"tls_fingerprint"`
	Revision       int64  `json:"revision"`
}

func viewAdGuard(config *integrations.AdGuardConfig, revision int64) adGuardConfigView {
	if config == nil {
		return adGuardConfigView{Revision: revision}
	}
	return adGuardConfigView{Configured: true, URL: config.URL, Username: config.Username, HasPassword: config.Password != "",
		TLSFingerprint: config.TLSFingerprint, Revision: revision}
}

func (s *Server) handleAdGuardConfig(w http.ResponseWriter, r *http.Request) {
	// The revision is read before the connection: if a change lands between
	// the two reads, the form pairs the newer connection with the older
	// revision and its save is refused, never the reverse.
	setting, err := s.Store.AdGuardHistorySetting(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the AdGuard Home settings revision")
		return
	}
	config, err := s.Store.LoadAdGuardConfig(r.Context())
	if err != nil {
		// The revision read with the failed connection, so the Owner can
		// remove this connection, and only this one: a replacement saved
		// since advances the revision and refuses the removal.
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "the integration configuration could not be read or decrypted", "revision": setting.Revision})
		return
	}
	writeJSON(w, http.StatusOK, viewAdGuard(config, setting.Revision))
}

const adGuardConnectionChangedMessage = "the AdGuard Home connection or history schedule was changed since this form was opened; nothing was changed. Review the current settings and try again"

func (s *Server) handleSaveAdGuard(w http.ResponseWriter, r *http.Request) {
	var request struct {
		URL            string  `json:"url"`
		Username       string  `json:"username"`
		Password       *string `json:"password"`
		TLSFingerprint string  `json:"tls_fingerprint"`
		Revision       *int64  `json:"revision"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Revision == nil {
		writeErr(w, http.StatusBadRequest, "revision is required")
		return
	}
	config := integrations.AdGuardConfig{URL: request.URL, Username: request.Username, TLSFingerprint: request.TLSFingerprint}
	if request.Password != nil {
		config.Password = *request.Password
	}
	if err := config.Normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.lockSiteMutation(w, r) {
		return
	}
	defer s.siteMu.Unlock()
	before, err := s.Store.LoadAdGuardConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the previous integration configuration could not be decrypted; remove it before replacing it")
		return
	}
	// A form opened before a change is refused as stale before anything in
	// it is judged, so it is always answered 409 and refreshed. The store
	// checks the revision again in its write transaction.
	if setting, err := s.Store.AdGuardHistorySetting(r.Context()); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the AdGuard Home settings revision")
		return
	} else if setting.Revision != *request.Revision {
		writeErr(w, http.StatusConflict, adGuardConnectionChangedMessage)
		return
	}
	if request.Password == nil {
		if before == nil || config.URL != before.URL || config.Username != before.Username || config.TLSFingerprint != before.TLSFingerprint {
			writeErr(w, http.StatusBadRequest, "explicitly provide the password (including an intentional empty value) when creating a connection or changing its server, username, or certificate pin")
			return
		}
		config.Password = before.Password
	}
	session, _ := sessionFrom(r.Context())
	err = s.Store.SaveAdGuardConfig(r.Context(), config, session.username, *request.Revision)
	if errors.Is(err, store.ErrAdGuardConnectionChanged) {
		writeErr(w, http.StatusConflict, adGuardConnectionChangedMessage)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "the integration configuration could not be encrypted, saved, or audited")
		return
	}
	s.interruptAdGuardHistory()
	// The answer carries the new revision, for the next change.
	s.handleAdGuardConfig(w, r)
}

// handleDeleteAdGuard removes the connection. ?revision= is the one the
// owner's form was opened with, from the connection or the history view.
func (s *Server) handleDeleteAdGuard(w http.ResponseWriter, r *http.Request) {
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
	err = s.Store.DeleteAdGuardConfig(r.Context(), session.username, revision)
	if errors.Is(err, store.ErrAdGuardConnectionChanged) {
		writeErr(w, http.StatusConflict, adGuardConnectionChangedMessage)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "the integration configuration could not be removed or audited")
		return
	}
	s.interruptAdGuardHistory()
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleAdGuardCheck(w http.ResponseWriter, r *http.Request) {
	config, err := s.Store.LoadAdGuardConfig(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the integration configuration could not be read or decrypted")
		return
	}
	if config == nil {
		writeErr(w, http.StatusConflict, "configure an AdGuard Home connection before checking it")
		return
	}
	if s.AdGuardChecker == nil {
		writeErr(w, http.StatusServiceUnavailable, "AdGuard Home checks are unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.AdGuardChecker.Check(r.Context(), *config))
}

func (s *Server) handleWireGuardCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	device, err := s.Store.DeviceByID(r.Context(), id)
	if handleStoreErr(w, err, "device") {
		return
	}
	if !device.Adopted() {
		writeErr(w, http.StatusConflict, "complete device adoption before checking WireGuard")
		return
	}
	if s.WireGuard == nil {
		writeJSON(w, http.StatusOK, integrations.WireGuardUnavailable(id, "The router's read-only integration channel is unavailable. No installation or permission change was attempted."))
		return
	}
	result, err := s.WireGuard.ReadWireGuard(r.Context(), id)
	if err != nil {
		result = integrations.WireGuardUnavailable(id, "WireGuard evidence could not be read from the selected router.")
	}
	result.DeviceID = id
	writeJSON(w, http.StatusOK, result)
}
