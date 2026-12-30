package telemetry

import (
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

// WireGuard peer traffic (Phase 33). wg's transfer counters are cumulative
// bytes per peer since the peer was configured or its interface created,
// read every collector.WireGuardInterval. A peer's two rates are recorded
// only together, from two consecutive readings of the same peer:
//
//   - never on the first reading of a peer, nor after a reading that did not
//     list it (removed, or its interface gone) or a device restart
//     (forgetCounters): there is no baseline;
//   - never across a reset: either counter lower than its baseline means the
//     peer or interface was recreated, and both become the new baseline, so
//     the direction that happened to grow is not published across it;
//   - never when the router's uptime is unknown or shorter than the time
//     since the baseline, nor unless both readings carry the same verified
//     kernel boot ID (read on both sides of the wg reads): the router booted
//     in between, and its counters restarted even if they have already
//     passed the old values. Uptime alone misses a boot near the sample
//     boundary, because the poll times and the router's uptime are not
//     taken at the same instant;
//   - never across a gap longer than wgMaxSpan (missed reads): the traffic
//     would be spread over a span it may not have happened in;
//   - never above maxPlausibleBps.
//
// One case cannot be told apart: a peer removed and re-added on the same
// interface between two reads whose counters both grew past the old values
// by the next read looks like continuity. Within one five-minute read that
// overstates at most that interval's rate.
//
// There is no 32-bit wrap: the counters are 64-bit in the kernel and printed
// as such (src_show.c:341-346), and ParseWireGuard refuses values above 2^53.

// wgMaxSpan is the longest time, in seconds, two counter readings may be apart.
const wgMaxSpan = int64(2 * collector.WireGuardInterval / time.Second)

// WireGuardPeerKey is a peer's series key: its interface and public key,
// joined by a space, which neither contains.
func WireGuardPeerKey(iface, publicKey string) string { return iface + " " + publicKey }

// wgRates is one peer's receive and send rates under the rules above.
// uptime < 0 means unknown; boot "" means the boot ID was not proven.
func (s *Store) wgRates(dev int64, key string, ts, uptime int64, boot string, rx, tx uint64) (rxRate, txRate float64, ok bool) {
	krx := SeriesKey{DeviceID: dev, Kind: KindWGPeerRx, Key: key}
	ktx := SeriesKey{DeviceID: dev, Kind: KindWGPeerTx, Key: key}
	srx, stx := s.counters[krx], s.counters[ktx]
	s.counters[krx] = &counterState{last: rx, lastTS: ts, valid: true, boot: boot}
	s.counters[ktx] = &counterState{last: tx, lastTS: ts, valid: true, boot: boot}
	if srx == nil || stx == nil || !srx.valid || !stx.valid || srx.lastTS != stx.lastTS {
		return 0, 0, false
	}
	if boot == "" || srx.boot != boot || stx.boot != boot {
		return 0, 0, false
	}
	span := ts - srx.lastTS
	if span <= 0 || span > wgMaxSpan || uptime < 0 || uptime < span || rx < srx.last || tx < stx.last {
		return 0, 0, false
	}
	rxRate, txRate = float64(rx-srx.last)/float64(span), float64(tx-stx.last)/float64(span)
	if rxRate > maxPlausibleBps || txRate > maxPlausibleBps {
		return 0, 0, false
	}
	return rxRate, txRate, true
}

// observeWireGuard records each peer's rates from a read that found peers,
// and drops the baselines of peers a definite read no longer lists. An
// unavailable read changes nothing: the next good read is judged against
// the gap rule. uptime < 0 means the poll gave no uptime.
func (s *Store) observeWireGuard(dev, ts, uptime int64, r *collector.WireGuardRead) {
	if r == nil || r.State == collector.WireGuardUnavailable {
		return
	}
	listed := map[string]bool{}
	for _, iface := range r.Interfaces {
		for _, peer := range iface.Peers {
			key := WireGuardPeerKey(iface.Name, peer.PublicKey)
			if peer.RXBytes == nil || peer.TXBytes == nil {
				continue // not listed: its baseline is dropped below
			}
			listed[key] = true
			rx, tx, ok := s.wgRates(dev, key, ts, uptime, r.BootID, uint64(*peer.RXBytes), uint64(*peer.TXBytes))
			if ok {
				s.appendLocked(SeriesKey{DeviceID: dev, Kind: KindWGPeerRx, Key: key}, ts, rx)
				s.appendLocked(SeriesKey{DeviceID: dev, Kind: KindWGPeerTx, Key: key}, ts, tx)
			}
		}
	}
	for k := range s.counters {
		if k.DeviceID == dev && (k.Kind == KindWGPeerRx || k.Kind == KindWGPeerTx) && !listed[k.Key] {
			delete(s.counters, k)
		}
	}
}
