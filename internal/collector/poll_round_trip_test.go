package collector

import (
	"errors"
	"testing"
	"time"
)

func TestPollRoundTripTakesOutTheWANProbeWait(t *testing.T) {
	answered := time.Unix(100, 0)
	latency := 12.0
	probe := wanProbeCall().adaptiveWait
	full := func(d time.Duration) Snapshot { return Snapshot{Duration: d, AnsweredBy: answered} }
	paced := func(d, completed time.Duration, wan *WANProbe) Snapshot {
		s := full(d)
		s.pacedWait = probe
		s.setBusyDuration(completed)
		s.WAN = wan
		return s
	}
	lost := &WANProbe{Up: true, LossPct: 33.3, LatencyMS: &latency}
	clean := &WANProbe{Up: true, LatencyMS: &latency, spreadKnown: true, minMS: 11, maxMS: 13}
	// Replies of 10, 10 and 100 ms: ping ends on the 100 ms one, which the
	// mean (40 ms) would leave mostly inside the round trip.
	mean := 40.0
	wide := &WANProbe{Up: true, LatencyMS: &mean, spreadKnown: true, minMS: 10, maxMS: 100}
	unknown := &WANProbe{Up: true, LatencyMS: &latency}

	for _, tc := range []struct {
		name string
		snap Snapshot
		want time.Duration
		ok   bool
	}{
		{"plain full poll", full(45 * time.Millisecond), 45 * time.Millisecond, true},
		{"failed poll", func() Snapshot { s := full(3 * time.Second); s.Err = errors.New("timeout"); return s }(), 0, false},
		{"auxiliary poll", func() Snapshot { s := full(5 * time.Millisecond); s.WANOnly = true; return s }(), 0, false},
		{"batch never returned", Snapshot{Duration: time.Second}, 0, false},
		{"probe answered cleanly", paced(probe+62*time.Millisecond, probe, clean), 50 * time.Millisecond, true},
		{"probe lost a reply", paced(probe+time.Second, probe, lost), 0, false},
		{"probe did not decode", paced(probe+62*time.Millisecond, 0, nil), 0, false},
		{"probe faster than its own figures", paced(probe+5*time.Millisecond, probe, clean), 0, false},
		{"probe replies spread wide", paced(probe+150*time.Millisecond, probe, wide), 0, false},
		{"probe spread not reported", paced(probe+62*time.Millisecond, probe, unknown), 0, false},
	} {
		got, ok := tc.snap.PollRoundTrip()
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: round trip = %v, %v; want %v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
