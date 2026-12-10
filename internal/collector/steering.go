package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The read of what usteer, the OpenWrt steering daemon, is doing (Phase 35,
// D36: read-only, on routers where the owner installed it). Nothing here
// installs, configures or writes to usteer.
//
// # Source
//
// Every name and shape below was checked against usteer's own source at
// commit 7532e1252fb937fe34b6da05e86fd34babd91ef5 (git.openwrt.org
// project/usteer.git), and the dump is identical in 7d2b17c (OpenWrt 23.05 and
// 24.10) and 1d6524c (25.12):
//
//   - ubus.c registers one object, "usteer". local_info and remote_info are
//     UBUS_METHOD_NOARG and only dump state (usteer_dump_node). The other
//     methods either change usteer (set_config, update_config, set_node_data,
//     delete_node_data) or list per-client detail, and the ACL grants none.
//   - A local node is named after the hostapd object it wraps
//     ("hostapd.wlan0", local_node.c usteer_register_node); a remote one is
//     "<peer address>#<the peer's node name>" (remote.c interface_get_node).
//   - load is the channel-busy percentage as an exponential moving average
//     (nl80211.c), 0 until two surveys were taken. noise is dBm, 0 until a
//     survey reported one. max_assoc 0 means no limit is configured.
//   - roam_events is counted on REMOTE nodes only: source when a client
//     arrives here from that peer (local_node.c), target when a client that
//     was here turns up on that peer (remote.c). A local node's pair stays 0.
//
// # Absent is an answer
//
// uhttpd resolves the object before it asks rpcd about the ACL, and answers a
// missing one with JSON-RPC -32000 (uh_ubus_handle_request_object). So a
// router where usteer is not running answers -32000 whether or not the
// session is granted, which is how "not running" is told apart from a refused
// or failed read. It cannot tell "not installed" from "installed and
// stopped": both leave no object.

// SteeringReadInterval is how often a full poll carries the usteer reads. Each
// read costs up to three requests on top of the poll's one (the access checks,
// then each granted dump on its own), which the idle budget of one request a
// minute does not cover (docs/DEVICE-BUDGET.md); every 15 minutes keeps the
// overhead to 0.2 requests a minute. The counters are cumulative and nothing
// is decided from them, so an older reading loses nothing.
const SteeringReadInterval = 15 * time.Minute

// The usteer reads run after the poll's batch has answered, never inside it:
// uhttpd runs a batch serially and waits its whole script timeout for an
// object that does not reply, so a hung usteer in the main batch would cost
// the poll every other reading. For the same reason each dump is its own
// request with its own deadline, so a hung local_info cannot cost
// remote_info.
const (
	steeringAccessTimeout = 2 * time.Second
	steeringDumpTimeout   = 2 * time.Second
)

// SteeringNode is one access point as usteer reported it.
type SteeringNode struct {
	// Name is usteer's own node name, unchanged.
	Name string
	// Peer is the address usteer heard a remote node from; empty for a local
	// node and for a remote name not in usteer's "<address>#<name>" form.
	Peer string
	// Iface is the interface the node wraps, from a "hostapd.<iface>" name;
	// empty when the name is not in that form.
	Iface    string
	BSSID    string
	SSID     string
	FreqMHz  int64
	Assoc    int64
	MaxAssoc int64
	NoiseDBm int64
	LoadPct  int64
	// RoamsIn and RoamsOut are roam_events.source and .target: clients that
	// arrived here from this remote node, and clients that left here for it.
	RoamsIn  int64
	RoamsOut int64
}

// SteeringPart is the outcome of one of the two reads.
type SteeringPart struct {
	Asked bool
	// Nodes is non-nil exactly when the read answered and decoded; an empty
	// slice is an answer with no node in it.
	Nodes []SteeringNode
	// NotRegistered is uhttpd's -32000: no usteer object on the router.
	NotRegistered bool
	// Cause and Err describe any other failure.
	Cause DegradationCause
	Err   string
}

// Answered reports whether the read came back with nodes (possibly none).
func (p SteeringPart) Answered() bool { return p.Nodes != nil }

// SteeringRead is one poll's usteer reads. Nil on a Snapshot means the poll
// did not ask.
type SteeringRead struct {
	Local  SteeringPart
	Remote SteeringPart
}

// NotRunning is true when every read was answered "no such object": usteer
// is not running on the router (not installed, or stopped).
func (r SteeringRead) NotRunning() bool {
	return r.Local.NotRegistered && r.Remote.NotRegistered
}

const (
	steeringLocal  = "local"
	steeringRemote = "remote"
)

func steeringCalls() []call {
	return []call{
		{inv: ubus.Invocation{Object: "usteer", Method: "local_info"},
			decode: decodeSteering(steeringLocal), steering: steeringLocal, optional: true},
		{inv: ubus.Invocation{Object: "usteer", Method: "remote_info"},
			decode: decodeSteering(steeringRemote), steering: steeringRemote, optional: true},
	}
}

// takeSteering is the cadence gate and attempt stamp, as takeLogs is: a
// failed attempt still waits a whole interval.
func (p *poller) takeSteering() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.c.now()
	elapsed := now.Sub(p.steeringAt)
	if !p.steeringAt.IsZero() && elapsed >= 0 && elapsed < SteeringReadInterval {
		return false
	}
	p.steeringAt = now
	return true
}

// readSteering first asks, in one batch, whether this session is granted each
// dump, and then sends only the granted dumps, each in its own request. A read
// that does not answer is recorded as failed, so the held reading is replaced
// by "no answer in time" rather than kept looking fresh.
//
// The access check comes first, and is awaited, because uhttpd answers a
// missing object with -32000 before it asks about the ACL: without it a router
// whose grant was taken away and whose usteer is stopped would read "not
// running" when the truth is "not allowed". It also keeps the controller from
// sending a method it has not been shown to hold.
func (p *poller) readSteering(ctx context.Context, c *ubus.Client, snap *Snapshot) {
	calls := steeringCalls()
	checks := make([]ubus.Invocation, len(calls))
	for i, spec := range calls {
		checks[i] = ubus.Invocation{Object: "session", Method: "access", Args: map[string]any{
			"scope": "ubus", "object": spec.inv.Object, "function": spec.inv.Method,
		}}
		snap.steeringPart(spec.steering).Asked = true
	}
	fail := func(spec call, err error, status ubus.Status, cause DegradationCause) {
		part := snap.steeringPart(spec.steering)
		part.Cause, part.Err = cause, err.Error()
		snap.Degraded = append(snap.Degraded, Degradation{
			Object: spec.inv.Object, Method: spec.inv.Method, Target: degradationTarget(spec.inv),
			Status: status, Cause: cause, Err: err.Error(), Permanent: ubus.IsPermanent(err),
		})
	}
	actx, cancel := context.WithTimeout(ctx, steeringAccessTimeout)
	access, err := c.Batch(actx, checks)
	cancel()
	if err == nil && len(access) != len(checks) {
		err = fmt.Errorf("collector: device returned %d results for %d usteer access checks", len(access), len(checks))
	}
	// The token the checks answered for. Batch re-logs in and resends once if
	// a session died; a dump sent or answered on another token was never
	// checked, so it is discarded and the next read checks again. rpcd still
	// enforces the ACL on the router either way.
	checked := c.Session()
	rotated := func(spec call) bool {
		if c.Session() == checked {
			return false
		}
		fail(spec, fmt.Errorf("the session changed after its usteer access was checked"), 0, CausePermission)
		return true
	}
	for i, spec := range calls {
		if err != nil {
			fail(spec, fmt.Errorf("session.access: %w", err), 0, degradationCause(err, 0))
			continue
		}
		if access[i].Err != nil {
			fail(spec, fmt.Errorf("session.access: %w", access[i].Err), access[i].Status,
				degradationCause(access[i].Err, access[i].Status))
			continue
		}
		granted, gerr := accessAnswer(access[i].Data)
		if gerr != nil {
			// Not an answer either way: a failed check, not a denial.
			fail(spec, fmt.Errorf("session.access: %w", gerr), 0, CauseDecode)
			continue
		}
		if !granted {
			fail(spec, fmt.Errorf("this session is not granted usteer.%s", spec.inv.Method), 0, CausePermission)
			continue
		}
		if rotated(spec) {
			continue
		}
		dctx, cancel := context.WithTimeout(ctx, steeringDumpTimeout)
		results, err := c.Batch(dctx, []ubus.Invocation{spec.inv})
		cancel()
		if rotated(spec) {
			continue
		}
		var res ubus.Result
		switch {
		case err != nil:
			res.Err = err
		case len(results) != 1:
			res.Err = fmt.Errorf("collector: device returned %d results for one usteer call", len(results))
		default:
			res = results[0]
		}
		if res.Err != nil {
			cause := degradationCause(res.Err, res.Status)
			if !snap.steeringFailed(spec.steering, res.Err, cause) {
				fail(spec, res.Err, res.Status, cause)
			}
			continue
		}
		if derr := spec.decode(res.Data, snap); derr != nil {
			snap.Degraded = append(snap.Degraded, Degradation{
				Object: spec.inv.Object, Method: spec.inv.Method, Target: degradationTarget(spec.inv),
				Cause: CauseDecode, Err: fmt.Sprintf("decode: %v", derr),
			})
		}
	}
}

// accessAnswer reads session.access's reply. Only an explicit boolean is an
// answer: an empty reply, {} or {"access": null} is a failed check.
func accessAnswer(data []byte) (bool, error) {
	var answer struct {
		Access *bool `json:"access"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return false, err
	}
	if answer.Access == nil {
		return false, fmt.Errorf("reply has no access boolean")
	}
	return *answer.Access, nil
}

func (s *Snapshot) steeringPart(which string) *SteeringPart {
	if s.Steering == nil {
		s.Steering = &SteeringRead{}
	}
	if which == steeringLocal {
		return &s.Steering.Local
	}
	return &s.Steering.Remote
}

// steeringFailed records one read's failure. It reports true when the
// failure is the "no such object" answer, which is not a degradation.
func (s *Snapshot) steeringFailed(which string, err error, cause DegradationCause) bool {
	part := s.steeringPart(which)
	if ubus.IsObjectNotFound(err) {
		part.NotRegistered = true
		return true
	}
	part.Cause, part.Err = cause, err.Error()
	return false
}

// steeringNodeJSON is usteer_dump_node's table. Pointers keep a field the
// reply left out apart from a reported zero; the source always writes all of
// them, so a missing one makes the node undecodable rather than guessed.
type steeringNodeJSON struct {
	BSSID      *string `json:"bssid"`
	SSID       *string `json:"ssid"`
	Freq       *int64  `json:"freq"`
	NAssoc     *int64  `json:"n_assoc"`
	Noise      *int64  `json:"noise"`
	Load       *int64  `json:"load"`
	MaxAssoc   *int64  `json:"max_assoc"`
	RoamEvents *struct {
		Source *int64 `json:"source"`
		Target *int64 `json:"target"`
	} `json:"roam_events"`
}

func decodeSteering(which string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		nodes, err := decodeSteeringNodes(raw, which == steeringRemote)
		if err != nil {
			part := s.steeringPart(which)
			part.Cause, part.Err = CauseDecode, fmt.Sprintf("decode: %v", err)
			return err
		}
		s.steeringPart(which).Nodes = nodes
		return nil
	}
}

func decodeSteeringNodes(raw json.RawMessage, remote bool) ([]SteeringNode, error) {
	var byName map[string]steeringNodeJSON
	// A method that returns nothing (no node yet) reaches here as no payload.
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &byName); err != nil {
			return nil, err
		}
	}
	out := make([]SteeringNode, 0, len(byName))
	for name, v := range byName {
		if v.BSSID == nil || v.SSID == nil || v.Freq == nil || v.NAssoc == nil ||
			v.Noise == nil || v.Load == nil || v.MaxAssoc == nil ||
			v.RoamEvents == nil || v.RoamEvents.Source == nil || v.RoamEvents.Target == nil {
			return nil, fmt.Errorf("node %q lacks a field usteer always writes", name)
		}
		n := SteeringNode{
			Name: name, BSSID: strings.ToLower(*v.BSSID), SSID: *v.SSID,
			FreqMHz: *v.Freq, Assoc: *v.NAssoc, MaxAssoc: *v.MaxAssoc,
			NoiseDBm: *v.Noise, LoadPct: *v.Load,
			RoamsIn: *v.RoamEvents.Source, RoamsOut: *v.RoamEvents.Target,
		}
		local := name
		if remote {
			if peer, rest, ok := strings.Cut(name, "#"); ok {
				n.Peer, local = peer, rest
			} else {
				local = ""
			}
		}
		if iface, ok := strings.CutPrefix(local, "hostapd."); ok && iface != "" {
			n.Iface = iface
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
