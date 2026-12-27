package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/meshlink"
	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// loadScale is the fixed-point divisor system.info uses for load averages.
const loadScale = 65536.0

const (
	clockMethodUnix      = "getUnixtime"
	clockMethodLocal     = "getLocaltime"
	maxExactClockInteger = int64(1<<53 - 1)
)

// call is one invocation plus what to do with its result. Keeping the two
// together is what lets the whole poll be assembled, sent as a single batch,
// and decoded positionally without an index-to-meaning table to get wrong.
type call struct {
	inv    ubus.Invocation
	decode func(json.RawMessage, *Snapshot) error
	// adaptiveWait is deterministic elapsed time deliberately spent inside the
	// call. It remains part of Snapshot.Duration for diagnostics, but is not
	// evidence that the router itself needs a slower polling interval.
	adaptiveWait time.Duration
	// radioInventory marks the optional getWirelessDevices source. Its outcome
	// is tracked independently from system.info: a healthy device poll does not
	// make a denied radio refresh current.
	radioInventory bool
	// radioKey marks a freqlist attempt for one stable UCI radio. The poll uses
	// it to preserve a failed/denied answer as unknown rather than stale data.
	radioKey string
	// topologySource groups one or more calls into one explicit source state.
	topologySource string
	// assocIface identifies one focused assoclist question. Asked and answered
	// are tracked separately so a partial multi-BSS radio never becomes a
	// whole-radio aggregate.
	assocIface string
	// clockMethod marks the version-dependent LuCI UTC clock source. It is kept
	// separate from system.info.localtime, which is timezone-adjusted wall time.
	clockMethod string
	// steering marks one of the two usteer reads (steeringLocal or
	// steeringRemote). Their "no such object" answer is a finding, not a
	// degradation: see steering.go.
	steering string
	// cpuStat marks the /proc/stat read (cpustat.go). A failure is still a
	// degradation, and it also tells the CPU reading why it is unavailable.
	cpuStat bool
	// thermal marks a temperature call (thermal.go): the zone list, or one
	// zone's temp or type, with thermalZone naming the zone.
	thermal     string
	thermalZone string
	// wireGuard marks one of the wg reads (wireguard.go): its index
	// plus one, so the zero value is "not a WireGuard call".
	wireGuard int
	// ports marks a switch-port read (switchports.go): which part of
	// SwitchPortsRead its outcome belongs to.
	ports string

	// optional marks a call whose failure degrades the snapshot rather than
	// meaning the device is unreachable.
	optional bool
}

// setBusyDuration removes only waits whose result decoded successfully from the
// duration used by adaptive backoff. The total Snapshot.Duration is unchanged.
func (snap *Snapshot) setBusyDuration(completedWait time.Duration) {
	busy := snap.Duration - completedWait
	if busy < 0 {
		busy = 0
	}
	snap.busyDuration = busy
	snap.busyDurationKnown = true
	snap.completedWait = completedWait
}

func degradationCause(err error, status ubus.Status) DegradationCause {
	switch status {
	case ubus.StatusPermissionDenied:
		return CausePermission
	case ubus.StatusMethodNotFound, ubus.StatusNotFound, ubus.StatusNoData,
		ubus.StatusNotSupported:
		return CauseUnsupported
	case ubus.StatusTimeout, ubus.StatusConnectionFailed:
		return CauseTransport
	case ubus.StatusUnknownError:
		return CauseDevice
	case ubus.StatusInvalidCommand, ubus.StatusInvalidArgument:
		return CauseProtocol
	}
	var denied *ubus.DeniedError
	if errors.As(err, &denied) {
		return CausePermission
	}
	if ubus.IsRequestTimeout(err) {
		return CauseTransport
	}
	var protocol *ubus.ProtocolError
	if errors.As(err, &protocol) {
		return CauseProtocol
	}
	var network net.Error
	if errors.As(err, &network) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return CauseTransport
	}
	return CauseUnknown
}

// poll performs one complete poll in a single HTTP round trip, unless the batch
// outgrows ubus.Batch's size limit and splits.
//
// One request, not one per metric. Measured on class A: batching is flat at
// ~0.5 ms per call from ten calls up, and a 60 s baseline poll never reuses its
// connection anyway (uhttpd's keep-alive is 20 s), so every call it does not
// batch costs another handshake.
func (p *poller) poll(ctx context.Context, c *ubus.Client, target Target, tier Tier,
	ifaces []string, modes map[string]string) Snapshot {
	snap := Snapshot{
		DeviceID:     target.DeviceID,
		MAC:          target.MAC,
		Name:         target.Name,
		Tier:         tier,
		At:           p.c.now(),
		AirtimeSplit: target.AirtimeSplit,
	}
	// What this poll is about to ask about broadcasting interfaces. The flag
	// itself is set at the END, from what came BACK — see below.
	p.mu.Lock()
	snap.discoveryUnconfirmed = p.discoveryUnconfirmed
	p.mu.Unlock()
	candidates := p.hostapdIfaces(ifaces)
	listed := len(candidates) > 0 || p.everListedIfaces()
	// clientIfaces, not a bare servesClients count: it is the list buildCalls
	// asks, so a WDS per-station netdev is neither asked nor expected to answer.
	askedAPs := len(clientIfaces(candidates, modes))
	for _, iface := range candidates {
		if !servesClients(modes, iface) {
			snap.modeExcluded = true
		}
	}
	calls := p.buildCalls(tier, ifaces, modes)
	if ask, held := p.takeCPU(); ask {
		// The kernel boot ID is read on both sides of /proc/stat. The router
		// runs a batch's calls in order, across the chunks a large batch is
		// split into as well, so two equal IDs prove the counters between
		// them come from that boot even if a restart fell between chunks.
		calls = append(calls, cpuBootIDCall(true), cpuStatCall(), cpuBootIDCall(false))
		snap.cpuAsked = true
	} else {
		snap.CPU = CPUReading{State: CPUUnavailable, Reason: held}
	}
	calls = p.takeThermal(target, &snap, calls)
	steeringDue := target.Steering && p.takeSteering()
	if target.DSAPorts || target.SwconfigPorts {
		calls = p.switchPortCalls(target, calls, p.takeSwitchPorts())
	}
	calls = p.takeWireGuard(c, &snap, calls)
	for _, spec := range calls {
		snap.pacedWait += spec.adaptiveWait
		if spec.radioInventory {
			snap.radioInventoryAsked = true
		}
		if spec.inv.Object == "iwinfo" && spec.inv.Method == "devices" {
			snap.ifacesAsked = true
		}
		if spec.steering != "" {
			snap.steeringPart(spec.steering).Asked = true
		}
		if spec.ports != "" {
			snap.portsPart(spec.ports).Asked = true
		}
		if spec.radioKey == "" {
			if spec.assocIface != "" {
				if snap.AssocAsked == nil {
					snap.AssocAsked = map[string]bool{}
					snap.AssocAnswered = map[string]bool{}
				}
				snap.AssocAsked[spec.assocIface] = true
			}
			continue
		}
		if snap.radioFrequencyAsked == nil {
			snap.radioFrequencyAsked = map[string]bool{}
		}
		snap.radioFrequencyAsked[spec.radioKey] = true
	}
	snap.prepareTopology(calls)
	invs := make([]ubus.Invocation, len(calls))
	for i, c := range calls {
		invs[i] = c.inv
	}

	start := p.c.now()
	results, err := c.Batch(ctx, invs)
	end := p.c.now()
	snap.Duration = end.Sub(start)
	if err == nil {
		snap.AnsweredBy = end
		snap.replied = true
	}
	if !end.Before(start) {
		snap.RouterClockAt = start.Add(end.Sub(start) / 2)
	}
	if err != nil {
		snap.Err = err
		p.thermalUnanswered(&snap)
		return snap
	}
	if len(results) != len(calls) {
		// A batch that returns the wrong number of results cannot be matched to
		// its requests, and guessing the alignment would silently file one
		// object's data under another's name.
		snap.Err = fmt.Errorf("collector: device returned %d results for %d calls",
			len(results), len(calls))
		p.thermalUnanswered(&snap)
		return snap
	}
	var completedWait time.Duration

	for i, res := range results {
		spec := calls[i]
		if spec.clockMethod != "" {
			snap.clockAttempted = true
		}
		if res.Err != nil {
			// getUnixtime replaced getLocaltime on newer LuCI. A missing new
			// method is compatibility negotiation, not a standing degradation;
			// the next full poll tries the legacy method. No other failure,
			// especially an ACL denial, is allowed to trigger the fallback.
			if shouldFallbackClock(spec.clockMethod, res.Status) {
				snap.clockMethodMissing = spec.clockMethod
				continue
			}
			if clockSourceUnavailable(spec.clockMethod, res.Status) {
				snap.clockUnavailable = true
				continue
			}
			if spec.steering != "" &&
				snap.steeringFailed(spec.steering, res.Err, degradationCause(res.Err, res.Status)) {
				continue
			}
			cause := degradationCause(res.Err, res.Status)
			if spec.cpuStat {
				p.cpuReadFailed(&snap, res.Status, cause, ubus.IsPermanent(res.Err))
			}
			if spec.thermal != "" && p.thermalFailed(&snap, spec, res.Status, cause, ubus.IsPermanent(res.Err)) {
				continue
			}
			if spec.wireGuard != 0 && snap.wireGuardFailed(spec, res.Status, cause) {
				continue
			}
			snap.topologyFailed(spec.topologySource, cause)
			snap.portsFailed(spec.ports, cause, res.Err.Error())
			d := Degradation{
				Object: spec.inv.Object, Method: spec.inv.Method,
				Target: degradationTarget(spec.inv),
				Status: res.Status, Cause: cause,
				Err:       res.Err.Error(),
				Permanent: ubus.IsPermanent(res.Err),
			}
			if !spec.optional {
				// A required call failing means we did not really reach the
				// device in any useful sense; say so rather than emitting a
				// snapshot full of zeroes.
				snap.Err = fmt.Errorf("collector: %s: %w", d, res.Err)
				snap.Degraded = append(snap.Degraded, d)
				return snap
			}
			snap.Degraded = append(snap.Degraded, d)
			continue
		}
		if err := spec.decode(res.Data, &snap); err != nil {
			if spec.cpuStat {
				snap.CPU = CPUReading{State: CPUUnavailable, Reason: cpuUnavailableReason(0, CauseDecode)}
			}
			snap.thermalDecodeFailed(spec)
			snap.topologyFailed(spec.topologySource, CauseDecode)
			snap.portsFailed(spec.ports, CauseDecode, fmt.Sprintf("decode: %v", err))
			d := Degradation{
				Object: spec.inv.Object, Method: spec.inv.Method,
				Target: degradationTarget(spec.inv),
				Cause:  CauseDecode, Err: fmt.Sprintf("decode: %v", err),
			}
			snap.Degraded = append(snap.Degraded, d)
			if !spec.optional {
				// A required call that answered with something we cannot read is
				// no better than one that did not answer. Previously only
				// res.Err failed the poll, so an unparseable system.info left
				// Load and Memory at their zero values and the telemetry layer
				// recorded a load average of 0 — a measurement that was never
				// taken, indistinguishable from an idle device.
				snap.Err = fmt.Errorf("collector: %s: %w", d, err)
				return snap
			}
		} else {
			if spec.clockMethod != "" {
				snap.clockMethod = spec.clockMethod
				snap.clockAttemptOK = snap.RouterUnixTime != nil && !snap.RouterClockAt.IsZero()
			}
			completedWait += spec.adaptiveWait
			snap.topologyAnswered(spec.topologySource)
			snap.portsAnswered(spec.ports)
			if spec.assocIface != "" {
				snap.AssocAnswered[spec.assocIface] = true
			}
		}
	}
	p.settleCPU(&snap)
	p.settleThermal(&snap)
	p.settleWireGuard(&snap)
	p.settleSwitchPorts(&snap)
	if steeringDue {
		p.readSteering(ctx, c, &snap)
	}
	snap.setBusyDuration(completedWait)
	// Decided by the ANSWERS, not by the intent.
	//
	// Having a current interface list is necessary and not sufficient. The
	// first version of this set the flag from `len(ifaces) > 0` before the
	// batch ran, so a device whose hostapd calls were all REFUSED reported
	// broadcast_known:true with an empty list — a positive claim that nothing
	// is on the air, produced by a check that never answered. That is the
	// cardinal error, introduced by the fix for the cardinal error.
	//
	// askedAPs == 0 still counts as fresh: a device whose radios are off, or
	// whose only interfaces are mesh, legitimately has nothing to ask about,
	// and "asked, and there are none" is the answer this flag exists to make
	// recordable. Every early return above leaves it false, which is correct —
	// none of them reached the device in a useful sense.
	snap.APsFresh = listed && snap.apStatusOK == askedAPs
	snap.dropContradictedAPs()
	snap.LogsFresh = snap.logReadOK && snap.logBootOK && snap.logPIDOK
	if err := snap.finalizeNetworks(); err != nil {
		if snap.Topology.Cycle {
			snap.topologyFailed(topology.SourceDefaultRoute, CauseDecode)
		}
		snap.Degraded = append(snap.Degraded, Degradation{
			Object: "network.interface", Method: "dump", Target: "main IPv4 route mapping",
			Cause: CauseDecode, Err: fmt.Sprintf("decode: %v", err),
		})
	}
	snap.Topology.Sources = append(snap.Topology.Sources, topologyAssociationSource(&snap))
	snap.finalizeTopology()
	return snap
}

// buildAuxCalls assembles the one-minute lightweight request. WAN and router
// logs share the same batch when both are due; neither repeats full-poll work.
func (p *poller) buildAuxCalls() (calls []call, wan, logs bool) {
	if p.takeWANProbe() {
		calls = append(calls, wanProbeCall())
		wan = true
	}
	if p.takeLogs() {
		calls = append(calls, logCalls()...)
		logs = true
	}
	return calls, wan, logs
}

func (p *poller) pollAux(ctx context.Context, c *ubus.Client, target Target,
	calls []call, wan, logs bool) Snapshot {
	snap := Snapshot{DeviceID: target.DeviceID, MAC: target.MAC, Name: target.Name,
		Tier: Baseline, At: p.c.now(), WANOnly: wan, LogOnly: logs}
	invs := make([]ubus.Invocation, len(calls))
	for i := range calls {
		invs[i] = calls[i].inv
	}
	start := p.c.now()
	results, err := c.Batch(ctx, invs)
	snap.Duration = p.c.now().Sub(start)
	if err != nil {
		snap.Err = err
		return snap
	}
	snap.replied = true
	if len(results) != len(calls) {
		snap.Err = fmt.Errorf("collector: auxiliary poll returned %d results for %d calls",
			len(results), len(calls))
		return snap
	}
	for i, result := range results {
		spec := calls[i]
		if result.Err != nil {
			snap.Degraded = append(snap.Degraded, Degradation{
				Object: spec.inv.Object, Method: spec.inv.Method, Status: result.Status,
				Target: degradationTarget(spec.inv),
				Cause:  degradationCause(result.Err, result.Status), Err: result.Err.Error(),
				Permanent: ubus.IsPermanent(result.Err),
			})
			continue
		}
		if err := spec.decode(result.Data, &snap); err != nil {
			snap.Degraded = append(snap.Degraded, Degradation{
				Object: spec.inv.Object, Method: spec.inv.Method,
				Target: degradationTarget(spec.inv),
				Cause:  CauseDecode, Err: fmt.Sprintf("decode: %v", err),
			})
		}
	}
	snap.LogsFresh = snap.logReadOK && snap.logBootOK && snap.logPIDOK
	return snap
}

// buildCalls assembles the request set for a tier.
//
// The split between tiers is the budget. Baseline reads only what is cheap and
// what needs unbroken history; everything driver-expensive waits until somebody
// is actually looking. Measured: iwinfo is ~92% of a focused poll (194 ms vs
// 15.8 ms without it), and hostapd answers the per-AP questions ~30× faster.
func (p *poller) buildCalls(tier Tier, ifaces []string, modes map[string]string) []call {
	needTopology := p.needTopology()
	// Interface inventory is a topology prerequisite, not merely a radio-cache
	// refresh. A successful empty iwinfo list on the same cycle is the positive
	// runtime evidence that lets a wired-only device distinguish "no radios"
	// from an unavailable getWirelessDevices method.
	needIfaces := p.needIfaces() || needTopology
	retryInventory := p.takeInventoryRetry()
	clockMethod := p.clockSourceMethod()
	calls := []call{
		{inv: ubus.Invocation{Object: "system", Method: "info"}, decode: decodeInfo},
	}
	if clockMethod != "" {
		calls = append(calls, call{
			inv:         ubus.Invocation{Object: "luci", Method: clockMethod},
			decode:      decodeRouterUnixTime,
			optional:    true,
			clockMethod: clockMethod,
		})
	}
	calls = append(calls, call{
		inv:      ubus.Invocation{Object: "network.device", Method: "status"},
		decode:   decodeNetDevices,
		optional: true,
	})
	// The client inventory. Cheap enough for every poll (5.1 ms + 2.9 ms
	// measured) and the only way the Client Devices screen has data when nobody
	// is looking at a particular device.
	calls = append(calls,
		call{
			inv:      ubus.Invocation{Object: "luci-rpc", Method: "getHostHints"},
			decode:   decodeHostHints,
			optional: true,
		},
		call{
			inv:      ubus.Invocation{Object: "luci-rpc", Method: "getDHCPLeases"},
			decode:   decodeDHCPLeases,
			optional: true,
		})
	if p.takeWANProbe() {
		calls = append(calls, wanProbeCall())
	}
	if needIfaces {
		// In the batch, not beside it. A separate Call here was the one thing
		// breaking this package's own rule that a poll makes no call outside
		// its batch (one request, unless the batch outgrows ubus.Batch's size
		// limit), and it cost a whole extra HTTP request — measured by the
		// budget harness as 1.08 req/min at steady state against a stated
		// ceiling of 1.0.
		//
		// The result is used by the NEXT poll rather than this one, because the
		// interface list decides which calls go in the batch and the batch is
		// already built. Interfaces change only when someone reconfigures the
		// radios, so a poll of staleness costs nothing; the alternative costs a
		// request every time, forever.
		calls = append(calls, call{
			inv:      ubus.Invocation{Object: "iwinfo", Method: "devices"},
			decode:   decodeIfaces,
			optional: true,
		})
	}
	if needIfaces || needTopology || retryInventory {
		// One selective decoder supplies configured modes plus stable radio and
		// topology identities without retaining the plaintext key in this reply.
		calls = append(calls, call{
			inv:            ubus.Invocation{Object: "luci-rpc", Method: "getWirelessDevices"},
			decode:         decodeIfaceModes,
			optional:       true,
			radioInventory: true,
			topologySource: func() string {
				if needTopology {
					return TopologySourceWirelessDevices
				}
				return ""
			}(),
		})
	}
	// One read-only frequency-list call per stable UCI radio, on the same slow
	// cadence as inventory. Multiple BSSes share one radio and therefore never
	// multiply this work. AP interfaces are preferred because they are the
	// serving runtime identity; a mesh/STA interface is a fallback only.
	for _, target := range p.radioFrequencyTargets() {
		calls = append(calls, call{
			inv: ubus.Invocation{Object: "iwinfo", Method: "freqlist",
				Args: map[string]any{"device": target.iface}},
			decode: decodeRadioFrequencies(target.key), optional: true,
			radioKey: target.key,
		})
	}
	if needTopology {
		calls = append(calls,
			call{inv: ubus.Invocation{Object: "luci-rpc", Method: "getNetworkDevices"},
				decode: decodeTopologyNetworkDevices, optional: true,
				topologySource: TopologySourceNetworkDevices},
			call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
				"command": "/sbin/ip", "params": []string{"-4", "neigh", "show"},
			}}, decode: decodeTopologyNeighbors(4), optional: true,
				topologySource: topology.SourceNeighbors(4)},
			call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
				"command": "/sbin/ip", "params": []string{"-6", "neigh", "show"},
			}}, decode: decodeTopologyNeighbors(6), optional: true,
				topologySource: topology.SourceNeighbors(6)},
			call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
				"command": "/usr/sbin/lldpcli", "params": []string{"-f", "json", "show", "neighbors", "hidden"},
			}}, decode: decodeTopologyLLDP, optional: true,
				topologySource: topology.SourceLLDP},
		)
		for _, bridge := range p.topologyBridgeList() {
			calls = append(calls,
				call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
					"command": "/usr/sbin/brctl", "params": []string{"showmacs", bridge},
				}}, decode: decodeTopologyFDB(bridge), optional: true,
					topologySource: topology.SourceBridgeFDB},
				call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
					"command": "/usr/sbin/brctl", "params": []string{"showstp", bridge},
				}}, decode: decodeTopologySTP(bridge), optional: true,
					topologySource: TopologySourceBridgeSTP},
			)
		}
		p.mu.Lock()
		p.topologyAt = p.c.now()
		p.mu.Unlock()
	}
	if p.needMeshPeers() {
		// Mesh peers, on their own slow cadence and only for interfaces already
		// known to be mesh points.
		//
		// Deliberately NOT inside needIfaces(). The mode map that says which
		// interface is a mesh comes FROM that fetch and is only available to
		// the following poll, so an exec gated on the same condition can never
		// fire: the poll that learns about the mesh has not got the modes yet,
		// and the poll that has them is not re-reading. Found by watching a
		// live mesh sit at peers-not-counted forever.
		//
		// This is the one process spawn in the poll, and the tier is a
		// deliberate reading of a documentation conflict. DEVICE-BUDGET §3.2's
		// rule says file.exec belongs "at the slow-loop interval, never the
		// fast one"; its feature table lists `iw station dump` as focused-rate.
		// The rule wins, and nothing is lost by it: a mesh peer appears or
		// disappears when somebody unplugs a node or a link finally
		// establishes, not on the timescale of somebody watching a screen.
		//
		// `iwinfo.assoclist` is NOT used even though it is granted, returns the
		// same peers as JSON, and needs no spawn. It carries no `mesh plink`,
		// and plink is the entire difference between a count and a health
		// reading — a peer stuck at OPN_SNT is indistinguishable from an
		// established one without it, so a backhaul carrying nothing would read
		// as healthy.
		// Iterated over MODES, not over the iwinfo interface list.
		//
		// The two disagree, and only one of them is authoritative here.
		// `iwinfo.devices` did not list the live `phy0-mesh0` on the reference
		// device — measured — while `luci-rpc.getWirelessDevices`, which is
		// where modes come from, did. Iterating the iwinfo list meant the exec
		// was never issued for any mesh at all, and a working backhaul sat at
		// peers-not-counted forever.
		var meshIfaces []string
		for iface, mode := range modes {
			if mode == "mesh" {
				meshIfaces = append(meshIfaces, iface)
			}
		}
		sort.Strings(meshIfaces)
		meshed := len(meshIfaces) > 0
		for _, iface := range meshIfaces {
			calls = append(calls, call{
				inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
					"command": "/usr/sbin/iw",
					"params":  []string{"dev", iface, "station", "dump"},
				}},
				decode:   decodeMeshPeers(iface),
				optional: true,
			})
		}
		// Stamped on the ATTEMPT, and only when there was something to ask —
		// the same rule needNetworks follows. A device whose ACL refuses the
		// exec would otherwise re-request it on every poll forever; a device
		// with no mesh must not have its timer reset by a poll that asked
		// nothing, or the first mesh it gains waits a full cadence.
		if meshed {
			p.mu.Lock()
			p.meshAt = p.c.now()
			p.mu.Unlock()
		}
	}
	needNetworks := p.needNetworks()
	if needNetworks || needTopology {
		// netifd supplies logical interfaces and subnets, but it can retain a
		// default-route candidate that the kernel did not install. Pair it with
		// the already allow-listed kernel table so PPPoE and management networks
		// resolve to the device that actually carries the route.
		source := ""
		if needTopology {
			source = topology.SourceDefaultRoute
		}
		calls = append(calls,
			call{inv: ubus.Invocation{Object: "file", Method: "exec", Args: map[string]any{
				"command": "/sbin/ip", "params": []string{"-4", "route", "show", "table", "all"},
			}}, decode: decodeMainIPv4Route, optional: true, topologySource: source},
			call{inv: ubus.Invocation{Object: "network.interface", Method: "dump"},
				decode: decodeNetworks, optional: true, topologySource: source},
		)
		// Stamped on the ATTEMPT, not on the answer. A device whose ACL does not
		// grant network.interface would otherwise never set the timestamp and so
		// would re-request the call on every single poll, forever, for an answer
		// it is never going to give. The decoder separately marks a successful
		// read, which is what decides whether the cached subnets are replaced.
		if needNetworks {
			p.mu.Lock()
			p.netAt = p.c.now()
			p.mu.Unlock()
		}
	}
	if p.needBoard() {
		calls = append(calls, call{
			inv:      ubus.Invocation{Object: "system", Method: "board"},
			decode:   decodeBoard,
			optional: true,
		})
	}
	if p.takeLogs() {
		calls = append(calls, logCalls()...)
	}
	// Every BSS either discovery read last named, not only iwinfo's list: a new
	// AP that iwinfo.devices omits would otherwise never be asked about, and
	// the next polls' counts would be short of it with nothing saying so.
	//
	// A mesh point's peers are other access points, not clients. Asking
	// hostapd for its "clients" reports the backhaul as connected users.
	// clientIfaces leaves those out, and WDS per-station netdevs with them.
	for _, iface := range clientIfaces(p.hostapdIfaces(ifaces), modes) {
		obj := "hostapd." + iface
		calls = append(calls,
			call{
				inv:      ubus.Invocation{Object: obj, Method: "get_status"},
				decode:   decodeAPStatus(iface),
				optional: true,
			},
			call{
				inv:      ubus.Invocation{Object: obj, Method: "get_clients"},
				decode:   decodeAPClients(iface),
				optional: true,
			},
		)
	}
	if tier != Focused {
		return calls
	}
	for _, iface := range ifaces {
		// assoclist on mesh/STA interfaces returns infrastructure peers. Unlike
		// hostapd probing above, a mode-less iwinfo call cannot distinguish those
		// peers from downstream clients, so focused station telemetry requires an
		// explicit AP classification.
		if modes[iface] == "ap" {
			calls = append(calls, call{
				inv: ubus.Invocation{Object: "iwinfo", Method: "assoclist",
					Args: map[string]any{"device": iface}},
				decode:     decodeAssoclist(iface),
				optional:   true,
				assocIface: iface,
			})
		}
		// The survey is asked of every interface regardless. Channel
		// utilization is a property of the radio's channel, not of what the
		// interface is for, and a radio carrying only a mesh point would
		// otherwise report no utilization at all.
		calls = append(calls, call{
			inv: ubus.Invocation{Object: "iwinfo", Method: "survey",
				Args: map[string]any{"device": iface}},
			decode:   decodeSurvey(iface),
			optional: true,
		})
	}
	return calls
}

func shouldFallbackClock(method string, status ubus.Status) bool {
	return method == clockMethodUnix && status == ubus.StatusMethodNotFound
}

func clockSourceUnavailable(method string, status ubus.Status) bool {
	return method == clockMethodUnix && status == ubus.StatusNotFound ||
		method == clockMethodLocal &&
			(status == ubus.StatusMethodNotFound || status == ubus.StatusNotFound)
}

func (p *poller) clockSourceMethod() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.clockUnavailable {
		return ""
	}
	if p.clockMethod != "" {
		return p.clockMethod
	}
	if p.clockFallback {
		return clockMethodLocal
	}
	return clockMethodUnix
}

type radioFrequencyTarget struct {
	key   string
	iface string
}

func (p *poller) radioFrequencyTargets() []radioFrequencyTarget {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.radiosKnown || (!p.radioAt.IsZero() &&
		p.c.now().Sub(p.radioAt) < rediscoverInterval) {
		return nil
	}
	targets := make([]radioFrequencyTarget, 0, len(p.radios))
	for _, state := range p.radios {
		if iface := preferredRadioInterface(state.Interfaces); iface != "" {
			targets = append(targets, radioFrequencyTarget{key: state.Key, iface: iface})
		}
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].key < targets[j].key })
	if len(targets) > 0 {
		// Stamp the attempt, not the answer. A denied optional call must not run
		// on every baseline poll forever.
		p.radioAt = p.c.now()
	}
	return targets
}

func preferredRadioInterface(interfaces []radio.Interface) string {
	var ap, fallback string
	for _, iface := range interfaces {
		if iface.Name == "" {
			continue
		}
		if fallback == "" || iface.Name < fallback {
			fallback = iface.Name
		}
		if iface.Mode == "ap" && (ap == "" || iface.Name < ap) {
			ap = iface.Name
		}
	}
	if ap != "" {
		return ap
	}
	return fallback
}

// system.info is the one required call. If it fails the device is not usefully
// reachable, and nothing else in the snapshot would mean anything.
func decodeInfo(raw json.RawMessage, s *Snapshot) error {
	// Pointers, because encoding/json reads a missing or null number as 0 and a
	// measured 0 must stay distinguishable from "the device did not say".
	var v struct {
		Uptime *int64   `json:"uptime"`
		Load   []*int64 `json:"load"`
		Memory Memory   `json:"memory"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if len(v.Load) == 0 {
		// Present, well-formed JSON, and missing the one field the whole
		// device-health series is built from. Zeroes here would be recorded as
		// an idle device.
		return errors.New("system.info carried no load average")
	}
	if v.Uptime != nil {
		s.Uptime = *v.Uptime
	} else {
		s.UptimeUnknown = true
	}
	s.Memory = v.Memory
	for i := range s.Load {
		if i < len(v.Load) && v.Load[i] != nil {
			s.Load[i] = float64(*v.Load[i]) / loadScale
		} else {
			s.LoadUnknown[i] = true
		}
	}
	return nil
}

func decodeRouterUnixTime(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Result *int64 `json:"result"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if v.Result == nil {
		return errors.New("luci clock response carried no Unix time")
	}
	if *v.Result < 0 || *v.Result > maxExactClockInteger {
		return fmt.Errorf("luci clock response Unix time %d is outside the supported range", *v.Result)
	}
	s.RouterUnixTime = v.Result
	return nil
}

func decodeBoard(raw json.RawMessage, s *Snapshot) error {
	var b Board
	if err := json.Unmarshal(raw, &b); err != nil {
		return err
	}
	s.Board = &b
	return nil
}

func decodeNetDevices(raw json.RawMessage, s *Snapshot) error {
	var rows map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	v := make(map[string]Interface, len(rows))
	for name, row := range rows {
		var iface Interface
		if err := json.Unmarshal(row, &iface); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var present struct {
			Carrier *bool           `json:"carrier"`
			Speed   json.RawMessage `json:"speed"`
			Stats   *struct {
				RxBytes   *int64 `json:"rx_bytes"`
				TxBytes   *int64 `json:"tx_bytes"`
				RxPackets *int64 `json:"rx_packets"`
				TxPackets *int64 `json:"tx_packets"`
				RxErrors  *int64 `json:"rx_errors"`
				TxErrors  *int64 `json:"tx_errors"`
			} `json:"statistics"`
			Auth    *bool           `json:"auth"`
			Members json.RawMessage `json:"bridge-members"`
			Attrs   json.RawMessage `json:"bridge-attributes"`
			VLANs   json.RawMessage `json:"bridge-vlans"`
		}
		if err := json.Unmarshal(row, &present); err != nil {
			return fmt.Errorf("%s presence: %w", name, err)
		}
		iface.CarrierKnown = present.Carrier != nil
		var speed string
		if json.Unmarshal(present.Speed, &speed) == nil {
			iface.SpeedMbps, iface.DuplexHalf = parseNetifdSpeed(speed)
		}
		if present.Stats != nil {
			iface.Stats.RxBytesKnown = present.Stats.RxBytes != nil
			iface.Stats.TxBytesKnown = present.Stats.TxBytes != nil
			iface.Stats.RxPacketsKnown = present.Stats.RxPackets != nil
			iface.Stats.TxPacketsKnown = present.Stats.TxPackets != nil
			iface.Stats.RxErrorsKnown = present.Stats.RxErrors != nil
			iface.Stats.TxErrorsKnown = present.Stats.TxErrors != nil
		}
		iface.Auth = present.Auth != nil && *present.Auth
		if present.Members != nil || present.Attrs != nil {
			iface.Bridge = decodeNetifdBridge(present.Members, present.Attrs, present.VLANs)
		}
		if (iface.Stats.RxBytesKnown && iface.Stats.RxBytes < 0) ||
			(iface.Stats.TxBytesKnown && iface.Stats.TxBytes < 0) {
			return fmt.Errorf("%s: negative byte counter", name)
		}
		v[name] = iface
	}
	s.Interfaces = v
	// Answered — recorded explicitly rather than inferred from the map.
	//
	// A nil Interfaces map usually does mean "never asked", because a
	// successful empty reply decodes to an empty non-nil map. Usually is not a
	// contract: a device answering `null` lands on nil too, and any later
	// caller that reads absence-from-the-map as a statement about the kernel
	// would then be making a positive claim from a call that said nothing. The
	// consumer that needs the distinction is "this interface is not up" versus
	// "we could not see whether it is up", which is the same denied-vs-absent
	// rule everything else here follows.
	s.NetDevsFresh = true
	return nil
}

// netifdVLANPort is bridge.c bridge_dump_port's "%s%s%s%s": the name, then
// ":" with "t" (tagged) and/or "*" (PVID). A name never holds ':' (the
// kernel's dev_valid_name refuses it).
var netifdVLANPort = regexp.MustCompile(`^([^:\s]+)(?::(t?)(\*?))?$`)

// decodeNetifdBridge reads a bridge's bridge-members, bridge-attributes and
// bridge-vlans (bridge.c bridge_dump_info). Anything not in netifd's form
// leaves that part unknown rather than failing the whole status reply, which
// also carries every interface's counters.
func decodeNetifdBridge(members, attrs, vlans json.RawMessage) *NetifdBridge {
	b := &NetifdBridge{}
	if members != nil {
		// Every entry a distinct kernel interface name, as netifd prints its
		// member list; one entry not in that form leaves no member known.
		var names []*string
		malformed := json.Unmarshal(members, &names) != nil || names == nil
		seen := map[string]bool{}
		for _, name := range names {
			if name == nil || !validKernelName(*name) || seen[*name] {
				malformed = true
				break
			}
			seen[*name] = true
		}
		if malformed {
			b.MembersMalformed = true
		} else {
			b.Members = make([]string, 0, len(names))
			for _, name := range names {
				b.Members = append(b.Members, *name)
			}
		}
	}
	var a struct {
		VLANFiltering *bool `json:"vlan_filtering"`
	}
	if json.Unmarshal(attrs, &a) == nil && a.VLANFiltering != nil {
		b.AttributesKnown, b.VLANFiltering = true, *a.VLANFiltering
	}
	if vlans == nil {
		return b
	}
	var rows []struct {
		ID *int `json:"id"`
		// netifd always opens the array (bridge_dump_vlan), so a missing or
		// null one is not netifd's form.
		Ports *[]string `json:"ports"`
	}
	if json.Unmarshal(vlans, &rows) != nil || rows == nil {
		b.VLANsMalformed = true
		return b
	}
	for _, row := range rows {
		if row.ID == nil || *row.ID < 1 || *row.ID > 4094 || row.Ports == nil {
			b.VLANsMalformed = true
			return b
		}
		v := NetifdBridgeVLAN{ID: *row.ID}
		for _, port := range *row.Ports {
			m := netifdVLANPort.FindStringSubmatch(port)
			if m == nil || strings.HasSuffix(port, ":") {
				b.VLANsMalformed = true
				return b
			}
			v.Ports = append(v.Ports, NetifdVLANPort{Name: m[1], Tagged: m[2] == "t", PVID: m[3] == "*"})
		}
		b.VLANs = append(b.VLANs, v)
	}
	return b
}

// netifdSpeed is netifd's "%d%c" speed: Mb/s, then 'H' or 'F'.
var netifdSpeed = regexp.MustCompile(`^([0-9]{1,7})([HF])$`)

// parseNetifdSpeed reads netifd's "speed" string; nil when it is not in that
// form or out of range.
func parseNetifdSpeed(v string) (*int, bool) {
	m := netifdSpeed.FindStringSubmatch(v)
	if m == nil {
		return nil, false
	}
	n, _ := strconv.Atoi(m[1])
	if n <= 0 || n > maxPortSpeedMbps {
		return nil, false
	}
	return &n, m[2] == "H"
}

func decodeAPStatus(iface string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		var v struct {
			SSID    string   `json:"ssid"`
			BSSID   string   `json:"bssid"`
			Channel int      `json:"channel"`
			Freq    int      `json:"freq"`
			Airtime *Airtime `json:"airtime"`
			// Raw, and decoded apart below: a counter of an unexpected type
			// must cost only its own table, not the SSID, BSSID and airtime.
			RRM json.RawMessage `json:"rrm"`
			WNM json.RawMessage `json:"wnm"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		ap := s.ap(iface)
		ap.SSID, ap.BSSID, ap.Channel, ap.Freq = v.SSID, v.BSSID, v.Channel, v.Freq
		ap.Airtime = v.Airtime
		// Both tables come from an OpenWrt hostapd patch, not upstream, so
		// either may be missing on another build. A table with a field
		// missing or mistyped is treated as missing whole: a partial table is
		// a shape nobody has seen, and its other numbers would mean something
		// else.
		ap.RRM, ap.WNM = nil, nil
		var rrm struct {
			NeighborReportTx *uint64 `json:"neighbor_report_tx"`
		}
		if len(v.RRM) > 0 && json.Unmarshal(v.RRM, &rrm) == nil && rrm.NeighborReportTx != nil {
			ap.RRM = &RRMCounters{NeighborReportTx: *rrm.NeighborReportTx}
		}
		var wnm struct {
			QueryRx    *uint64 `json:"bss_transition_query_rx"`
			RequestTx  *uint64 `json:"bss_transition_request_tx"`
			ResponseRx *uint64 `json:"bss_transition_response_rx"`
		}
		if len(v.WNM) > 0 && json.Unmarshal(v.WNM, &wnm) == nil &&
			wnm.QueryRx != nil && wnm.RequestTx != nil && wnm.ResponseRx != nil {
			ap.WNM = &WNMCounters{BSSTransitionQueryRx: *wnm.QueryRx,
				BSSTransitionRequestTx: *wnm.RequestTx, BSSTransitionResponseRx: *wnm.ResponseRx}
		}
		// Counted here, where an answer actually arrived. APsFresh is decided
		// from these rather than from having intended to ask.
		s.apStatusOK++
		return nil
	}
}

func decodeAPClients(iface string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		var v struct {
			Freq    int `json:"freq"`
			Clients *map[string]struct {
				Signal     *int  `json:"signal"`
				Assoc      *bool `json:"assoc"`
				Authorized bool  `json:"authorized"`
				WDS        bool  `json:"wds"`
			} `json:"clients"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		// An answer without a client map ({} or "clients": null) is not an
		// empty AP: it counted nobody because it did not count. Only a present
		// map, possibly empty, is a measured population.
		if v.Clients == nil || *v.Clients == nil {
			return errors.New("get_clients reply carries no clients map")
		}
		// hostapd lists every station it holds state for: one that has only
		// authenticated, or is still held after leaving for another BSS,
		// carries "assoc": false. Only an associated station is a client of
		// this BSS; counting the rest would inflate the count and give a
		// roamed client a second, stale association. hostapd emits every
		// flag for every station, so an entry without one is unverified: it
		// is no sighting, the BSS's count is unknown (Clients stays nil) and
		// its listing incomplete (stationsUnverified, read by LiveStations),
		// while the stations flagged associated remain sightings.
		ap := s.ap(iface)
		ap.ClientsFreq = v.Freq
		// The MACs, not just how many there are. This call already carries
		// them and their RSSI; keeping only len() threw away the answer to
		// "which AP is this client on" that the grid then reported as unknown.
		//
		// Lower-cased on the way in. Measured on the reference WRT3200ACM:
		// hostapd.get_clients can return lower case while iwinfo.assoclist returns
		// upper case for the same station in the same minute,
		// and the clients table stores lower case. A join that did not
		// normalise would miss every row and look like an empty result.
		ap.Stations = make(map[string]LiveStation, len(*v.Clients))
		ap.Clients, ap.stationsUnverified = nil, false
		unverified := false
		for mac, c := range *v.Clients {
			if c.Assoc == nil {
				unverified = true
				continue
			}
			if !*c.Assoc {
				continue
			}
			ap.Stations[strings.ToLower(mac)] = LiveStation{Iface: iface, Signal: c.Signal,
				Authorized: c.Authorized, WDS: c.WDS}
		}
		if unverified {
			ap.stationsUnverified = true
		} else {
			n := len(ap.Stations)
			ap.Clients = &n
		}
		return nil
	}
}

func decodeAssoclist(iface string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		var v struct {
			Results []json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		decoded := make([]Station, 0, len(v.Results))
		for _, item := range v.Results {
			var st Station
			if err := json.Unmarshal(item, &st); err != nil {
				return err
			}
			var present struct {
				Signal    *int `json:"signal"`
				SignalAvg *int `json:"signal_avg"`
				RX        *struct {
					Bytes   *int64 `json:"bytes"`
					Packets *int64 `json:"packets"`
					Rate    *int64 `json:"rate"`
				} `json:"rx"`
				TX *struct {
					Bytes   *int64 `json:"bytes"`
					Packets *int64 `json:"packets"`
					Rate    *int64 `json:"rate"`
					Retries *int64 `json:"retries"`
					Failed  *int64 `json:"failed"`
				} `json:"tx"`
			}
			if err := json.Unmarshal(item, &present); err != nil {
				return err
			}
			st.Iface = iface
			st.PresenceKnown = true
			st.SignalKnown = present.Signal != nil
			st.SignalAvgKnown = present.SignalAvg != nil
			if present.RX != nil {
				st.RX.BytesKnown = present.RX.Bytes != nil
				st.RX.PacketsKnown = present.RX.Packets != nil
				st.RX.RateKnown = present.RX.Rate != nil
			}
			if present.TX != nil {
				st.TX.BytesKnown = present.TX.Bytes != nil
				st.TX.PacketsKnown = present.TX.Packets != nil
				st.TX.RateKnown = present.TX.Rate != nil
				st.TX.RetriesKnown = present.TX.Retries != nil
				st.TX.FailedKnown = present.TX.Failed != nil
			}
			st.TXQualityKnown = present.TX != nil && present.TX.Packets != nil &&
				present.TX.Retries != nil && present.TX.Failed != nil
			if (st.RX.BytesKnown && st.RX.Bytes < 0) ||
				(st.TX.BytesKnown && st.TX.Bytes < 0) ||
				(st.RX.RateKnown && st.RX.Rate < 0) ||
				(st.TX.RateKnown && st.TX.Rate < 0) {
				return errors.New("assoclist carried a negative byte counter or rate")
			}
			decoded = append(decoded, st)
		}
		s.Stations = append(s.Stations, decoded...)
		return nil
	}
}

func decodeSurvey(iface string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		var v struct {
			Results []json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		decoded := make([]Survey, 0, len(v.Results))
		for _, item := range v.Results {
			var survey Survey
			if err := json.Unmarshal(item, &survey); err != nil {
				return err
			}
			var present struct {
				MHz        *int    `json:"mhz"`
				Noise      *int    `json:"noise"`
				ActiveTime *int64  `json:"active_time"`
				BusyTime   *int64  `json:"busy_time"`
				RxTime     *uint64 `json:"rx_time"`
				TxTime     *uint64 `json:"tx_time"`
			}
			if err := json.Unmarshal(item, &present); err != nil {
				return err
			}
			survey.Iface = iface
			survey.PresenceKnown = true
			survey.MHzKnown = present.MHz != nil
			survey.NoiseKnown = present.Noise != nil
			survey.ActiveTimeKnown = present.ActiveTime != nil
			survey.BusyTimeKnown = present.BusyTime != nil
			survey.RxTimeKnown = present.RxTime != nil
			survey.TxTimeKnown = present.TxTime != nil
			if !survey.MHzKnown || !survey.ActiveTimeKnown || !survey.BusyTimeKnown {
				return errors.New("survey row omitted mhz, active_time, or busy_time")
			}
			if survey.MHz <= 0 || survey.ActiveTime < 0 || survey.BusyTime < 0 {
				return errors.New("survey row carried an invalid frequency or counter")
			}
			decoded = append(decoded, survey)
		}
		s.Surveys = append(s.Surveys, decoded...)
		return nil
	}
}

func decodeLogRows(raw json.RawMessage, s *Snapshot) error {
	rows, err := observability.DecodeLogRead(raw)
	if err != nil {
		return err
	}
	s.Logs, s.logReadOK = rows, true
	return nil
}

func decodeLogBootID(raw json.RawMessage, s *Snapshot) error {
	var response struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return err
	}
	bootID := strings.ToLower(strings.TrimSpace(response.Data))
	if !validBootID(bootID) {
		return errors.New("invalid kernel boot ID")
	}
	s.LogEpoch.BootID, s.logBootOK = bootID, true
	return nil
}

func decodeLogService(raw json.RawMessage, s *Snapshot) error {
	var services map[string]struct {
		Instances map[string]struct {
			Running bool  `json:"running"`
			PID     int64 `json:"pid"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(raw, &services); err != nil {
		return err
	}
	var pids []int64
	for _, instance := range services["log"].Instances {
		if instance.Running && instance.PID > 0 {
			pids = append(pids, instance.PID)
		}
	}
	if len(pids) != 1 {
		return fmt.Errorf("logd has %d running instances with a positive pid", len(pids))
	}
	s.LogEpoch.PID, s.logPIDOK = pids[0], true
	return nil
}

func validBootID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// decodeHostHints reads luci-rpc's ARP/neighbour/DHCP merge, keyed by MAC.
func decodeHostHints(raw json.RawMessage, s *Snapshot) error {
	var v map[string]struct {
		Name     string   `json:"name"`
		IPAddrs  []string `json:"ipaddrs"`
		IP6Addrs []string `json:"ip6addrs"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	for mac, h := range v {
		e := s.host(mac)
		e.IPv4, e.IPv6 = h.IPAddrs, h.IP6Addrs
		if h.Name != "" {
			e.Name = strings.TrimSuffix(h.Name, ".lan")
		}
	}
	return nil
}

// decodeNetworks reads netifd's interface dump into the subnets that decide
// whether a host is a client of this network or a neighbour on its uplink.
//
// Loopback is skipped: nothing in a host list is ever 127.x, and keeping it
// would let a bad address match something.
type networkCandidate struct {
	name, device, l3Device string
	up, defaultIPv4        bool
	addresses              []struct {
		address string
		mask    int
	}
}

func decodeMainIPv4Route(raw json.RawMessage, s *Snapshot) error {
	exec, err := topology.DecodeExecOutput(raw)
	if err != nil {
		return err
	}
	device, found, err := topology.ParseIPv4MainDefaultRoute(exec.Stdout)
	if err != nil {
		return err
	}
	s.mainIPv4RouteKnown = true
	if found {
		s.mainIPv4Device = device
	}
	return nil
}

func decodeNetworks(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Interface []struct {
			Name     string `json:"interface"`
			Up       bool   `json:"up"`
			Device   string `json:"device"`
			L3Device string `json:"l3_device"`
			IPv4     []struct {
				Address string `json:"address"`
				Mask    int    `json:"mask"`
			} `json:"ipv4-address"`
			Route []struct {
				Target string `json:"target"`
				Mask   int    `json:"mask"`
			} `json:"route"`
		} `json:"interface"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	candidates := make([]networkCandidate, 0, len(v.Interface))
	for _, i := range v.Interface {
		candidate := networkCandidate{name: i.Name, device: i.Device, l3Device: i.L3Device, up: i.Up}
		for _, route := range i.Route {
			if route.Target == "0.0.0.0" && route.Mask == 0 {
				candidate.defaultIPv4 = true
				break
			}
		}
		for _, a := range i.IPv4 {
			ip := net.ParseIP(a.Address)
			if ip == nil || ip.IsLoopback() {
				continue
			}
			if a.Mask < 0 || a.Mask > 32 {
				continue
			}
			candidate.addresses = append(candidate.addresses, struct {
				address string
				mask    int
			}{address: a.Address, mask: a.Mask})
		}
		candidates = append(candidates, candidate)
	}
	s.networkCandidates = candidates
	s.networkDumpKnown = true
	return nil
}

func (s *Snapshot) finalizeNetworks() error {
	if !s.networkDumpKnown || !s.mainIPv4RouteKnown {
		return nil
	}
	logical := ""
	if s.mainIPv4Device != "" {
		for _, match := range []func(networkCandidate) bool{
			func(candidate networkCandidate) bool { return candidate.l3Device == s.mainIPv4Device },
			func(candidate networkCandidate) bool {
				return candidate.l3Device == "" && candidate.device == s.mainIPv4Device
			},
			func(candidate networkCandidate) bool {
				return candidate.l3Device == "" && candidate.device == "" && candidate.name == s.mainIPv4Device
			},
		} {
			matches := []string{}
			for _, candidate := range s.networkCandidates {
				if candidate.up && candidate.defaultIPv4 && match(candidate) {
					matches = append(matches, candidate.name)
				}
			}
			if len(matches) > 1 {
				return fmt.Errorf("kernel route device %q maps to several logical interfaces: %s",
					s.mainIPv4Device, strings.Join(matches, ", "))
			}
			if len(matches) == 1 {
				logical = matches[0]
				break
			}
		}
		if logical == "" {
			return fmt.Errorf("kernel route device %q has no active logical interface", s.mainIPv4Device)
		}
	}

	networks := []Network{}
	for _, candidate := range s.networkCandidates {
		device := candidate.l3Device
		if device == "" {
			device = candidate.device
		}
		for _, address := range candidate.addresses {
			networks = append(networks, Network{Name: candidate.name,
				CIDR:     fmt.Sprintf("%s/%d", address.address, address.mask),
				Upstream: candidate.name == logical && logical != "", Device: device})
		}
	}
	uplinks := []topology.Uplink{}
	if s.mainIPv4Device != "" {
		uplinks = append(uplinks, topology.Uplink{DeviceID: s.DeviceID,
			Interface: s.mainIPv4Device, LogicalInterface: logical, Active: true})
	}
	s.Networks = networks
	s.Topology.Uplinks = uplinks
	s.askedNetworks = true
	s.topologyEvidence(topology.SourceDefaultRoute, len(uplinks))
	return nil
}

// decodeDHCPLeases adds the hostname the client asked to be called, which is
// often better than the reverse-DNS name in the hints.
func decodeDHCPLeases(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Leases []struct {
			MAC      string `json:"macaddr"`
			IP       string `json:"ipaddr"`
			Hostname string `json:"hostname"`
			Expires  int64  `json:"expires"`
		} `json:"dhcp_leases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	for _, l := range v.Leases {
		e := s.host(l.MAC)
		e.Lease = l.Expires
		if l.Hostname != "" {
			e.Name = l.Hostname
		}
		if l.IP != "" && !slices.Contains(e.IPv4, l.IP) {
			e.IPv4 = append(e.IPv4, l.IP)
		}
	}
	return nil
}

// host returns the entry for a MAC, creating it so the two sources can each
// fill in their half. MACs are normalised: the hints report them uppercase and
// the leases uppercase too, but nothing guarantees that stays true, and a client
// listed twice under two spellings is worse than one listed once.
func (s *Snapshot) host(mac string) *Host {
	mac = strings.ToLower(strings.TrimSpace(mac))
	for i := range s.Hosts {
		if s.Hosts[i].MAC == mac {
			return &s.Hosts[i]
		}
	}
	s.Hosts = append(s.Hosts, Host{MAC: mac})
	return &s.Hosts[len(s.Hosts)-1]
}

// ap returns the AP entry for an interface, creating it in place so the two
// hostapd calls can each fill in their half.
func (s *Snapshot) ap(iface string) *AP {
	for i := range s.APs {
		if s.APs[i].Iface == iface {
			return &s.APs[i]
		}
	}
	s.APs = append(s.APs, AP{Iface: iface})
	return &s.APs[len(s.APs)-1]
}

// ClientCount totals associated clients across APs, reporting whether the total
// is trustworthy.
//
// Two ways it is not, and they need saying together because standing on either
// one alone gets the other backwards.
//
// It is untrustworthy if any AP's count is missing: summing the ones that
// answered would draw a dip in the client-count graph that means "one radio did
// not reply", which is precisely the reading nobody would interpret correctly.
//
// It is equally untrustworthy if the AP LIST itself is incomplete, which is a
// different failure and invisible from the entries — a refused get_status
// leaves no entry at all, so the radio that did not answer is simply absent and
// what remains looks whole. APsFresh is the flag that knows, and it also says
// LiveStations is every associated client the last poll saw, across all of a
// device's APs, keyed by lower-case MAC.
//
// The bool is completeness, gated on APsFresh for the same reason ClientCount
// is: a stale or refused read must report "we do not know", not "nobody is
// connected". An AP whose station map is nil failed its get_clients call,
// which is also not an empty AP, and a batch short of a BSS the same poll
// discovered, or asking one that poll says is not an AP (apsMatchDiscovery),
// did not read every AP. When incomplete, the set
// still holds what the BSSes that did answer reported: never a whole answer,
// but each entry is a positive sighting, and dropping it would let the same
// MAC on another device look like that client's only association.
func (s *Snapshot) LiveStations() (LiveStationSet, bool) {
	complete := s.APsFresh && s.apsMatchDiscovery()
	out := LiveStationSet{}
	bands, _ := s.radioEvidence()
	for _, ap := range s.APs {
		// A failed get_clients (no map) or one listing a station without
		// its association flag did not list every client of that BSS.
		if ap.Stations == nil || ap.stationsUnverified {
			complete = false
		}
		if ap.Stations == nil {
			continue
		}
		key := s.IfaceRadios[ap.Iface]
		band, until := bands[key], time.Time{}
		if band != "" {
			until = s.radioInventoryExpiry(key)
		}
		for mac, st := range ap.Stations {
			mac = strings.ToLower(mac)
			st.Band, st.BandUntil = band, until
			out[mac] = append(out[mac], st)
		}
	}
	for mac := range out {
		sort.Slice(out[mac], func(i, j int) bool { return out[mac][i].Iface < out[mac][j].Iface })
	}
	return out, complete
}

// radioEvidence is each stable radio key's current band, from this snapshot's
// inventory, and the radios whose evidence contradicts itself. Both nil when
// the inventory has never been read or is stale: the same gate the per-radio
// telemetry uses, because a runtime interface name can be reassigned to
// another radio by a reconfiguration the stale copy predates.
//
// A radio is conflicted when the inventory's own evidence disagrees
// (InventoryRadio.BandConflict), when a BSS mapped to it reports, on this
// poll, a hostapd frequency outside the radio's band or other than the
// radio's own measured channel, or when two of its BSSes report different
// frequencies - with or without a band to compare against. A radio serves
// every BSS on one channel, so any of those says the interface map or the
// inventory is wrong for that radio (two 5 GHz radios share a band, and a
// reused interface name moved between them only differs in MHz), so none of
// its BSSes may carry a band and nothing may be counted under its key. A
// radio whose band is merely unknown is not conflicted.
func (s *Snapshot) radioEvidence() (bands map[string]string, conflicted map[string]bool) {
	if !s.RadiosKnown || s.RadiosStale {
		return nil, nil
	}
	bands = make(map[string]string, len(s.Radios))
	conflicted = map[string]bool{}
	measured := make(map[string]int, len(s.Radios))
	for _, r := range s.Radios {
		switch {
		case r.Key == "":
			continue
		case r.BandConflict():
			conflicted[r.Key] = true
		case r.CurrentBand() != "":
			bands[r.Key] = r.CurrentBand()
		}
		if !r.CurrentAmbiguous && r.CurrentMHz != nil && *r.CurrentMHz > 0 {
			measured[r.Key] = *r.CurrentMHz
		}
	}
	heard := map[string]int{}
	for _, ap := range s.APs {
		key := s.IfaceRadios[ap.Iface]
		if key == "" {
			continue
		}
		// Both of the BSS's own readings: get_status and get_clients.
		for _, freq := range [2]int{ap.Freq, ap.ClientsFreq} {
			if freq <= 0 {
				continue
			}
			if known, ok := bands[key]; ok && radio.BandForMHz(freq) != known {
				conflicted[key] = true
			}
			if mhz, ok := measured[key]; ok && mhz != freq {
				conflicted[key] = true
			}
			if previous, ok := heard[key]; ok && previous != freq {
				conflicted[key] = true
			}
			heard[key] = freq
		}
	}
	for key := range conflicted {
		delete(bands, key)
	}
	return bands, conflicted
}

// radioInventoryExpiry is when the inventory entry for one radio stops being
// trusted: its observation time plus the slow refresh interval, the same
// threshold RadiosStale applies at poll time. A band copied from it must not
// be served after that, whether or not a later poll has replaced it.
func (s *Snapshot) radioInventoryExpiry(key string) time.Time {
	for _, r := range s.Radios {
		if r.Key == key && r.InventoryObservedAt > 0 {
			return time.UnixMilli(r.InventoryObservedAt).Add(rediscoverInterval)
		}
	}
	return time.Time{}
}

// apsMatchDiscovery reports whether this poll's hostapd reads agree with what
// the same poll's discovery reads say the BSSes are.
//
// Short: the batch asks the cached candidates (hostapdIfaces: both discovery
// reads' last answers), and either discovery read in the same batch can name
// a BSS added since: iwinfo.devices, and getWirelessDevices (every interface
// it names, with or without a mode). Each is checked when it answered on this
// poll, so a failure of one does not hide what the other found. Both failing
// leaves the inventory refresh failed, which RadiosStale already reports.
//
// Contradicted: the batch was built from the previous modes, so it can ask an
// interface this poll's getWirelessDevices reply says is a mesh point or a
// station. Its answer was dropped (dropContradictedAPs), so the list is short
// of nothing but is not every BSS's reading either.
//
// Unvouched: the batch left a candidate out because the cached modes call it
// a mesh point or a station, and the same batch's getWirelessDevices read was
// attempted and failed. Whatever made that read due (its cadence, a retry, an
// apply) says the cache may no longer hold, and nothing on this poll confirms
// the exclusion: a station turned AP under the same name would be missing
// from the sum, which could read as zero. (pollModesLocked stops the next
// batches from excluding anything until a read answers.)
//
// Undiscovered: a discovery read was due on this poll and every one asked
// failed, or the last discovery attempt failed in full and none has answered
// since (discoveryUnconfirmed). The batch was built from a list the cadence
// says to re-check, and nothing re-checked it; a first BSS behind a cached
// empty list would leave zero hostapd reads and a "known" zero.
func (s *Snapshot) apsMatchDiscovery() bool {
	if s.apsContradicted {
		return false
	}
	if s.modeExcluded && s.radioInventoryAsked && !s.radioInventoryOK {
		return false
	}
	if (s.ifacesAsked || s.radioInventoryAsked || s.discoveryUnconfirmed) && !s.IfacesFresh && !s.radioInventoryOK {
		return false
	}
	asked := make(map[string]bool, len(s.APs))
	for _, ap := range s.APs {
		asked[ap.Iface] = true
	}
	// A WDS per-station netdev (`<ap>.sta<N>` beside its AP) is not a BSS and
	// the batch never asks it (clientIfaces), so its absence from the answers
	// is not a gap. Without this exemption a single 4-address station would
	// hold every count on the device unknown (#49).
	missing := func(listed []string, iface string) bool {
		return servesClients(s.IfaceModes, iface) && !asked[iface] && !isWDSStation(listed, iface)
	}
	if s.IfacesFresh {
		for _, iface := range s.Ifaces {
			if missing(s.Ifaces, iface) {
				return false
			}
		}
	}
	if s.radioInventoryOK {
		// Every named interface of the reply, mode-less and contested ones
		// included: those map to no radio but are still BSSes this batch
		// should have asked.
		for _, iface := range s.wirelessIfaces {
			if missing(s.wirelessIfaces, iface) {
				return false
			}
		}
	}
	return true
}

// dropContradictedAPs removes what this poll read from interfaces its own
// getWirelessDevices reply says do not serve clients. The batch was built
// from the previous modes, so it can ask a BSS just reconfigured as a mesh
// point or a station under the same runtime name; whatever its hostapd object
// (or its focused assoclist) answered is not a client reading, so no count,
// airtime, frequency, band or sighting may be taken from it by anything that
// reads the snapshot. The poll's counts are then unknown (apsMatchDiscovery),
// and the radio aggregates of that interface incomplete (AssocAnswered).
// Only a fresh reply counts: IfaceModes is set by the decode, never carried
// from the cache.
func (s *Snapshot) dropContradictedAPs() {
	if !s.radioInventoryOK {
		return
	}
	contradicted := func(iface string) bool { return !servesClients(s.IfaceModes, iface) }
	kept := s.APs[:0]
	for _, ap := range s.APs {
		if contradicted(ap.Iface) {
			s.apsContradicted = true
			continue
		}
		kept = append(kept, ap)
	}
	s.APs = kept
	stations := s.Stations[:0]
	for _, st := range s.Stations {
		if !contradicted(st.Iface) {
			stations = append(stations, st)
		}
	}
	s.Stations = stations
	for iface := range s.AssocAnswered {
		if contradicted(iface) {
			delete(s.AssocAnswered, iface)
		}
	}
}

// RadioClients counts the stations on each radio that has a BSS, keyed by the
// stable UCI radio key rather than the runtime interface name.
//
// All or nothing, like ClientCount: unknown when the AP list is incomplete or
// short of a BSS the same poll discovered, when any BSS could not count its
// clients, when any BSS maps to no radio of the current inventory (its
// stations could belong to any of them), when a BSS's radio has conflicting
// frequency evidence (the mapping itself is in doubt), or when the inventory
// cannot be trusted, or when one station is listed by BSSes of two different
// radios (mid-roam: which band it is on is in doubt). Each radio counts its
// distinct stations. Reporting the radios that did add up would show a dip on
// one band that means "one interface did not answer". A device with no BSS at
// all answers a known empty list.
func (s *Snapshot) RadioClients() ([]RadioClients, bool) {
	if !s.APsFresh || !s.apsMatchDiscovery() {
		return nil, false
	}
	// Before the empty answer too: "no BSS" rests on the inventory read that
	// classified the interfaces, and a stale one cannot vouch for it. A device
	// whose inventory was never read (no radios to read) keeps the empty answer.
	if s.RadiosStale {
		return nil, false
	}
	if len(s.APs) == 0 {
		return []RadioClients{}, true
	}
	if !s.RadiosKnown {
		return nil, false
	}
	inventory := make(map[string]bool, len(s.Radios))
	for _, r := range s.Radios {
		if r.Key != "" {
			inventory[r.Key] = true
		}
	}
	bands, conflicted := s.radioEvidence()
	byKey := map[string]*RadioClients{}
	// Stations, not per-BSS counts: during a roam two BSSes of one device can
	// both list a MAC in the same batch. Within one radio it is one client;
	// across two radios its band is in doubt, and so is the split.
	owner := map[string]string{}
	for _, ap := range s.APs {
		key := s.IfaceRadios[ap.Iface]
		if !inventory[key] || ap.Clients == nil || conflicted[key] {
			return nil, false
		}
		r := byKey[key]
		if r == nil {
			r = &RadioClients{Key: key, Band: bands[key]}
			byKey[key] = r
		}
		if ap.Stations == nil {
			r.Clients += *ap.Clients
			continue
		}
		for mac := range ap.Stations {
			if radio, ok := owner[mac]; ok {
				if radio != key {
					return nil, false
				}
				continue
			}
			owner[mac] = key
			r.Clients++
		}
	}
	out := make([]RadioClients, 0, len(byKey))
	for _, r := range byKey {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, true
}

// RadioClientsUntil is when the RadioClients answer stops being current: the
// earliest expiry of the inventory entries it rests on (radioInventoryExpiry).
// All of them, not only the radios it counts: the conflict and discovery
// checks behind it read the whole inventory. Zero when there is no inventory
// entry, so the answer (a device with no radios, no BSS) rests on none.
func (s *Snapshot) RadioClientsUntil() time.Time {
	var until time.Time
	for _, r := range s.Radios {
		if r.Key == "" {
			continue
		}
		if at := s.radioInventoryExpiry(r.Key); !at.IsZero() && (until.IsZero() || at.Before(until)) {
			until = at
		}
	}
	return until
}

// yes for a device with no AP interfaces at all: zero clients, known.
func (s *Snapshot) ClientCount() (int, bool) {
	// Gated on APsFresh, which is the only thing that knows whether the AP list
	// is an answer. `len(s.APs) > 0` was standing in for it and got the two
	// interesting cases backwards, in opposite directions.
	//
	// A device with NO AP interfaces — radios off, a switch, an AP whose WLAN
	// has not been applied yet — has zero wireless clients, and that is a fact.
	// Reported as unknown, it suppressed the dashboard's whole fleet total and
	// named the device as one that "did not report a client count", which it
	// had: it reported that it has none.
	//
	// Worse in the other direction: a device where SOME hostapd get_status
	// calls failed has entries for only the radios that answered. Summing those
	// and calling the result known is precisely the dip the dashboard's own
	// message says it refuses to draw — "adding up the rest would show a dip
	// that looks like clients leaving" — arrived at inside the function that
	// message trusts.
	//
	// APsFresh is true only when every AP interface we know about answered, and
	// true with an empty list when there was nothing to ask. Both cases right,
	// from the flag built for the question. A BSS that a discovery read in the
	// same batch named, and the batch did not ask, makes the sum short.
	if !s.APsFresh || !s.apsMatchDiscovery() {
		return 0, false
	}
	// Distinct stations: a client mid-roam that two BSSes both list in the
	// same batch is one client, not two.
	total := 0
	seen := map[string]bool{}
	for _, ap := range s.APs {
		// get_status answered and get_clients did not: the radio is there and
		// its population is not known. Still unknown, and not zero.
		if ap.Clients == nil {
			return 0, false
		}
		if ap.Stations == nil {
			total += *ap.Clients
			continue
		}
		for mac := range ap.Stations {
			if !seen[mac] {
				seen[mac] = true
				total++
			}
		}
	}
	return total, true
}

// decodeIfaces records the wireless interface list a poll discovered, for the
// next poll to use.
func decodeIfaces(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Devices *[]string `json:"devices"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	// {} or "devices": null is not an empty radio: it listed nothing because
	// it did not list. Only a present array, possibly empty, is an answer.
	if v.Devices == nil {
		return errors.New("iwinfo devices reply carries no devices list")
	}
	s.Ifaces = *v.Devices
	s.IfacesFresh = true
	return nil
}

// decodeIfaceModes records what each wireless interface is configured as.
//
// # The decode is deliberately narrow
//
// getWirelessDevices returns each interface's whole UCI config — including
// `key`, the wireless passphrase, in plaintext. Nothing here needs it and
// nothing here should hold it, so the narrow structs below name only
// operational fields and discard the rest rather than carrying the response in
// a map[string]any that some later log line might print.
func decodeIfaceModes(raw json.RawMessage, s *Snapshot) error {
	var v map[string]struct {
		Interfaces []struct {
			IfName  string `json:"ifname"`
			Section string `json:"section"`
			Config  struct {
				Mode string `json:"mode"`
				// Raw, so an SSID the device types oddly costs only the
				// roaming read-back's identity check, not the whole reply.
				SSID json.RawMessage `json:"ssid"`
				// The controller's ownership marker (render.OwnershipTag),
				// read when the reply carries it; the collector does not
				// import the renderer.
				Owned json.RawMessage `json:"oonfeewrt"`
				NR    json.RawMessage `json:"rrm_neighbor_report"`
				// Raw, because the device types them (JSON booleans in the
				// capture) where `uci get` would give strings.
				FT  json.RawMessage `json:"ieee80211r"`
				RRM json.RawMessage `json:"ieee80211k"`
				BTM json.RawMessage `json:"bss_transition"`
			} `json:"config"`
		} `json:"interfaces"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	inventory, err := radio.DecodeWirelessDevices(raw)
	if err != nil {
		return err
	}
	modes := map[string]string{}
	sections := map[string]string{}
	radios := map[string]string{}
	contested := map[string]bool{}
	// Two radios claiming one interface: neither claim can be trusted, so the
	// interface maps to no radio rather than to whichever came last. Checked
	// over every named interface, with or without a mode: the inventory
	// decoder keeps mode-less entries, so one would otherwise contest nothing.
	owners := map[string]string{}
	for radioKey, radio := range v {
		for _, i := range radio.Interfaces {
			if i.IfName == "" {
				continue
			}
			if owner, claimed := owners[i.IfName]; claimed && owner != radioKey {
				contested[i.IfName] = true
			}
			owners[i.IfName] = radioKey
		}
	}
	roaming := map[string]RoamingConfig{}
	for radioKey, radio := range v {
		for _, i := range radio.Interfaces {
			// Read with or without an ifname: a configured section whose
			// interface never came up is still configured.
			if i.Section == "" {
				continue
			}
			var ssid string
			if json.Unmarshal(i.Config.SSID, &ssid) != nil {
				ssid = ""
			}
			cfg := RoamingConfig{
				FT:             parseConfigFlag(i.Config.FT),
				RRM:            parseConfigFlag(i.Config.RRM),
				BTM:            parseConfigFlag(i.Config.BTM),
				NeighborReport: parseConfigFlag(i.Config.NR),
				SSID:           ssid,
				Radio:          radioKey,
				Mode:           i.Config.Mode,
				Owned:          ownershipMarked(i.Config.Owned),
			}
			if prev, seen := roaming[i.Section]; seen && (prev.Ambiguous || prev.Radio != radioKey) {
				cfg = RoamingConfig{Ambiguous: true}
			}
			roaming[i.Section] = cfg
		}
	}
	var configuredButAbsent []string
	for radioKey, radio := range v {
		for _, i := range radio.Interfaces {
			if i.Config.Mode == "" {
				continue
			}
			// A configured interface with NO ifname is the interesting one.
			//
			// It used to be dropped by the same condition that skipped junk,
			// and it is the exact signature of §5q: a section that applied
			// cleanly and whose interface the driver never brought into
			// existence. Discarding it is how "the mesh you configured does not
			// exist" became indistinguishable from "you configured no mesh".
			if i.IfName == "" {
				if i.Section != "" {
					configuredButAbsent = append(configuredButAbsent, i.Section)
				}
				continue
			}
			modes[i.IfName] = i.Config.Mode
			radios[i.IfName] = radioKey
			// Optional, and treated as such. The captured fixture carries
			// `section` on some entries and not others, so an interface without
			// one is attributed to the device rather than guessed at by mesh id
			// — the site model permits one mesh id on two bands, so a guess
			// would be wrong precisely where a mesh is most interesting.
			if i.Section != "" {
				sections[i.IfName] = i.Section
			}
		}
	}
	// A disputed interface maps to no radio, and its mode is not known either:
	// whichever claim came last would decide whether hostapd is asked about it.
	// Unknown is asked (servesClients), so its stations cannot be skipped.
	for iface := range contested {
		delete(radios, iface)
		delete(modes, iface)
	}
	named := make([]string, 0, len(owners))
	for iface := range owners {
		named = append(named, iface)
	}
	sort.Strings(named)
	sort.Strings(configuredButAbsent)
	s.IfaceModes = modes
	s.IfaceSections = sections
	s.IfaceRadios = radios
	s.wirelessIfaces = named
	s.radioInventory = inventory
	s.radioInventoryOK = true
	s.ConfiguredIfacesAbsent = configuredButAbsent
	s.WirelessRoaming = roaming
	if s.Topology.expected[TopologySourceWirelessDevices] > 0 {
		wireless, err := topology.DecodeWirelessDevices(raw)
		if err != nil {
			return err
		}
		s.Topology.Wireless = wireless
		s.topologyEvidence(TopologySourceWirelessDevices, len(wireless))
	}
	return nil
}

// ownershipMarked reports whether a read-back ownership option is the marker
// the renderer writes and the prune requires, the UCI string "1". The generic
// flag reading would also take "on" or a JSON true, neither of which an apply
// treats as ours.
func ownershipMarked(raw json.RawMessage) bool {
	var s string
	return json.Unmarshal(raw, &s) == nil && s == "1"
}

// parseConfigFlag reads a UCI boolean in either spelling the device uses.
//
// getWirelessDevices returns typed values (the captured `disabled` is a JSON
// boolean) while `uci get` returns strings, and UCI itself accepts several
// words for each state. Anything else is unrecognised rather than guessed.
func parseConfigFlag(raw json.RawMessage) ConfigFlag {
	// json.Unmarshal of `null` into a bool succeeds and leaves false, which
	// would read an absent value as a deliberate "off".
	if t := strings.TrimSpace(string(raw)); t == "" || t == "null" {
		return FlagNotSet
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			return FlagOn
		}
		return FlagOff
	}
	var n float64
	if json.Unmarshal(raw, &n) == nil {
		switch n {
		case 1:
			return FlagOn
		case 0:
			return FlagOff
		}
		return FlagUnrecognised
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "yes", "on", "true", "enabled":
			return FlagOn
		case "0", "no", "off", "false", "disabled":
			return FlagOff
		}
	}
	return FlagUnrecognised
}

func decodeRadioFrequencies(key string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		frequencies, err := radio.DecodeFrequencyList(raw)
		if err != nil {
			return err
		}
		if s.radioFrequencies == nil {
			s.radioFrequencies = map[string][]radio.Frequency{}
		}
		s.radioFrequencies[key] = frequencies
		return nil
	}
}

// hostapdIfaces is the interfaces whose hostapd objects a poll asks about: the
// cached iwinfo.devices list, plus every interface the last decoded
// getWirelessDevices reply named. The two disagree on real hardware (see the
// mesh note in buildCalls), and a BSS missing from one is still a BSS. Sorted
// and without duplicates.
func (p *poller) hostapdIfaces(ifaces []string) []string {
	p.mu.Lock()
	named := p.wirelessIfaces
	p.mu.Unlock()
	if len(named) == 0 {
		return ifaces
	}
	out := make([]string, 0, len(ifaces)+len(named))
	out = append(out, ifaces...)
	out = append(out, named...)
	sort.Strings(out)
	return slices.Compact(out)
}

// servesClients reports whether an interface is one whose associated stations
// are CLIENTS.
//
// Unknown means yes, which is the behaviour that existed before modes were
// read at all. Answering "no" for an interface whose mode was never read would
// let a denied call quietly stop counting real clients — the failure would be a
// number that is too low, with nothing anywhere saying so.
func servesClients(modes map[string]string, iface string) bool {
	m, known := modes[iface]
	if !known {
		return true
	}
	return m == "ap"
}

// clientIfaces is the subset of ifaces that has a hostapd object of its own to
// ask for clients. poll counts it and buildCalls asks it, so APsFresh compares
// the answers against exactly the questions that were put.
//
// Besides servesClients, it drops hostapd's WDS per-station interfaces. An AP
// with `wds '1'` gets one `<ap>.sta<N>` netdev per 4-address station, and
// iwinfo.devices lists it beside the AP it belongs to. It has no mode in
// getWirelessDevices (no UCI section), so servesClients assumes AP, and no
// `hostapd.<ap>.sta<N>` object exists: the two calls fail on every poll and
// APsFresh never comes true, which withholds the device's client count and the
// fleet total with it. The station itself is already in the parent's
// get_clients. Only dropped when the parent is listed too, so an interface
// that merely happens to be named like one is still asked.
func clientIfaces(ifaces []string, modes map[string]string) []string {
	var out []string
	for _, iface := range ifaces {
		if !servesClients(modes, iface) {
			continue
		}
		if isWDSStation(ifaces, iface) {
			continue
		}
		out = append(out, iface)
	}
	return out
}

// isWDSStation reports whether iface is a WDS per-station netdev of an AP in
// the same list.
func isWDSStation(ifaces []string, iface string) bool {
	parent := wdsStationParent(iface)
	return parent != "" && slices.Contains(ifaces, parent)
}

// wdsStationParent returns the AP interface a hostapd WDS per-station
// interface (`<ap>.sta<N>`) hangs off, or "" when the name is not one.
func wdsStationParent(iface string) string {
	i := strings.LastIndex(iface, ".sta")
	if i <= 0 || i+len(".sta") == len(iface) {
		return ""
	}
	for _, r := range iface[i+len(".sta"):] {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return iface[:i]
}

// discoverIfaces lists the wireless interfaces in a single call.
//
// Only adoption and the integration tests use it — the poll loop gets the same
// answer inside its batch. Kept because "what radios does this device have" is
// a reasonable one-off question.
func (p *poller) discoverIfaces(ctx context.Context, c *ubus.Client) ([]string, error) {
	var v struct {
		Devices []string `json:"devices"`
	}
	if err := c.Call(ctx, "iwinfo", "devices", nil, &v); err != nil {
		return nil, err
	}
	return v.Devices, nil
}

// discoverIfaceModes reads each wireless interface's configured mode in one
// call.
//
// Like discoverIfaces, the poll loop gets the same answer inside its batch;
// this exists for adoption and the integration tests, where "what is each of
// these interfaces for" is a reasonable one-off question.
func (p *poller) discoverIfaceModes(ctx context.Context, c *ubus.Client) (map[string]string, error) {
	return IfaceModes(ctx, c)
}

// IfaceModes reads each wireless interface's configured mode over an existing
// session.
//
// Exported because "did the mesh point actually come up" is a question worth
// asking from outside this package — a config that uci accepted and hostapd
// then refused looks identical in the config and completely different here.
func IfaceModes(ctx context.Context, c *ubus.Client) (map[string]string, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, "luci-rpc", "getWirelessDevices", nil, &raw); err != nil {
		return nil, err
	}
	var snap Snapshot
	if err := decodeIfaceModes(raw, &snap); err != nil {
		return nil, err
	}
	return snap.IfaceModes, nil
}

// needIfaces reports whether this poll should re-read the radio list.
func (p *poller) needIfaces() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A scheduled second look after an apply. Without it, the re-read triggered
	// by an apply lands in the seconds before a new interface exists and caches
	// its absence for the whole cadence.
	if !p.ifaceRefetchAt.IsZero() && !p.c.now().Before(p.ifaceRefetchAt) {
		return true
	}
	// The last discovery answered nothing: counts stay unknown until one
	// answers (apsMatchDiscovery reads discoveryUnconfirmed on every poll),
	// so ask again once the backoff allows. Ahead of the cadence check, which
	// a failed read leaves due and would otherwise re-ask on every poll.
	if p.discoveryUnconfirmed {
		return !p.c.now().Before(p.discoveryRetryAt)
	}
	return p.ifaceAt.IsZero() || p.c.now().Sub(p.ifaceAt) >= rediscoverInterval
}

// recordDiscoveryLocked updates the discovery latch from a batch: any
// discovery read that answered confirms the list; a batch that carried one
// and had none answer (each failed, or the batch failed whole) leaves it
// unconfirmed and schedules the next attempt. A batch with no discovery
// read changes nothing. Caller holds p.mu.
func (p *poller) recordDiscoveryLocked(snap Snapshot) {
	switch {
	case snap.Err == nil && (snap.IfacesFresh || snap.radioInventoryOK):
		p.discoveryUnconfirmed, p.discoveryFailures, p.discoveryRetryAt = false, 0, time.Time{}
	case snap.ifacesAsked || snap.radioInventoryAsked:
		at := snap.At
		if at.IsZero() {
			at = p.c.now()
		}
		p.discoveryUnconfirmed = true
		p.discoveryFailures++
		p.discoveryRetryAt = at.Add(discoveryBackoff(p.discoveryFailures))
	}
}

// discoveryBackoff is how long to wait after the nth consecutive discovery
// attempt that answered nothing: none after the first, so a transient
// failure is retried on the next poll, then a baseline interval doubling up
// to the rediscovery cadence. Coverage stays unknown throughout.
func discoveryBackoff(n int) time.Duration {
	if n <= 1 {
		return 0
	}
	wait := DefaultBaseline
	for i := 2; i < n && wait < rediscoverInterval; i++ {
		wait *= 2
	}
	return min(wait, rediscoverInterval)
}

// takeInventoryRetry reports whether a scheduled getWirelessDevices retry is
// due, and consumes it: the batch being built attempts it, and whether that
// attempt succeeds is reconcileRadios' business, not a reason to repeat it.
func (p *poller) takeInventoryRetry() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inventoryRetryAt.IsZero() || p.c.now().Before(p.inventoryRetryAt) {
		return false
	}
	p.inventoryRetryAt = time.Time{}
	return true
}

// needMeshPeers reports whether this poll should re-read mesh peer lists.
//
// Its own timer rather than needIfaces()'s, because it consumes what that fetch
// produces and would otherwise never fire — see the call site.
func (p *poller) needMeshPeers() bool {
	return p.meshAt.IsZero() || p.c.now().Sub(p.meshAt) >= rediscoverInterval
}

// needNetworks reports whether this poll should re-read the interface subnets.
func (p *poller) needNetworks() bool {
	return p.netAt.IsZero() || p.c.now().Sub(p.netAt) >= rediscoverInterval
}

// needBoard reports whether this poll should re-read the firmware identity.
//
// Rarely, but not never: the board is static until somebody flashes the device,
// and re-reading is the only way that gets noticed.
func (p *poller) needBoard() bool {
	return p.boardAt.IsZero() || p.c.now().Sub(p.boardAt) >= rediscoverInterval
}

func logCalls() []call {
	return []call{
		{inv: ubus.Invocation{Object: "file", Method: "read", Args: map[string]any{
			"path": bootIDPath,
		}}, decode: decodeLogBootID, optional: true},
		{inv: ubus.Invocation{Object: "service", Method: "list", Args: map[string]any{
			"name": "log", "verbose": true,
		}}, decode: decodeLogService, optional: true},
		{inv: ubus.Invocation{Object: "log", Method: "read", Args: map[string]any{
			"lines": 512, "stream": false,
		}}, decode: decodeLogRows, optional: true},
	}
}

// takeLogs is the cadence gate and attempt stamp. A denied optional call still
// waits until the next minute; a backwards controller clock is rebased rather
// than suppressing coverage until wall time catches up.
func (p *poller) takeLogs() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.c.now()
	elapsed := now.Sub(p.logAt)
	if !p.logAt.IsZero() && elapsed >= 0 && elapsed < p.logIntervalLocked() {
		return false
	}
	p.logAt = now
	return true
}

// rediscoverInterval governs the two facts that change only when a human
// changes them: the firmware identity and the list of radios. Asking for either
// every minute would add calls to every poll for an answer that is almost always
// the one we already have.
const rediscoverInterval = 15 * time.Minute

const logReadInterval = time.Minute

func (p *poller) logIntervalLocked() time.Duration {
	if p.logInterval > 0 {
		return p.logInterval
	}
	return logReadInterval
}

// decodeMeshPeers reads one mesh interface's peer list.
//
// Records that the question was ASKED and ANSWERED separately from what the
// answer was. Zero peers and a refused exec are different facts, and the state
// ladder has a different rung for each — collapsing them here would undo that
// two layers down, where nothing could tell them apart any more.
func decodeMeshPeers(iface string) func(json.RawMessage, *Snapshot) error {
	return func(raw json.RawMessage, s *Snapshot) error {
		var v struct {
			Code   int    `json:"code"`
			Stdout string `json:"stdout"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
		if s.MeshPeers == nil {
			s.MeshPeers = map[string][]meshlink.Peer{}
		}
		if v.Code != 0 {
			// The command ran and failed — an interface that went away between
			// the list and the call, most likely. Not an answer about peers.
			return nil
		}
		// A successful exec with no stations is a real zero, and the empty
		// slice is what says so: nil would read as "never asked".
		peers := meshlink.ParseStationDump(v.Stdout)
		if peers == nil {
			peers = []meshlink.Peer{}
		}
		s.MeshPeers[iface] = peers
		return nil
	}
}
