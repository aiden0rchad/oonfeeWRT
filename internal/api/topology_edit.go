package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// maxTopologyLayoutBody fits the largest layout the store accepts (1,000,000
// bytes of positions JSON) with its envelope and client formatting.
const maxTopologyLayoutBody = 2 << 20

// topologyLayoutRequest is a whole layout. positions is required: an omitted
// or null object is refused, and only {} restores the automatic placement. A
// position needs both coordinates; a missing one is never read as 0.
type topologyLayoutRequest struct {
	Mode      string                                     `json:"mode"`
	Revision  *int64                                     `json:"revision"`
	Positions *map[string]*topologyLayoutPositionRequest `json:"positions"`
}

type topologyLayoutPositionRequest struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
}

func (req topologyLayoutRequest) positions() (map[string]store.TopologyPosition, string) {
	if req.Positions == nil || *req.Positions == nil {
		return nil, "positions must be an object of node id to {x, y}; {} restores the automatic layout"
	}
	out := make(map[string]store.TopologyPosition, len(*req.Positions))
	for id, position := range *req.Positions {
		if position == nil || position.X == nil || position.Y == nil {
			return nil, "every position needs numeric x and y"
		}
		out[id] = store.TopologyPosition{X: *position.X, Y: *position.Y}
	}
	return out, ""
}

// handleTopologyLayout returns the one shared arrangement of a mode for this
// site (owner decision D28: per site, never per user).
func (s *Server) handleTopologyLayout(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	if !store.ValidTopologyLayoutMode(mode) {
		writeErr(w, http.StatusBadRequest, "mode must be current or history")
		return
	}
	layout, err := s.Store.TopologyLayout(r.Context(), mode)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the topology layout")
		return
	}
	writeJSON(w, http.StatusOK, layout)
}

// handleSaveTopologyLayout replaces the shared arrangement of one mode. The
// request names the revision it was made from; when someone else has saved
// since, nothing is written and 409 returns their layout, so the screen shows
// it and says the move was not saved. Appearance only: no router is involved.
func (s *Server) handleSaveTopologyLayout(w http.ResponseWriter, r *http.Request) {
	var req topologyLayoutRequest
	if !decodeJSONLimit(w, r, &req, maxTopologyLayoutBody) {
		return
	}
	if !store.ValidTopologyLayoutMode(req.Mode) {
		writeErr(w, http.StatusBadRequest, "mode must be current or history")
		return
	}
	if req.Revision == nil || *req.Revision < 0 {
		writeErr(w, http.StatusBadRequest, "revision must be the revision the layout was read at (0 for none)")
		return
	}
	positions, problem := req.positions()
	if problem != "" {
		writeErr(w, http.StatusBadRequest, problem)
		return
	}
	if err := store.ValidateTopologyLayout(positions); err != nil {
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrTopologyLayoutInvalid.Error()+": "))
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	layout, err := s.Store.SaveTopologyLayout(r.Context(), req.Mode, *req.Revision, positions,
		sess.username, s.now().UnixMilli())
	if errors.Is(err, store.ErrTopologyLayoutChanged) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"code":   "layout_changed",
			"error":  "someone else saved the shared layout after this one was read; nothing was saved",
			"layout": layout,
		})
		return
	}
	if errors.Is(err, store.ErrTopologyLayoutInvalid) {
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrTopologyLayoutInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save the topology layout")
		return
	}
	writeJSON(w, http.StatusOK, layout)
}

type topologyPinRequest struct {
	ChildID    string `json:"child_id"`
	ParentID   string `json:"parent_id"`
	ParentPort string `json:"parent_port"`
}

// handleSetTopologyPin records an operator's statement of where a node
// connects. It changes the current map's drawing only: it is never written
// into the observed intervals and never sent to a router. The store audits
// it, with who stated it, in the same transaction.
func (s *Server) handleSetTopologyPin(w http.ResponseWriter, r *http.Request) {
	var req topologyPinRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.ParentPort = strings.TrimSpace(req.ParentPort)
	if !store.ValidTopologyPinChild(req.ChildID) {
		writeErr(w, http.StatusBadRequest, "child_id must be device:<mac> or client:<mac> in lower-case colon form")
		return
	}
	if !store.ValidTopologyPinParent(req.ParentID) {
		writeErr(w, http.StatusBadRequest, "parent_id must be device:<mac> in lower-case colon form")
		return
	}
	if req.ChildID == req.ParentID {
		writeErr(w, http.StatusBadRequest, "a node cannot be pinned to itself")
		return
	}
	if !store.ValidTopologyPinPort(req.ParentPort) {
		writeErr(w, http.StatusBadRequest, "parent_port must be at most 32 letters, digits or . _ : @ + -")
		return
	}
	known, err := s.topologyPinRefsKnown(r, req.ChildID, req.ParentID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the inventory")
		return
	}
	if !known {
		writeCodedErr(w, http.StatusNotFound, "pin_unknown_node",
			"the parent must be an adopted device and the child an adopted device or a known client")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	pin, changed, err := s.Store.SetTopologyPin(r.Context(), model.TopologyPin{
		ChildNode: req.ChildID, ParentNode: req.ParentID, ParentPort: req.ParentPort,
		CreatedAt: s.now().UnixMilli(), CreatedBy: sess.username,
	}, sess.adminID)
	switch {
	case errors.Is(err, store.ErrTopologyPinCycle):
		writeCodedErr(w, http.StatusConflict, "pin_cycle",
			"other pins already place this parent under the child; remove one of them first")
		return
	case errors.Is(err, store.ErrTopologyPinLimit):
		writeCodedErr(w, http.StatusConflict, "pin_limit", err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save the pin")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pin": pin, "changed": changed})
}

// handleRemoveTopologyPin deletes a pin and audits who removed it. The request
// names the pin's created_at as read (?pinned_at=): a pin re-pinned since keeps
// its id, and is not removed on the strength of an older reading (409). The
// next read of the current map draws the routers' placement again.
func (s *Server) handleRemoveTopologyPin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	values := r.URL.Query()["pinned_at"]
	var pinnedAt int64
	if len(values) == 1 {
		pinnedAt, _ = strconv.ParseInt(values[0], 10, 64)
	}
	if pinnedAt <= 0 {
		writeErr(w, http.StatusBadRequest, "pinned_at must be the pin's created_at as read")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	pin, err := s.Store.RemoveTopologyPin(r.Context(), id, pinnedAt, sess.adminID, sess.username, s.now().UnixMilli())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "pin not found")
		return
	case errors.Is(err, store.ErrTopologyPinChanged):
		writeCodedErr(w, http.StatusConflict, "pin_changed",
			"someone changed this pin after it was read; nothing was removed")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not remove the pin")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": pin})
}

// topologyPinRefsKnown reports whether the parent is an adopted device and
// the child an adopted device or a client the controller has recorded.
func (s *Server) topologyPinRefsKnown(r *http.Request, child, parent string) (bool, error) {
	devices, err := s.Store.Devices(r.Context())
	if err != nil {
		return false, err
	}
	adopted := map[string]bool{}
	for _, device := range devices {
		if !device.Adopted() {
			continue
		}
		if mac, err := canonicalTopologyMAC(device.MAC); err == nil {
			adopted["device:"+mac] = true
		}
	}
	if !adopted[parent] {
		return false, nil
	}
	if mac, isClient := strings.CutPrefix(child, "client:"); isClient {
		clients, err := s.Store.ClientsByMACs(r.Context(), []string{mac})
		if err != nil {
			return false, err
		}
		for _, client := range clients {
			if known, err := canonicalTopologyMAC(client.MAC); err == nil && known == mac {
				return true, nil
			}
		}
		return false, nil
	}
	return adopted[child], nil
}
