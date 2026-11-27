package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// WireGuard peers (Phase 33), read-only. Every WireGuardInterval a full poll
// carries stock rpcd file.exec calls of three command lines, inside its
// existing batch:
//
//	/usr/bin/wg show interfaces
//	/usr/bin/wg show all latest-handshakes
//	/usr/bin/wg show all transfer
//	/usr/bin/wg show interfaces   (again, last)
//
// The interface list is read on both sides of the other two: an interface
// removed or added while they ran would otherwise turn its peers into "no
// peers" or leave them out, and a list that changed makes the read
// unavailable.
//
// The three lines are the controller ACL's only wg grants, exact lines, because rpcd
// matches an exec ACL entry against the executable and its arguments joined
// by single spaces with an fnmatch in which '*' crosses spaces: a wildcard
// would also grant `dump` or `private-key`. OpenWrt's wireguard-tools installs
// wg at /usr/bin/wg on every release since 23.05. Sources and line numbers:
// phase-33/refs/SOURCES.md. Nothing else of wg is read: no private or
// preshared key can reach the controller, because the three commands never
// print one.
//
// The outcome is one of four states. "No WireGuard on this router" (wg
// answered and lists no interface), "no peers" (interfaces, none with a
// peer) and the peer list are findings. Everything else is "unavailable"
// with a reason: the read refused by the access list, wg not installed
// (rpcd answers NOT_FOUND before it checks the ACL), a failed or partial
// read, or output that does not parse. A missing wg is not "no WireGuard":
// kmod-wireguard without wireguard-tools is still a WireGuard router.
//
// # Cost
//
// Four process spawns, so on the slow interval DEVICE-BUDGET gives
// file.exec, not every poll. A router without wg costs four stat calls in
// rpcd every interval and no spawn.

// WireGuardCommand is the wg binary the grant names.
const WireGuardCommand = "/usr/bin/wg"

// WireGuardInterval is how often a full poll carries the WireGuard reads.
const WireGuardInterval = 5 * time.Minute

// WireGuardStaleAfter is how old a WireGuard read may be before neither the
// peers view nor the stale-handshake alert uses it: two missed read
// intervals plus the longest backed-off poll.
const WireGuardStaleAfter = 2*WireGuardInterval + DefaultMaxInterval

// WireGuardState is what one read found.
type WireGuardState string

const (
	// WireGuardAbsent: wg answered and lists no WireGuard interface.
	WireGuardAbsent WireGuardState = "absent"
	// WireGuardNoPeers: interfaces, none with a configured peer.
	WireGuardNoPeers WireGuardState = "no_peers"
	// WireGuardPeers: at least one peer.
	WireGuardPeers WireGuardState = "peers"
	// WireGuardUnavailable: the read failed; Reason says why.
	WireGuardUnavailable WireGuardState = "unavailable"
)

// WireGuardRead is one poll's WireGuard reading. Interfaces hold public
// keys, handshake times and byte counters only (integrations.ParseWireGuard
// accepts nothing else).
type WireGuardRead struct {
	State      WireGuardState
	Reason     string
	Cause      DegradationCause
	Interfaces []integrations.WireGuardInterface
	// RouterClockOffset is the router's clock minus the controller's, in
	// seconds, when the same poll read the router's clock; handshake times
	// are the router's, so a handshake age is judged on its clock.
	RouterClockOffset *int64
	// BootID is the kernel boot ID read just before and just after the wg
	// reads, when both answered and agreed; empty otherwise. Traffic rates
	// are taken only between two reads of the same boot.
	BootID string
}

// Reasons a read is unavailable. They are shown to the owner as written.
const (
	WireGuardAccessReason = "the router's access list does not let the controller run the three wg reads; " +
		"refreshing controller access on this device installs the current list, which grants exactly them"
	WireGuardMissingReason = "the router has no " + WireGuardCommand + " (OpenWrt package wireguard-tools), " +
		"so WireGuard cannot be read"
	wireGuardParseReason = "the answer to the wg reads could not be read as interface names, public keys, handshake times " +
		"and byte counters, so nothing from it is used"
	wireGuardBatchFullReason = "this poll's request to the router was already near its size limit, so the wg reads " +
		"were left out rather than send a second request"
	wireGuardChurnReason = "the interfaces or peers changed while the wg reads ran (the handshake and traffic reads, " +
		"or the interface list before and after them, did not agree), so this read is not used; the next one is due at the usual interval"
)

const (
	wgInterfaces = iota
	wgHandshakes
	wgTransfer
	wgInterfacesAgain
	wgReads
)

var wireGuardParams = [wgReads][]string{
	{"show", "interfaces"},
	{"show", "all", "latest-handshakes"},
	{"show", "all", "transfer"},
	{"show", "interfaces"},
}

var wireGuardWhat = [wgReads]string{"list its WireGuard interfaces", "read WireGuard handshakes", "read WireGuard transfer counters",
	"list its WireGuard interfaces"}

// wireGuardPoll is a poll's raw WireGuard evidence; settleWireGuard reads it.
type wireGuardPoll struct {
	asked  bool
	out    [wgReads]string
	got    [wgReads]bool
	reason string
	cause  DegradationCause
	// bootBefore and bootAfter are the kernel boot ID read on both sides
	// of the wg reads.
	bootBefore, bootAfter string
}

// fail keeps the first reason, except that a refusal or a missing binary
// outranks any other: it says why the rest is unavailable too.
func (w *wireGuardPoll) fail(reason string, cause DegradationCause) {
	if w.reason == "" || (cause == CausePermission && w.cause != CausePermission) ||
		(reason == WireGuardMissingReason && w.cause != CausePermission) {
		w.reason, w.cause = reason, cause
	}
}

func wireGuardCall(read int) call {
	return call{
		inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
			"command": WireGuardCommand, "params": wireGuardParams[read],
		}},
		decode:    decodeWireGuard(read),
		optional:  true,
		wireGuard: read + 1,
	}
}

// decodeWireGuard keeps one command's stdout. A non-zero exit or anything on
// stderr is a failed read: `wg show all` prints "Unable to access interface"
// to stderr, skips that interface and can still exit 0 (src_show.c:397-418),
// so an empty stdout beside a message is not "no peers". The reason is the
// controller's own sentence: stderr is the router's text, never shown,
// stored or logged, so nothing wg could print there reaches a viewer.
func decodeWireGuard(read int) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		exec, err := topology.DecodeExecOutput(raw)
		if err != nil && exec.Code != 0 {
			s.wireGuard.fail(fmt.Sprintf("the wg command exited %d when asked to %s", exec.Code, wireGuardWhat[read]), CauseDevice)
			return nil
		}
		if err != nil {
			// The decoder's own error can quote the router's bytes; the
			// degradation carries the controller's sentence instead.
			s.wireGuard.fail(wireGuardFailureReason(wireGuardWhat[read], 0, CauseDecode), CauseDecode)
			return errWireGuardDecode
		}
		if strings.TrimSpace(exec.Stderr) != "" {
			s.wireGuard.fail("the wg command reported a problem when asked to "+wireGuardWhat[read]+
				", for example an interface it listed but could not read, so the answer may be incomplete", CauseDevice)
			return nil
		}
		s.wireGuard.out[read], s.wireGuard.got[read] = string(exec.Stdout), true
		return nil
	}
}

var errWireGuardDecode = errors.New("the answer to a wg read was not a file.exec reply")

// wireGuardBootIDCall reads the kernel boot ID just before (before) or just
// after the wg reads. Optional: without it the peers are still shown, only
// no rate is taken.
func wireGuardBootIDCall(before bool) call {
	return call{
		inv: ubus.Invocation{Object: "file", Method: "read",
			Args: map[string]any{"path": bootIDPath}},
		decode: func(raw json.RawMessage, s *Snapshot) error {
			id, err := decodeBootID(raw)
			if err != nil {
				return err
			}
			if before {
				s.wireGuard.bootBefore = id
			} else {
				s.wireGuard.bootAfter = id
			}
			return nil
		},
		optional: true,
	}
}

func wireGuardFailureReason(what string, status ubus.Status, cause DegradationCause) string {
	switch {
	case cause == CauseTransport:
		return "the router did not answer in time when asked to " + what
	case cause == CauseDecode:
		return "the router's answer when asked to " + what + " could not be read"
	}
	return fmt.Sprintf("the router could not %s (status %d)", what, status)
}

// wireGuardFailed records a failed WireGuard call. It reports whether the
// failure is a finding rather than a degradation: wg not installed.
func (snap *Snapshot) wireGuardFailed(spec call, status ubus.Status, cause DegradationCause) bool {
	switch {
	case cause == CausePermission:
		snap.wireGuard.fail(WireGuardAccessReason, CausePermission)
		return false
	case status == ubus.StatusNotFound:
		snap.wireGuard.fail(WireGuardMissingReason, CauseUnsupported)
		return true
	}
	snap.wireGuard.fail(wireGuardFailureReason(wireGuardWhat[spec.wireGuard-1], status, cause), cause)
	return false
}

// takeWireGuard adds the four reads (three command lines, the interface list twice) when they are due, last, and only if the
// whole batch still goes out as one request: a batch near the chunk limit
// (internal/ubus/batch.go) leaves them out and the read is unavailable with
// that reason, rather than costing the router a second request. It stamps
// the attempt, so a refused, missing or left-out read is retried at the
// next interval rather than on every poll.
func (p *poller) takeWireGuard(c *ubus.Client, snap *Snapshot, calls []call) []call {
	p.mu.Lock()
	now := p.c.now()
	if !p.wgAt.IsZero() && now.Sub(p.wgAt) >= 0 && now.Sub(p.wgAt) < WireGuardInterval {
		p.mu.Unlock()
		return calls
	}
	p.wgAt = now
	p.mu.Unlock()
	snap.wireGuard.asked = true
	// The kernel boot ID (already granted for the CPU reading) on both
	// sides: rates are taken only between reads of one boot, which uptime
	// alone cannot prove near a sample boundary.
	with := append(calls[:len(calls):len(calls)], wireGuardBootIDCall(true))
	for read := range wgReads {
		with = append(with, wireGuardCall(read))
	}
	with = append(with, wireGuardBootIDCall(false))
	invs := make([]ubus.Invocation, len(with))
	for i, spec := range with {
		invs[i] = spec.inv
	}
	if !c.FitsOneRequest(invs) {
		snap.wireGuard.fail(wireGuardBatchFullReason, CauseUnsupported)
		return calls
	}
	return with
}

// settleWireGuard turns the poll's raw reads into Snapshot.WireGuard.
func (p *poller) settleWireGuard(snap *Snapshot) {
	w := &snap.wireGuard
	if !w.asked {
		return
	}
	p.mu.Lock()
	replaced := p.cpuCycleGen != p.cpuGen
	if replaced {
		p.wgAt = time.Time{}
	}
	p.mu.Unlock()
	if replaced {
		// The target was replaced mid-poll: nothing here is the new router's.
		*w = wireGuardPoll{}
		return
	}
	snap.WireGuard = parseWireGuardReads(snap.DeviceID, w)
	if w.bootBefore != "" && w.bootBefore == w.bootAfter {
		snap.WireGuard.BootID = w.bootBefore
	}
	// The raw output is not kept past the parse: only the parsed read
	// (interface names, public keys, handshake times, counters) leaves the poll.
	*w = wireGuardPoll{}
	if snap.RouterUnixTime != nil && !snap.RouterClockAt.IsZero() {
		offset := *snap.RouterUnixTime - snap.RouterClockAt.Unix()
		snap.WireGuard.RouterClockOffset = &offset
	}
}

func parseWireGuardReads(deviceID int64, w *wireGuardPoll) *WireGuardRead {
	if w.reason != "" {
		return &WireGuardRead{State: WireGuardUnavailable, Reason: w.reason, Cause: w.cause}
	}
	for read := range wgReads {
		if !w.got[read] {
			return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseUnknown,
				Reason: "the router gave no answer when asked to " + wireGuardWhat[read]}
		}
	}
	// The interface list before and after the other reads must agree; a
	// change means an interface came or went while they ran.
	if !slices.Equal(strings.Fields(w.out[wgInterfaces]), strings.Fields(w.out[wgInterfacesAgain])) {
		return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseDevice, Reason: wireGuardChurnReason}
	}
	parsed := integrations.ParseWireGuard(deviceID, integrations.WireGuardRaw{
		ProtocolVersion: 1, State: "observed",
		Interfaces: w.out[wgInterfaces], Handshakes: w.out[wgHandshakes], Transfers: w.out[wgTransfer],
	})
	if parsed.State == "unavailable" {
		return &WireGuardRead{State: WireGuardUnavailable, Reason: wireGuardParseReason, Cause: CauseDecode}
	}
	if parsed.State == "partial" {
		// The three commands are separate reads, not one snapshot: a peer
		// added or removed between them is in one list and not the other.
		// Such a read is not evidence for any peer, so none of it is used.
		return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseDevice, Reason: wireGuardChurnReason}
	}
	out := &WireGuardRead{State: WireGuardAbsent, Interfaces: parsed.Interfaces}
	if len(parsed.Interfaces) > 0 {
		out.State = WireGuardNoPeers
	}
	for _, iface := range parsed.Interfaces {
		if len(iface.Peers) > 0 {
			out.State = WireGuardPeers
			break
		}
	}
	return out
}

// resetWireGuardLocked makes the next full poll read WireGuard: after an
// access refresh or a target replacement.
func (p *poller) resetWireGuardLocked() {
	p.wgAt = time.Time{}
}
