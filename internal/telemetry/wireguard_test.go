package telemetry

import (
	"context"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// A peer's rate comes only from two consecutive readings of that peer: none
// on its first reading, across a counter reset, across a gap longer than two
// read intervals, after a read that did not list it, or after a restart
// (shorter uptime, or a different or unproven boot ID); an unavailable read
// changes no baseline.
func TestWireGuardPeerRatesFollowTheBaselineRules(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	const key = "XMP4KDi6cmAgPkWQzgPQDhZj1B9qUWcUT1yV1r4hZqA="
	uptime := int64(10000)
	boot := "boot-a"
	read := func(ts int64, peers ...integrations.WireGuardPeer) {
		snap := snapshot(1, ts, uptime+ts)
		r := &collector.WireGuardRead{State: collector.WireGuardNoPeers, BootID: boot,
			Interfaces: []integrations.WireGuardInterface{{Name: "wg0", Peers: peers}}}
		if len(peers) > 0 {
			r.State = collector.WireGuardPeers
		}
		snap.WireGuard = r
		s.Observe(ctx, snap)
	}
	peer := func(rx, tx int64) integrations.WireGuardPeer {
		return integrations.WireGuardPeer{PublicKey: key, HandshakeState: "never", RXBytes: &rx, TXBytes: &tx}
	}
	read(300, peer(1000, 500))    // first reading: baseline only
	read(600, peer(31000, 3500))  // rate: 100 B/s rx, 10 B/s tx
	read(900, peer(100, 50))      // reset: rebase, no rate
	read(1200, peer(3100, 350))   // rate from the reset baseline: 10 B/s, 1 B/s
	read(2700, peer(9000, 900))   // a 1500 s gap: no rate, rebase
	read(3000)                    // the peer is not listed: baseline dropped
	read(3300, peer(12000, 1200)) // back: first reading again
	unavailable := snapshot(1, 3600, uptime+3600)
	unavailable.WireGuard = &collector.WireGuardRead{State: collector.WireGuardUnavailable, Reason: "x"}
	s.Observe(ctx, unavailable)
	read(3900, peer(15000, 1500))  // the unavailable read kept the baseline: 600 s, 5 B/s, 0.5 B/s
	uptime, boot = -3000, "boot-b" // restart: uptime drops
	read(4200, peer(16000, 1600))  // no rate after a restart
	read(4500, peer(19000, 1000))  // tx fell, rx grew: a reset, so neither direction
	read(4800, peer(22000, 1300))  // rate again: 10 B/s, 1 B/s
	noUptime := snapshot(1, 5100, uptime+5100)
	noUptime.UptimeUnknown = true
	noUptime.WireGuard = &collector.WireGuardRead{State: collector.WireGuardPeers, BootID: boot,
		Interfaces: []integrations.WireGuardInterface{{Name: "wg0", Peers: []integrations.WireGuardPeer{peer(25000, 1600)}}}}
	s.Observe(ctx, noUptime)          // a restart cannot be ruled out: no rate
	uptime, boot = 200-5400, "boot-c" // booted 200 s before this read, counters already past the old ones
	read(5400, peer(90000, 9000))     // no rate: the router booted since the baseline

	type pt struct {
		kind Kind
		ts   int64
	}
	got := map[pt]float64{}
	// Drained in two parts, so the store's raw window keeps every sample;
	// the first drain is at the last read, so no baseline ages out.
	collect := func(now int64) {
		for _, r := range s.Flush(at(now)) {
			if r.Kind == KindWGPeerRx || r.Kind == KindWGPeerTx {
				if r.Key != WireGuardPeerKey("wg0", key) {
					t.Errorf("series key = %q", r.Key)
				}
				got[pt{r.Kind, r.TS}] = r.Avg
			}
		}
	}
	collect(5400)
	read(5700, peer(93000, 9300))    // same boot: 10 B/s, 1 B/s
	uptime, boot = 10-6000, "boot-d" // an early-boot reading: counters restarted, rebase
	read(6000, peer(100, 10))
	// The router boots again just after it. The next uptime exactly meets
	// the span and passes the device's restart tolerance, and both counters
	// have grown past the old values: uptime alone would publish a rate;
	// the boot ID does not.
	uptime, boot = 300-6300, "boot-e"
	read(6300, peer(4000, 400))
	boot = "" // the boot ID was not proven on this read: no rate, and no baseline for the next
	read(6600, peer(7000, 700))
	boot = "boot-e"
	read(6900, peer(10000, 1000))
	read(7200, peer(13000, 1300)) // same proven boot again: 10 B/s, 1 B/s
	collect(100000)
	want := map[pt]float64{
		{KindWGPeerRx, 600}: 100, {KindWGPeerTx, 600}: 10,
		{KindWGPeerRx, 1200}: 10, {KindWGPeerTx, 1200}: 1,
		{KindWGPeerRx, 3900}: 5, {KindWGPeerTx, 3900}: 0.5,
		{KindWGPeerRx, 4800}: 10, {KindWGPeerTx, 4800}: 1,
		{KindWGPeerRx, 5700}: 10, {KindWGPeerTx, 5700}: 1,
		{KindWGPeerRx, 7200}: 10, {KindWGPeerTx, 7200}: 1,
	}
	for k, w := range want {
		if v, ok := got[k]; !ok || v != w {
			t.Errorf("%+v = %v (present %v), want %v", k, v, ok, w)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected sample %+v = %v", k, v)
		}
	}
}
