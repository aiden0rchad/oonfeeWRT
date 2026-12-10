package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// WireGuard peers (Phase 33): what the polls last read through stock rpcd,
// each peer judged against the owner's opt-in stale threshold. Reading this
// contacts no router.

// WireGuardPeersResult is one device's polled WireGuard state.
//
// State is "not_read" (no current read: not adopted, paused, or not read
// since the controller started), "absent" (wg answered and lists no
// WireGuard interface), "no_peers" (interfaces, none with a peer), "peers",
// or "unavailable" (the read was refused, wg is not installed, the read
// failed, the router stopped answering, or the read is too old). Reason
// says why for not_read and unavailable. ReadAt is the last read the
// controller holds, in unix seconds; an unavailable state carries no
// interfaces, whatever an earlier read listed.
//
// The reasons are the controller's own sentences, never the router's
// output: wg's stderr is not passed through.
//
// RuleActive reports an enabled WireGuard stale-handshake rule on the
// device: until one exists no peer is judged by an alert and no handshake
// event is written.
type WireGuardPeersResult struct {
	DeviceID          int64  `json:"device_id"`
	DeviceName        string `json:"device_name"`
	DeviceMAC         string `json:"device_mac"`
	Paused            bool   `json:"paused"`
	State             string `json:"state"`
	Reason            string `json:"reason,omitempty"`
	ReadAt            *int64 `json:"read_at"`
	IntervalSeconds   int    `json:"interval_s"`
	StaleAfterSeconds int    `json:"stale_after_s"`
	// FreshForSeconds is how much longer this read may be shown as current,
	// counted on the controller when it answered, so a viewer counts down
	// the read's remaining life rather than a full window from receipt.
	// Zero unless State is peers, no_peers or absent.
	FreshForSeconds int                      `json:"fresh_for_s"`
	RuleActive      bool                     `json:"rule_active"`
	Interfaces      []WireGuardInterfaceView `json:"interfaces"`
}

// WireGuardInterfaceView is one WireGuard interface and its peers, by
// public key.
type WireGuardInterfaceView struct {
	Name  string              `json:"name"`
	Peers []WireGuardPeerView `json:"peers"`
}

// WireGuardPeerView is one peer as last read. Only its public key
// identifies it: no other key is read. LastHandshake is the router's unix
// seconds, null for "never" and "unavailable"; HandshakeAgeS is its age at
// the read, on the router's clock when that poll read it. RXBytes and
// TXBytes are wg's cumulative counters; the rates are the series SeriesKey
// names (wg_peer_rx_bps, wg_peer_tx_bps).
//
// Judgement is "off" (no threshold: never judged, because an idle peer does
// not handshake), "within", "past" (older than the threshold), "never" (no
// handshake since the peer was configured or the router restarted, with a
// threshold set) or "unknown" (handshake time not read, or the router's
// clock ahead of it); JudgementReason says it in words.
type WireGuardPeerView struct {
	PublicKey        string `json:"public_key"`
	HandshakeState   string `json:"handshake_state"`
	LastHandshake    *int64 `json:"last_handshake"`
	HandshakeAgeS    *int64 `json:"handshake_age_s"`
	RXBytes          *int64 `json:"rx_bytes"`
	TXBytes          *int64 `json:"tx_bytes"`
	SeriesKey        string `json:"series_key"`
	StaleAfterMin    *int   `json:"stale_after_min"`
	SettingRevision  int64  `json:"setting_revision"`
	SettingChangedAt *int64 `json:"setting_changed_at"`
	SettingChangedBy string `json:"setting_changed_by,omitempty"`
	Judgement        string `json:"judgement"`
	JudgementReason  string `json:"judgement_reason"`
}

// wireGuardClockSlack is how far a handshake may be ahead of the read on
// the router's clock before the age is not trusted: a handshake during the
// read itself, or a router clock read a moment before wg answered.
const wireGuardClockSlack = 120

// JudgeWireGuardPeer judges one peer of a read taken at readAt (controller
// unix seconds), with the router's clock offset when known, against a
// threshold in minutes (nil: off). It returns the judgement, its reason and
// the handshake's age at the read.
func JudgeWireGuardPeer(peer integrations.WireGuardPeer, staleAfterMin *int, readAt int64, routerClockOffset *int64) (string, string, *int64) {
	var age *int64
	if peer.HandshakeState == "observed" && peer.LastHandshake != nil {
		at := readAt
		if routerClockOffset != nil {
			at += *routerClockOffset
		}
		a := at - *peer.LastHandshake/1000
		if a < -wireGuardClockSlack {
			return "unknown", "The router's latest handshake time is ahead of when it was read, so its age cannot be judged; check the router's clock", nil
		}
		a = max(a, 0)
		age = &a
	}
	if staleAfterMin == nil {
		return "off", "No stale threshold is set, so this peer is never judged: a peer with no traffic does not handshake, and an old handshake can mean the tunnel is simply idle", age
	}
	limit := fmt.Sprintf("its threshold of %s", minutesWords(*staleAfterMin))
	switch {
	case peer.HandshakeState == "never":
		return "never", "No handshake since the peer was configured or the router restarted, so it is past " + limit, nil
	case age == nil:
		return "unknown", "The handshake time was not read, so it is not judged against " + limit, nil
	case *age > int64(*staleAfterMin)*60:
		return "past", "The latest handshake was older than " + limit + " when last read", age
	}
	return "within", "The latest handshake was within " + limit + " when last read", age
}

func minutesWords(m int) string {
	switch {
	case m%1440 == 0:
		return plural(m/1440, "day")
	case m%60 == 0:
		return plural(m/60, "hour")
	}
	return plural(m, "minute")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// WireGuardPeerViews joins a read's peers with the saved settings and
// judges each.
func WireGuardPeerViews(read *collector.WireGuardRead, readAt int64, settings map[store.WireGuardPeerKey]store.WireGuardPeerSetting) []WireGuardInterfaceView {
	out := []WireGuardInterfaceView{}
	for _, iface := range read.Interfaces {
		view := WireGuardInterfaceView{Name: iface.Name, Peers: []WireGuardPeerView{}}
		for _, peer := range iface.Peers {
			setting := settings[store.WireGuardPeerKey{Interface: iface.Name, PublicKey: peer.PublicKey}]
			judgement, reason, age := JudgeWireGuardPeer(peer, setting.StaleAfterMin, readAt, read.RouterClockOffset)
			p := WireGuardPeerView{PublicKey: peer.PublicKey, HandshakeState: peer.HandshakeState,
				HandshakeAgeS: age, RXBytes: peer.RXBytes, TXBytes: peer.TXBytes,
				SeriesKey:     iface.Name + " " + peer.PublicKey,
				StaleAfterMin: setting.StaleAfterMin, SettingRevision: setting.Revision,
				SettingChangedAt: setting.ChangedAt, SettingChangedBy: setting.ChangedBy,
				Judgement: judgement, JudgementReason: reason}
			if peer.LastHandshake != nil {
				s := *peer.LastHandshake / 1000
				p.LastHandshake = &s
			}
			view.Peers = append(view.Peers, p)
		}
		out = append(out, view)
	}
	return out
}

func (s *Server) wireGuardPeers(w http.ResponseWriter, r *http.Request, id int64) (*WireGuardPeersResult, bool) {
	if s.WireGuardPeers == nil {
		writeErr(w, http.StatusServiceUnavailable,
			"this controller has no fleet attached, so there is no WireGuard reading to report")
		return nil, false
	}
	res, err := s.WireGuardPeers(r.Context(), id)
	if errors.Is(err, ErrNoSuchDevice) {
		writeErr(w, http.StatusNotFound, "no such device")
		return nil, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	if res.Interfaces == nil {
		res.Interfaces = []WireGuardInterfaceView{}
	}
	return res, true
}

// handleWireGuardPeers serves GET /api/v1/devices/{id}/wireguard.
func (s *Server) handleWireGuardPeers(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	res, ok := s.wireGuardPeers(w, r, id)
	if !ok {
		return
	}
	// Who set a threshold is admin-only, as its audit event is.
	if !sessionHasRole(r.Context(), store.RoleAdmin) {
		for i := range res.Interfaces {
			for j := range res.Interfaces[i].Peers {
				res.Interfaces[i].Peers[j].SettingChangedBy = ""
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// handleSetWireGuardPeerSetting saves one peer's stale threshold, or turns
// it off. Owner only, as the alert rules are, since it changes what a rule
// decides. Controller-side only: no router is contacted. The peer must be
// one the latest current read lists.
func (s *Server) handleSetWireGuardPeerSetting(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var body struct {
		Interface     string `json:"interface"`
		PublicKey     string `json:"public_key"`
		StaleAfterMin *int   `json:"stale_after_min"`
		Revision      *int64 `json:"revision"`
		// Device is the device_mac the editor was opened with.
		Device *string `json:"device"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Revision == nil || body.Device == nil {
		writeErr(w, http.StatusBadRequest, "revision and device are required")
		return
	}
	res, ok := s.wireGuardPeers(w, r, id)
	if !ok {
		return
	}
	listed := false
	for _, iface := range res.Interfaces {
		if iface.Name == body.Interface && slices.ContainsFunc(iface.Peers, func(p WireGuardPeerView) bool { return p.PublicKey == body.PublicKey }) {
			listed = true
		}
	}
	if !listed {
		writeErr(w, http.StatusConflict, "the latest WireGuard read of this device does not list that peer; reload and try again")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	saved, changed, err := s.Store.SetWireGuardPeerSetting(r.Context(), accountActor(sess, r), id, *body.Device,
		store.WireGuardPeerKey{Interface: body.Interface, PublicKey: body.PublicKey}, *body.Revision, body.StaleAfterMin)
	switch {
	case errors.Is(err, store.ErrWireGuardPeerSettingChanged):
		writeErr(w, http.StatusConflict, "this peer's threshold was changed since this editor was opened; nothing "+
			"was changed. Review the current threshold and try again")
		return
	case errors.Is(err, store.ErrPortOrderDeviceReplaced):
		writeErr(w, http.StatusConflict, "this device was removed and another took its place since the editor was "+
			"opened; nothing was changed")
		return
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "no such device")
		return
	case errors.Is(err, store.ErrAccountActorInactive):
		writeErr(w, http.StatusForbidden, "only an enabled account can change a peer's threshold")
		return
	case errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only the owner can change a peer's threshold")
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "setting": saved})
}

// wireGuardStaleEvidence is a wireguard_stale rule's evidence: the device's
// current read, counting its peers that have a threshold and are past it or
// have never handshaken. Unknown while there is no current read, no peer
// with a threshold, or a thresholded peer that cannot be judged and none past.
func (s *Server) wireGuardStaleEvidence(ctx context.Context, deviceID int64, target string, now time.Time) (known bool, value float64, observedAt int64, maxAge int64, reason string) {
	const keep = "; existing incidents are not resolved"
	if s.WireGuardPeers == nil {
		return false, 0, 0, 0, "Polling is not active, so there is no current WireGuard read" + keep
	}
	res, err := s.WireGuardPeers(ctx, deviceID)
	if err != nil {
		return false, 0, 0, 0, "The device's WireGuard read could not be looked up" + keep
	}
	if !strings.EqualFold(res.DeviceMAC, target) {
		// The ID now names a different router than the rule was saved for.
		return false, 0, 0, 0, "The device this rule was saved for is not the one now under its ID" + keep
	}
	maxAge = int64(res.StaleAfterSeconds)
	switch {
	case res.State == "not_read" || res.State == "unavailable":
		return false, 0, 0, maxAge, "There is no current WireGuard read (" + strings.TrimSuffix(res.Reason, ".") + ")" + keep
	case res.ReadAt == nil || now.Unix()-*res.ReadAt > maxAge:
		return false, 0, 0, maxAge, "The device's last WireGuard read is not current" + keep
	}
	var past, unknown []string
	judged := 0
	for _, iface := range res.Interfaces {
		for _, p := range iface.Peers {
			if p.StaleAfterMin == nil {
				continue
			}
			judged++
			name := iface.Name + " " + p.PublicKey[:8] + "…"
			switch p.Judgement {
			case "past":
				past = append(past, fmt.Sprintf("%s (handshake %s old, threshold %s)", name,
					durationWords(*p.HandshakeAgeS), minutesWords(*p.StaleAfterMin)))
			case "never":
				past = append(past, fmt.Sprintf("%s (no handshake since configured, threshold %s)", name, minutesWords(*p.StaleAfterMin)))
			case "unknown":
				unknown = append(unknown, name)
			}
		}
	}
	switch {
	case judged == 0:
		return false, 0, 0, maxAge, "No peer of this device that the last read lists has a stale threshold, so none is judged; set one on the device's WireGuard tab" + keep
	case len(past) > 0:
		return true, float64(len(past)), *res.ReadAt, maxAge, "Handshake older than its threshold, which is not proof the tunnel is down: " + someOf(past, "; ")
	case len(unknown) > 0:
		return false, 0, 0, maxAge, "The handshake of " + someOf(unknown, ", ") + " cannot be judged" + keep
	}
	return true, 0, *res.ReadAt, maxAge, fmt.Sprintf("Every peer with a threshold (%d) handshook within it at the last read", judged)
}

// wireGuardReasonPeers is how many peers a stale-handshake reason names.
// A rule's reason is stored with the alert state, which refuses one over
// 512 bytes and with it the whole tick, so the list is bounded; the
// count (the evidence value) stays exact.
const wireGuardReasonPeers = 2

// someOf joins the first wireGuardReasonPeers items and says how many more.
func someOf(items []string, sep string) string {
	if len(items) <= wireGuardReasonPeers {
		return strings.Join(items, sep)
	}
	return strings.Join(items[:wireGuardReasonPeers], sep) + fmt.Sprintf(" and %d more", len(items)-wireGuardReasonPeers)
}

func durationWords(seconds int64) string {
	switch {
	case seconds < 120:
		return plural(int(seconds), "second")
	case seconds < 2*3600:
		return plural(int(seconds/60), "minute")
	case seconds < 2*86400:
		return plural(int(seconds/3600), "hour")
	}
	return plural(int(seconds/86400), "day")
}
