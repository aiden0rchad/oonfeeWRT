package collector

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// WireGuard peers (Phases 33, 34 and 41), read-only. Every WireGuardInterval
// a full poll carries stock rpcd file.exec calls of six command lines,
// inside its existing batch:
//
//	/usr/bin/wg show interfaces
//	/usr/bin/wg show all latest-handshakes
//	/usr/bin/wg show all transfer
//	/usr/bin/wg show all endpoints      (Phase 34)
//	/usr/bin/wg show all allowed-ips    (Phase 34)
//	/usr/bin/wg show all public-key     (Phase 41)
//	/usr/bin/wg show interfaces   (again, last)
//
// The interface list is read on both sides of the others: an interface
// removed or added while they ran would otherwise turn its peers into "no
// peers" or leave them out, and a list that changed makes the read
// unavailable.
//
// The six lines are the controller ACL's only wg grants, exact lines, because rpcd
// matches an exec ACL entry against the executable and its arguments joined
// by single spaces with an fnmatch in which '*' crosses spaces: a wildcard
// would also grant `dump` or `private-key`. OpenWrt's wireguard-tools installs
// wg at /usr/bin/wg on every release since 23.05. Sources and line numbers:
// phase-33/refs/SOURCES.md, phase-34/refs/SOURCES.md and
// phase-41/refs/SOURCES.md. Nothing else of wg is read: no private or
// preshared key can reach the controller, because the six commands never
// print one (`public-key` prints each interface's own public key, from
// device->public_key, at both pinned tags).
//
// The outcome is one of four states. "No WireGuard on this router" (wg
// answered and lists no interface), "no peers" (interfaces, none with a
// peer) and the peer list are findings. Everything else is "unavailable"
// with a reason: the read refused by the access list, wg not installed
// (rpcd answers NOT_FOUND before it checks the ACL), a failed or partial
// read, or output that does not parse. A missing wg is not "no WireGuard":
// kmod-wireguard without wireguard-tools is still a WireGuard router.
//
// The endpoints and allowed-ips reads (the tunnel map's address clues) and
// the public-key read (the tunnel map's key binding) are judged apart: a
// router whose ACL predates Phase 34 or Phase 41 refuses only them, and its
// peers are still read; only Routes or Keys is then unavailable, with its
// own reason.
//
// # Cost
//
// Seven process spawns, so on the slow interval DEVICE-BUDGET gives
// file.exec, not every poll. A router without wg costs seven stat calls in
// rpcd every interval and no spawn.

// WireGuardCommand is the wg binary the grant names.
const WireGuardCommand = "/usr/bin/wg"

// WireGuardInterval is how often a full poll carries the WireGuard reads.
const WireGuardInterval = 5 * time.Minute

// WireGuardStaleAfter is how old a WireGuard read may be before neither the
// peers view nor the stale-handshake alert uses it: two missed read
// intervals plus the longest backed-off poll.
const WireGuardStaleAfter = 2*WireGuardInterval + DefaultMaxInterval

// TunnelAddressesStaleAfter is how old a router's interface addresses
// (Snapshot.NetworksAt) may be before the tunnel map stops matching
// endpoints and allowed IPs against them: one netifd refresh interval plus
// the longest backed-off poll. A router renumbered since, whose netifd read
// then failed, has no address clues rather than its old ones.
const TunnelAddressesStaleAfter = rediscoverInterval + DefaultMaxInterval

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
// accepts nothing else); Routes holds each peer's endpoint and allowed IPs.
type WireGuardRead struct {
	State      WireGuardState
	Reason     string
	Cause      DegradationCause
	Interfaces []integrations.WireGuardInterface
	// Routes is the endpoints and allowed-ips reading of the same peers,
	// meaningful only beside State peers or no_peers.
	Routes WireGuardRoutes
	// Keys is the public-key reading of the same interfaces: each one's own
	// public key, meaningful only beside State peers or no_peers.
	Keys WireGuardOwnKeys
	// RouterClockOffset is the router's clock minus the controller's, in
	// seconds, when the same poll read the router's clock; handshake times
	// are the router's, so a handshake age is judged on its clock.
	RouterClockOffset *int64
	// BootID is the kernel boot ID read just before and just after the wg
	// reads, when both answered and agreed; empty otherwise. Traffic rates
	// are taken only between two reads of the same boot.
	BootID string
}

// WireGuardRoutes is what `wg show all endpoints` and `wg show all
// allowed-ips` said about the peers of the same read. Reason is empty when
// both were read and agree with the handshake read peer for peer; otherwise
// it says why Peers is empty.
type WireGuardRoutes struct {
	Reason string
	Cause  DegradationCause
	Peers  map[WireGuardPeerID]WireGuardRoute
}

// WireGuardPeerID is a peer on one interface: the same public key may be a
// peer of two interfaces.
type WireGuardPeerID struct {
	Interface, PublicKey string
}

// WireGuardRoute is one peer's endpoint and allowed IPs. Endpoint is the
// zero value when wg prints "(none)" (no packet from the peer yet and none
// configured); EndpointUnreadable when wg printed its address-lookup error
// text instead of an address (src_show.c endpoint(), getnameinfo failing).
type WireGuardRoute struct {
	Endpoint           netip.AddrPort
	EndpointUnreadable bool
	AllowedIPs         []netip.Prefix
}

// WireGuardOwnKeys is what `wg show all public-key` said: each interface's
// own public key, by interface name. Reason is empty when it was read and
// names exactly the interfaces the interface list named; otherwise it says
// why ByInterface is empty. An interface without a private key prints
// "(none)" (src_show.c maybe_key) and is absent from ByInterface.
type WireGuardOwnKeys struct {
	Reason      string
	Cause       DegradationCause
	ByInterface map[string]string
}

// Reasons a read is unavailable. They are shown to the owner as written.
const (
	WireGuardAccessReason = "the router's access list does not let the controller run the wg reads; " +
		"refreshing controller access on this device installs the current list, which grants exactly them"
	// WireGuardRoutesAccessReason: an ACL from Phase 33, which grants the
	// peers reads and not the two tunnel reads.
	WireGuardRoutesAccessReason = "the router's access list does not let the controller read WireGuard endpoints and allowed IPs; " +
		"refreshing controller access on this device installs the current list, which adds exactly those two wg reads"
	WireGuardMissingReason = "the router has no " + WireGuardCommand + " (OpenWrt package wireguard-tools), " +
		"so WireGuard cannot be read"
	wireGuardParseReason = "the answer to the wg reads could not be read as interface names, public keys, handshake times " +
		"and byte counters, so nothing from it is used"
	wireGuardBatchFullReason = "this poll's request to the router was already near its size limit, so the wg reads " +
		"were left out rather than send a second request"
	wireGuardChurnReason = "the interfaces or peers changed while the wg reads ran (the handshake and traffic reads, " +
		"or the interface list before and after them, did not agree), so this read is not used; the next one is due at the usual interval"
	wireGuardRoutesChurnReason = "the peers changed between the handshake read and the endpoints or allowed-ips read, " +
		"so no endpoint or allowed IP from this read is used; the next one is due at the usual interval"
	wireGuardRoutesBatchFullReason = "this poll's request to the router was near its size limit, so the endpoints and " +
		"allowed-ips reads were left out rather than send a second request; the peers were still read"
	wireGuardRoutesParseReason = "the answer to the endpoints or allowed-ips read could not be read as public keys, " +
		"addresses and prefixes, so nothing from it is used"
	wireGuardRoutesBoundReason = "the router lists more allowed IPs than the controller keeps (" +
		"16384), so no endpoint or allowed IP from this read is used"
	// WireGuardKeysAccessReason: an ACL from before Phase 41, which grants
	// the peers and tunnel reads and not the own-key read.
	WireGuardKeysAccessReason = "the router's access list does not let the controller read its WireGuard interfaces' own public keys; " +
		"refreshing controller access on this device installs the current list, which adds exactly that wg read"
	wireGuardKeysBatchFullReason = "this poll's request to the router was near its size limit, so the public-key read was " +
		"left out rather than send a second request; the peers were still read"
	wireGuardKeysParseReason = "the answer to the public-key read could not be read as interface names and public keys, " +
		"so no key from it is used"
	wireGuardKeysChurnReason = "the public-key read did not name exactly the interfaces the interface list named, " +
		"so no key from it is used; the next one is due at the usual interval"
)

const (
	wgInterfaces = iota
	wgHandshakes
	wgTransfer
	wgEndpoints
	wgAllowedIPs
	wgPublicKeys
	wgInterfacesAgain
	wgReads
)

var wireGuardParams = [wgReads][]string{
	{"show", "interfaces"},
	{"show", "all", "latest-handshakes"},
	{"show", "all", "transfer"},
	{"show", "all", "endpoints"},
	{"show", "all", "allowed-ips"},
	{"show", "all", "public-key"},
	{"show", "interfaces"},
}

var wireGuardWhat = [wgReads]string{"list its WireGuard interfaces", "read WireGuard handshakes", "read WireGuard transfer counters",
	"read WireGuard endpoints", "read WireGuard allowed IPs", "read its WireGuard interfaces' own public keys", "list its WireGuard interfaces"}

// routeRead reports the two Phase 34 reads, judged apart from the rest.
func routeRead(read int) bool { return read == wgEndpoints || read == wgAllowedIPs }

// apartRead reports the reads whose failure leaves the peers read standing:
// the two route reads and the Phase 41 key read.
func apartRead(read int) bool { return routeRead(read) || read == wgPublicKeys }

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
	// routeReason and routeCause say why the endpoints or allowed-ips read
	// failed; keyReason and keyCause why the public-key read did. The peers
	// read can still stand.
	routeReason string
	routeCause  DegradationCause
	keyReason   string
	keyCause    DegradationCause
}

// fail keeps the first reason, except that a refusal or a missing binary
// outranks any other: it says why the rest is unavailable too.
func (w *wireGuardPoll) fail(reason string, cause DegradationCause) {
	if w.reason == "" || (cause == CausePermission && w.cause != CausePermission) ||
		(reason == WireGuardMissingReason && w.cause != CausePermission) {
		w.reason, w.cause = reason, cause
	}
}

// failRead routes a failure of one read to the peers read or, for the
// endpoints and allowed-ips reads, to Routes only, and for the public-key
// read to Keys only.
func (w *wireGuardPoll) failRead(read int, reason string, cause DegradationCause) {
	switch {
	case read == wgPublicKeys:
		if reason == WireGuardAccessReason {
			reason = WireGuardKeysAccessReason
		}
		if w.keyReason == "" || (cause == CausePermission && w.keyCause != CausePermission) {
			w.keyReason, w.keyCause = reason, cause
		}
		return
	case !routeRead(read):
		w.fail(reason, cause)
		return
	}
	if reason == WireGuardAccessReason {
		reason = WireGuardRoutesAccessReason
	}
	if w.routeReason == "" || (cause == CausePermission && w.routeCause != CausePermission) {
		w.routeReason, w.routeCause = reason, cause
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
			s.wireGuard.failRead(read, fmt.Sprintf("the wg command exited %d when asked to %s", exec.Code, wireGuardWhat[read]), CauseDevice)
			return nil
		}
		if err != nil {
			// The decoder's own error can quote the router's bytes; the
			// degradation carries the controller's sentence instead.
			s.wireGuard.failRead(read, wireGuardFailureReason(wireGuardWhat[read], 0, CauseDecode), CauseDecode)
			return errWireGuardDecode
		}
		if strings.TrimSpace(exec.Stderr) != "" {
			s.wireGuard.failRead(read, "the wg command reported a problem when asked to "+wireGuardWhat[read]+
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
	read := spec.wireGuard - 1
	switch {
	case cause == CausePermission:
		snap.wireGuard.failRead(read, WireGuardAccessReason, CausePermission)
		return false
	case status == ubus.StatusNotFound:
		snap.wireGuard.failRead(read, WireGuardMissingReason, CauseUnsupported)
		return true
	}
	snap.wireGuard.failRead(read, wireGuardFailureReason(wireGuardWhat[read], status, cause), cause)
	return false
}

// takeWireGuard adds the WireGuard reads when they are due, last, and only
// if the whole batch still goes out as one request: a batch near the chunk
// limit (internal/ubus/batch.go) leaves them out rather than cost the
// router a second request. The Phase 33 reads (peers, handshakes, traffic)
// are fitted first; the two route reads are added only if they fit too, and
// the key read only if it fits beside them, so they never push out the
// peers read and its alerts. It stamps the attempt, so a refused, missing or
// left-out read is retried at the next interval rather than on every poll.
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
	build := func(routes, keys bool) []call {
		with := append(calls[:len(calls):len(calls)], wireGuardBootIDCall(true))
		for read := range wgReads {
			if (routes || !routeRead(read)) && (keys || read != wgPublicKeys) {
				with = append(with, wireGuardCall(read))
			}
		}
		return append(with, wireGuardBootIDCall(false))
	}
	fits := func(with []call) bool {
		invs := make([]ubus.Invocation, len(with))
		for i, spec := range with {
			invs[i] = spec.inv
		}
		return c.FitsOneRequest(invs)
	}
	if with := build(true, true); fits(with) {
		return with
	}
	snap.wireGuard.keyReason, snap.wireGuard.keyCause = wireGuardKeysBatchFullReason, CauseUnsupported
	if with := build(true, false); fits(with) {
		return with
	}
	if with := build(false, false); fits(with) {
		snap.wireGuard.routeReason, snap.wireGuard.routeCause = wireGuardRoutesBatchFullReason, CauseUnsupported
		return with
	}
	snap.wireGuard.fail(wireGuardBatchFullReason, CauseUnsupported)
	return calls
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
	// Every unavailable read still carries the own-key answer, judged on its
	// own against both interface lists: a held key is a veto of a match by
	// the same key on another router even when the peers cannot be used.
	if w.reason != "" {
		return &WireGuardRead{State: WireGuardUnavailable, Reason: w.reason, Cause: w.cause, Keys: parseWireGuardKeys(w)}
	}
	for read := range wgReads {
		if !w.got[read] && !apartRead(read) {
			return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseUnknown,
				Reason: "the router gave no answer when asked to " + wireGuardWhat[read], Keys: parseWireGuardKeys(w)}
		}
	}
	// The interface list before and after the other reads must agree; a
	// change means an interface came or went while they ran.
	if !slices.Equal(strings.Fields(w.out[wgInterfaces]), strings.Fields(w.out[wgInterfacesAgain])) {
		return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseDevice, Reason: wireGuardChurnReason, Keys: parseWireGuardKeys(w)}
	}
	parsed := integrations.ParseWireGuard(deviceID, integrations.WireGuardRaw{
		ProtocolVersion: 1, State: "observed",
		Interfaces: w.out[wgInterfaces], Handshakes: w.out[wgHandshakes], Transfers: w.out[wgTransfer],
	})
	if parsed.State == "unavailable" {
		// The own-key read is checked against the interface lists on its own,
		// so it stands even when the peer reads do not: its keys still veto a
		// match by the same key on another router.
		return &WireGuardRead{State: WireGuardUnavailable, Reason: wireGuardParseReason, Cause: CauseDecode, Keys: parseWireGuardKeys(w)}
	}
	if parsed.State == "partial" {
		// The three commands are separate reads, not one snapshot: a peer
		// added or removed between them is in one list and not the other.
		// Such a read is not evidence for any peer, so none of it is used,
		// except the own keys (see above).
		return &WireGuardRead{State: WireGuardUnavailable, Cause: CauseDevice, Reason: wireGuardChurnReason, Keys: parseWireGuardKeys(w)}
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
	out.Routes = parseWireGuardRoutes(w, parsed.Interfaces)
	out.Keys = parseWireGuardKeys(w)
	return out
}

// parseWireGuardKeys reads the public-key answer (src_show.c ugly_print
// :295-298, the same at v1.0.20210914 and v1.0.20260223; `wg show all`
// passes with_interface, so every line is `<iface>\t<key>\n`, the key being
// "(none)" for an interface without a private key). It keeps the keys only
// when both interface lists answered, agree, and name each interface once
// with a name the kernel could have given, and the lines name exactly those
// interfaces, each once: an interface added, removed or renamed between the
// reads would otherwise leave one interface with another's key. It is judged
// apart from the peer reads, which may have failed.
func parseWireGuardKeys(w *wireGuardPoll) WireGuardOwnKeys {
	if w.keyReason != "" {
		return WireGuardOwnKeys{Reason: w.keyReason, Cause: w.keyCause}
	}
	if !w.got[wgPublicKeys] {
		return WireGuardOwnKeys{Reason: "the router gave no answer when asked to " + wireGuardWhat[wgPublicKeys], Cause: CauseUnknown}
	}
	listed := strings.Fields(w.out[wgInterfaces])
	if !w.got[wgInterfaces] || !w.got[wgInterfacesAgain] || !slices.Equal(listed, strings.Fields(w.out[wgInterfacesAgain])) {
		return WireGuardOwnKeys{Reason: wireGuardKeysChurnReason, Cause: CauseDevice}
	}
	names := make(map[string]bool, len(listed))
	for _, name := range listed {
		if names[name] || !wireGuardIfaceName(name) {
			return WireGuardOwnKeys{Reason: wireGuardKeysParseReason, Cause: CauseDecode}
		}
		names[name] = true
	}
	seen := map[string]bool{}
	keys := map[string]string{}
	out := w.out[wgPublicKeys]
	if out != "" && !strings.HasSuffix(out, "\n") {
		return WireGuardOwnKeys{Reason: wireGuardKeysParseReason, Cause: CauseDecode}
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" && out == "" {
			break
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 2 || fields[0] == "" || (fields[1] != "(none)" && !wireGuardKeyShaped(fields[1])) {
			return WireGuardOwnKeys{Reason: wireGuardKeysParseReason, Cause: CauseDecode}
		}
		if !names[fields[0]] || seen[fields[0]] {
			return WireGuardOwnKeys{Reason: wireGuardKeysChurnReason, Cause: CauseDevice}
		}
		seen[fields[0]] = true
		if fields[1] != "(none)" {
			keys[fields[0]] = fields[1]
		}
	}
	if len(seen) != len(names) {
		return WireGuardOwnKeys{Reason: wireGuardKeysChurnReason, Cause: CauseDevice}
	}
	return WireGuardOwnKeys{ByInterface: keys}
}

// wireGuardIfaceName reports a name Linux could give an interface: 1 to 15
// bytes (IFNAMSIZ less the terminator), none of them '/', ':' or a control
// character; the list is split on white space already.
func wireGuardIfaceName(name string) bool {
	if len(name) == 0 || len(name) > 15 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c == '/' || c == ':' || c < 0x21 || c == 0x7f {
			return false
		}
	}
	return true
}

// maxWireGuardAllowedIPs bounds what one read keeps of allowed-ips.
const maxWireGuardAllowedIPs = 16384

// parseWireGuardRoutes reads the endpoints and allowed-ips answers
// (src_show.c ugly_print, phase-34/refs/SOURCES.md §1) and keeps them only
// when they name exactly the peers the handshake read named, interface by
// interface: they are separate reads, so a peer added or removed between
// them would otherwise give one peer another's route.
func parseWireGuardRoutes(w *wireGuardPoll, interfaces []integrations.WireGuardInterface) WireGuardRoutes {
	if w.routeReason != "" {
		return WireGuardRoutes{Reason: w.routeReason, Cause: w.routeCause}
	}
	for _, read := range []int{wgEndpoints, wgAllowedIPs} {
		if !w.got[read] {
			return WireGuardRoutes{Reason: "the router gave no answer when asked to " + wireGuardWhat[read], Cause: CauseUnknown}
		}
	}
	names := map[string]bool{}
	want := map[WireGuardPeerID]bool{}
	for _, iface := range interfaces {
		names[iface.Name] = true
		for _, peer := range iface.Peers {
			want[WireGuardPeerID{iface.Name, peer.PublicKey}] = true
		}
	}
	endpoints, err := wireGuardPerPeer(w.out[wgEndpoints], names, true)
	if err != nil {
		return WireGuardRoutes{Reason: wireGuardRoutesParseReason, Cause: CauseDecode}
	}
	allowed, err := wireGuardPerPeer(w.out[wgAllowedIPs], names, false)
	if err != nil {
		return WireGuardRoutes{Reason: wireGuardRoutesParseReason, Cause: CauseDecode}
	}
	if len(endpoints) != len(want) || len(allowed) != len(want) {
		return WireGuardRoutes{Reason: wireGuardRoutesChurnReason, Cause: CauseDevice}
	}
	peers := make(map[WireGuardPeerID]WireGuardRoute, len(want))
	total := 0
	for id := range want {
		endpoint, okE := endpoints[id]
		prefixes, okA := allowed[id]
		if !okE || !okA {
			return WireGuardRoutes{Reason: wireGuardRoutesChurnReason, Cause: CauseDevice}
		}
		var route WireGuardRoute
		if endpoint != "(none)" {
			if addr, err := netip.ParseAddrPort(endpoint); err == nil {
				route.Endpoint = netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
			} else {
				route.EndpointUnreadable = true
			}
		}
		if prefixes != "(none)" {
			for _, field := range strings.Fields(prefixes) {
				prefix, err := netip.ParsePrefix(field)
				if err != nil {
					return WireGuardRoutes{Reason: wireGuardRoutesParseReason, Cause: CauseDecode}
				}
				if total++; total > maxWireGuardAllowedIPs {
					return WireGuardRoutes{Reason: wireGuardRoutesBoundReason, Cause: CauseUnsupported}
				}
				route.AllowedIPs = append(route.AllowedIPs, prefix)
			}
		}
		peers[id] = route
	}
	return WireGuardRoutes{Peers: peers}
}

// wireGuardPerPeer splits a `wg show all endpoints` or `allowed-ips`
// answer into each peer's value, line by line. v1.0.20260223 prints
// `iface\tkey\tvalue\n` for every peer of both, and v1.0.20210914 (OpenWrt
// 23.05) does too for allowed-ips. Its endpoints (legacy) print the
// interface name once per interface, before its first peer: later peers'
// lines are `key\tvalue`, and an interface without a peer leaves a bare
// `iface\t` with no newline, so its name starts the next interface's first
// line, or ends the answer. So every line is any number of listed
// interface names (one, exactly, unless legacy), then exactly a key-shaped
// field (44 characters, which no interface name can be) and a non-empty
// value; only the unterminated end may hold names alone. Anything else is
// not wg's format, and a value can never be taken from the next line.
func wireGuardPerPeer(out string, interfaces map[string]bool, legacy bool) (map[WireGuardPeerID]string, error) {
	values := map[WireGuardPeerID]string{}
	iface := ""
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		last := i == len(lines)-1
		if line == "" && last {
			break
		}
		fields := strings.Split(line, "\t")
		names := 0
		for names < len(fields) && interfaces[fields[names]] {
			iface = fields[names]
			names++
		}
		rest := fields[names:]
		if legacy && last && names > 0 && len(rest) == 1 && rest[0] == "" {
			break // the trailing `iface\t` of interfaces without a peer
		}
		if (!legacy && names != 1) || iface == "" || len(rest) != 2 || !wireGuardKeyShaped(rest[0]) || rest[1] == "" {
			return nil, errors.New("a line that is not an interface, a peer and its value")
		}
		id := WireGuardPeerID{iface, rest[0]}
		if _, dup := values[id]; dup {
			return nil, errors.New("a peer listed twice")
		}
		values[id] = rest[1]
	}
	return values, nil
}

func wireGuardKeyShaped(field string) bool {
	if len(field) != 44 {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(field)
	return err == nil && len(key) == 32 && base64.StdEncoding.EncodeToString(key) == field
}

// resetWireGuardLocked makes the next full poll read WireGuard: after an
// access refresh or a target replacement.
func (p *poller) resetWireGuardLocked() {
	p.wgAt = time.Time{}
}
