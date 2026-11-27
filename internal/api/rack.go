package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// rackRequest is a whole rack as an operator entered it. Every field is
// required, so a client that left one out never saves a zero by accident.
type rackRequest struct {
	Revision *int64             `json:"revision"`
	Name     *string            `json:"name"`
	HeightU  *int               `json:"height_u"`
	Slots    *[]rackSlotRequest `json:"slots"`
}

type rackSlotRequest struct {
	NodeID    string `json:"node_id"`
	PositionU *int   `json:"position_u"`
	HeightU   *int   `json:"height_u"`
}

// handleRack returns the site's one rack record (Phase 39): the same for every
// account. It reads only the controller's database. With ?proposals=1 it adds
// "proposals", the proposed cabling (Phase 40), worked out only when asked:
// the measured cables in the rack with a port fault and why no move is
// proposed, never stored and never sent to a router.
func (s *Server) handleRack(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	values, asked := query["proposals"]
	if err != nil || asked && (len(values) != 1 || values[0] != "1") {
		writeErr(w, http.StatusBadRequest, "proposals must be 1, or left out")
		return
	}
	layout, err := s.Store.RackLayout(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the rack")
		return
	}
	if !asked {
		writeJSON(w, http.StatusOK, layout)
		return
	}
	// It reads the whole current topology, so it waits its turn like a topology read.
	if !s.beginTopologyRead(w) {
		return
	}
	defer s.topologyMu.Unlock()
	proposals, err := s.rackCabling(r.Context(), layout.Rack)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not work out the proposed cabling")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		store.RackLayout
		Proposals cablingView `json:"proposals"`
	}{layout, proposals})
}

// handleSaveRack replaces the site's rack with what an operator entered, after
// checking it: no overlapping slots, nothing past the top or bottom of the
// rack, a device in at most one slot, and every new slot an adopted device.
// The request names the revision it was made from; when someone else has
// saved since, nothing is written and 409 returns their rack. The store
// audits the change in the same transaction. No router is involved.
func (s *Server) handleSaveRack(w http.ResponseWriter, r *http.Request) {
	// Go's decoder turns malformed UTF-8 and an unpaired \uD800-style escape into U+FFFD, so the name stored would
	// not be the one sent. Both are refused, as the editor refuses them; a U+FFFD the client really sent is kept.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil || !utf8.Valid(body) {
		writeCodedErr(w, http.StatusBadRequest, "invalid_request", "malformed request body: it must be valid UTF-8 JSON")
		return
	}
	// The raw name token, as the strict decode below will take it (the last of duplicate keys, as Go does).
	var token struct {
		Name json.RawMessage `json:"name"`
	}
	if json.Unmarshal(body, &token) == nil && unpairedSurrogate(token.Name) {
		writeCodedErr(w, http.StatusBadRequest, "rack_invalid", "the rack name holds an unpaired UTF-16 surrogate escape")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req rackRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Revision == nil || *req.Revision < 0 || req.Name == nil || req.HeightU == nil || req.Slots == nil {
		writeErr(w, http.StatusBadRequest, "revision, name, height_u and slots are required; slots is a list, empty for an empty rack")
		return
	}
	slots := make([]store.RackSlotInput, 0, len(*req.Slots))
	for _, slot := range *req.Slots {
		if slot.PositionU == nil || slot.HeightU == nil {
			writeErr(w, http.StatusBadRequest, "every slot needs node_id, position_u and height_u")
			return
		}
		slots = append(slots, store.RackSlotInput{NodeID: slot.NodeID, PositionU: *slot.PositionU, HeightU: *slot.HeightU})
	}
	if err := store.ValidateRack(*req.Name, *req.HeightU, slots); err != nil {
		writeCodedErr(w, http.StatusBadRequest, "rack_invalid", rackProblem(err))
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	layout, changed, err := s.Store.SaveRackLayout(r.Context(), accountActor(sess, r), *req.Revision, *req.Name, *req.HeightU,
		slots, s.now().UnixMilli())
	s.writeRackResult(w, layout, changed, err)
}

// handleRemoveRack removes the site's rack (?revision=, as read), audited.
// The drawing then says no rack has been entered.
func (s *Server) handleRemoveRack(w http.ResponseWriter, r *http.Request) {
	values, exists := r.URL.Query()["revision"]
	revision, err := int64(0), error(nil)
	if exists && len(values) == 1 {
		revision, err = strconv.ParseInt(values[0], 10, 64)
	}
	if !exists || len(values) != 1 || err != nil || revision < 1 {
		writeErr(w, http.StatusBadRequest, "revision must be the rack's revision as read")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	layout, changed, err := s.Store.RemoveRackLayout(r.Context(), accountActor(sess, r), revision, s.now().UnixMilli())
	s.writeRackResult(w, layout, changed, err)
}

func (s *Server) writeRackResult(w http.ResponseWriter, layout store.RackLayout, changed bool, err error) {
	switch {
	case errors.Is(err, store.ErrRackLayoutChanged):
		writeJSON(w, http.StatusConflict, map[string]any{
			"code":   "rack_changed",
			"error":  "someone else changed the rack after this one was read; nothing was saved",
			"layout": layout,
		})
	case errors.Is(err, store.ErrRackDeviceNotAdopted):
		writeCodedErr(w, http.StatusBadRequest, "rack_device_not_adopted",
			"a new slot names a device that is not adopted: "+strings.TrimPrefix(err.Error(), store.ErrRackDeviceNotAdopted.Error()+": "))
	case errors.Is(err, store.ErrRackLayoutInvalid):
		writeCodedErr(w, http.StatusBadRequest, "rack_invalid", rackProblem(err))
	case errors.Is(err, store.ErrAccountActorInactive) || errors.Is(err, store.ErrRackActorForbidden):
		writeErr(w, http.StatusForbidden, "only an enabled operator, admin or owner can change the rack")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save the rack")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"layout": layout, "changed": changed})
	}
}

func rackProblem(err error) string {
	return strings.TrimPrefix(err.Error(), store.ErrRackLayoutInvalid.Error()+": ")
}

// unpairedSurrogate reports whether a raw JSON string token has a \uD800-\uDFFF
// escape that is not a high surrogate followed at once by a low one.
func unpairedSurrogate(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		if raw[i+1] != 'u' {
			i++ // \" \\ \n and the like: skip the escaped byte
			continue
		}
		first, ok := decodeHex4(raw[i+2:])
		if !ok {
			return false // malformed: the strict decode refuses it
		}
		switch {
		case first >= 0xdc00 && first <= 0xdfff:
			return true
		case first >= 0xd800 && first <= 0xdbff:
			j := i + 6
			if j+1 >= len(raw) || raw[j] != '\\' || raw[j+1] != 'u' {
				return true
			}
			second, ok := decodeHex4(raw[j+2:])
			if !ok || second < 0xdc00 || second > 0xdfff {
				return true
			}
			i = j + 5
		default:
			i += 5
		}
	}
	return false
}
