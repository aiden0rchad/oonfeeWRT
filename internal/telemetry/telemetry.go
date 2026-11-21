// Package telemetry turns polls into series: a raw sample ring in RAM, drained
// every five minutes into SQLite rollups.
//
// The write shape is decision D4, and it is not negotiable. Raw samples never
// reach the database; one transaction per five-minute flush does. That was
// designed for NAND survival on a router and kept when the controller moved to
// a container, because it is simply the right shape — it keeps SQLite happy and
// makes the flush path testable. Do not "improve" it into per-sample inserts.
//
// Two rules the rest of the package exists to enforce:
//
//   - The device computes nothing. Rates, percentages and derived metrics are
//     all produced here, from raw readings, on hardware that has cycles.
//   - Counters are never stored. An interface byte counter is meaningless
//     without its predecessor, and storing raw counters would push the
//     wrap-and-reset problem onto every future reader of the data. Rates are
//     computed at ingest, once, where the previous reading and the device's
//     uptime are both in hand.
package telemetry

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// Kind identifies what a series measures. The set is closed: a screen that
// needs a new number needs a new kind here and a mapping in observe.go, not an
// ad-hoc query somewhere.
type Kind string

const (
	// Device-level, always collected (baseline tier).
	KindLoad1     Kind = "sys_load1"      // 1-minute load average
	KindMemUsed   Kind = "sys_mem_used"   // bytes in use, kernel's own "available" preferred
	KindMemPct    Kind = "sys_mem_pct"    // percent of total in use
	KindIfaceRx   Kind = "iface_rx_bps"   // bytes/sec, keyed by interface
	KindIfaceTx   Kind = "iface_tx_bps"   // bytes/sec, keyed by interface
	KindAPClients Kind = "ap_clients"     // associated stations, keyed by interface
	KindAPAirtime Kind = "ap_airtime_pct" // BSS load as a percentage, keyed by interface
	// Associated stations on the whole device, key empty. Recorded only when
	// every BSS was counted (collector.Snapshot.ClientCount), so a BSS that did
	// not answer leaves a gap, never a smaller total. Totals are read from
	// this, never summed from ap_clients, whose missing BSS just drops out.
	KindDeviceClients Kind = "device_clients"

	// Radio and per-station, focused tier only.
	KindChanBusy Kind = "chan_busy_pct" // channel utilization, keyed by interface
	KindStaRSSI  Kind = "sta_rssi"      // dBm, keyed by station MAC
	KindStaRx    Kind = "sta_rx_bps"    // bytes/sec, keyed by station MAC
	KindStaTx    Kind = "sta_tx_bps"    // bytes/sec, keyed by station MAC
	KindStaRetry Kind = "sta_retry_pct" // TX retries as a percentage of TX packets

	// Phase 4 quality series. Counter-derived ratios are deltas over one
	// observation interval; wifi-v1 is a fixed-arity score and is absent unless
	// every required input is known. It is never reweighted around a missing
	// component, which keeps scores comparable across devices and time.
	KindStaRetryDelta       Kind = "sta_retry_delta_pct"
	KindStaTXFailDelta      Kind = "sta_tx_fail_delta_pct"
	KindStaExperienceWiFiV1 Kind = "sta_experience_wifi_v1"

	// Radio series are keyed by the stable UCI wifi-device section (radio0,
	// radio1, ...), never a runtime phy/interface name.
	KindRadioUtilization  Kind = "radio_utilization_pct"
	KindRadioInterference Kind = "radio_interference_pct"
	KindRadioRXAirtime    Kind = "radio_rx_airtime_pct"
	KindRadioTXAirtime    Kind = "radio_tx_airtime_pct"
	KindRadioNoise        Kind = "radio_noise_dbm"
	KindRadioRetryDelta   Kind = "radio_retry_delta_pct"
	KindRadioTXFailDelta  Kind = "radio_tx_fail_delta_pct"
	KindRadioSignalAvg    Kind = "radio_signal_avg_dbm"
	// Associated stations per radio, from the baseline hostapd reads on every
	// poll. All or nothing per device: see collector.Snapshot.RadioClients.
	KindRadioClients Kind = "radio_clients"
	// One point per full poll, key empty: 1 when the poll produced a complete
	// per-radio split (radio_clients was recorded for it), 0 when it did not.
	// A bucket's count is its number of polls and its minimum says whether
	// every one of them split. No other series can say so: each is recorded
	// only by the polls that read its own source, so two polls that each
	// recorded a different series would pass as one poll that recorded both.
	KindPollRadioSplit Kind = "poll_radio_split"

	// Site-wide WAN health. Key is empty; the selected gateway is provenance in
	// the sample/query response rather than an interface-name identity.
	KindSiteWANLatency Kind = "site_wan_latency_ms"
	KindSiteWANLoss    Kind = "site_wan_loss_pct"
	KindSiteWANUp      Kind = "site_wan_up"
)

// IsRate reports a series derived from a counter difference rather than read
// directly. Rate series have no meaningful value for a single poll, which is
// why the first sample after a gap or a reboot produces nothing at all.
func (k Kind) IsRate() bool {
	switch k {
	case KindIfaceRx, KindIfaceTx, KindStaRx, KindStaTx:
		return true
	}
	return false
}

// SeriesKey identifies one series. Key is empty for device-wide series and
// carries an interface name or a station MAC otherwise.
type SeriesKey struct {
	DeviceID int64
	Kind     Kind
	Key      string
}

// Sample is one raw reading. float32 halves the ring's memory for a precision
// that no metric here comes close to needing — an RSSI of −52 dBm and a rate of
// 118 MB/s both survive it exactly. Poll is the reading's poll, as an offset
// from the store's poll base (0: not from a poll); it fills what would
// otherwise be padding, so the sample stays 16 bytes.
type Sample struct {
	TS   int64
	V    float32
	Poll uint32
}

// Rollup is one aggregated window, ready for the database.
type Rollup struct {
	SeriesKey
	TS  int64 // window start, aligned
	Avg float64
	Min float64
	Max float64
	Cnt int
	// PollFirst and PollLast are the lowest and highest identity of the polls
	// whose readings make up the window, or both 0 when any reading came from
	// no poll. Poll identities only grow within a process, each process
	// draws above every earlier one (SetPollGeneration), and a flush drains
	// every reading of a poll at once, so two flushes' rows for one window
	// never overlap, even across a restart or a clock step (see Store.Observe
	// and store.WriteRollups, which merges them).
	PollFirst int64
	PollLast  int64
}

// Options tune the store.
type Options struct {
	// Window is the rollup period. IMPLEMENTATION §3 fixes this at 5 minutes;
	// it is settable so tests do not have to.
	Window time.Duration

	// Capacity is the per-series ring depth. It must exceed one window's worth
	// of samples at the fastest poll rate, or a flush that runs late silently
	// loses the oldest readings.
	Capacity int

	// IdleWindows is how many consecutive empty windows retire a series. A
	// station that disconnects would otherwise keep its ring forever, and a busy
	// network churns through client MACs.
	IdleWindows int
}

// Defaults sized against the poll rates in DEVICE-BUDGET §4.2: a 5-minute
// window at the 5-second focused rate is 60 samples, so 128 leaves room for a
// flush that runs late without dropping the oldest reading.
const (
	DefaultWindow      = 5 * time.Minute
	DefaultCapacity    = 128
	DefaultIdleWindows = 3
)

func (o Options) withDefaults() Options {
	if o.Window <= 0 {
		o.Window = DefaultWindow
	}
	if o.Capacity <= 0 {
		o.Capacity = DefaultCapacity
	}
	if o.IdleWindows <= 0 {
		o.IdleWindows = DefaultIdleWindows
	}
	return o
}

// Store is the in-RAM sample ring for every live series.
//
// Safe for concurrent use: one goroutine per device writes into it and the
// maintenance tick drains it.
type Store struct {
	opts Options

	mu       sync.Mutex
	series   map[SeriesKey]*ring
	counters map[SeriesKey]*counterState
	ratios   map[SeriesKey]*ratioState
	quality  map[stationQualityKey]stationQualityState
	reboots  map[int64]*rebootState

	// Poll identities are pollBase plus a sequence number. The base is the
	// process's poll generation shifted past the sequence's 32 bits, so
	// identities from an earlier run (whose rows may still be in the database
	// for the same window, after a restart or a clock step) all lie below this
	// run's. poll is the identity offset of the Observe call in progress, 0
	// outside one.
	pollBase int64
	pollSeq  uint32
	poll     uint32

	// Windows, per device, that lost a reading to a full ring. Their rollups
	// carry no poll span: the polls left in a window no longer account for
	// every reading in it, so the radio-split record could vouch for a poll
	// whose failed split was the reading that was lost.
	lossy map[lossyWindow]bool
}

type lossyWindow struct {
	deviceID int64
	start    int64
}

// New returns an empty Store.
func New(opts Options) *Store {
	return &Store{
		opts:     opts.withDefaults(),
		series:   map[SeriesKey]*ring{},
		counters: map[SeriesKey]*counterState{},
		ratios:   map[SeriesKey]*ratioState{},
		quality:  map[stationQualityKey]stationQualityState{},
		reboots:  map[int64]*rebootState{},
		lossy:    map[lossyWindow]bool{},
	}
}

// SetPollGeneration draws this store's poll identities under a generation
// from store.DB.NextPollGeneration, one per process start. It must be called
// before anything is observed (samples already in the ring were drawn under
// the old base); a store that never gets one (a test) uses generation 0.
func (s *Store) SetPollGeneration(generation int64) error {
	if generation <= 0 || generation >= 1<<31 {
		return fmt.Errorf("telemetry: poll generation %d is outside 1..2^31-1", generation)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pollSeq != 0 {
		return fmt.Errorf("telemetry: poll generation set after %d polls were observed", s.pollSeq)
	}
	s.pollBase = generation << 32
	return nil
}

// beginPollLocked gives the Observe call in progress its poll identity. When
// the sequence runs out (2^32-1 polls in one process) readings carry none,
// so no row is bound to a poll rather than two polls sharing an identity.
func (s *Store) beginPollLocked() {
	s.poll = 0
	if s.pollSeq < math.MaxUint32 {
		s.pollSeq++
		s.poll = s.pollSeq
	}
}

// Gauge records a value that was read directly.
func (s *Store) Gauge(k SeriesKey, ts int64, v float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendLocked(k, ts, v)
}

func (s *Store) appendLocked(k SeriesKey, ts int64, v float64) {
	r := s.series[k]
	if r == nil {
		r = newRing(s.opts.Capacity)
		s.series[k] = r
	}
	if lost, ok := r.append(Sample{TS: ts, V: float32(v), Poll: s.poll}); ok {
		window := int64(s.opts.Window.Seconds())
		s.lossy[lossyWindow{k.DeviceID, lost.TS - lost.TS%window}] = true
	}
}

// Window is the rollup period this store aggregates into. The maintainer reads
// it rather than keeping its own copy: a tick period and a window that disagree
// produce a flush that silently drains nothing, which looks exactly like a
// working system with no data.
func (s *Store) Window() time.Duration { return s.opts.Window }

// Len reports how many live series the store holds, for the Management
// Overhead readout and for tests.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.series)
}

// ForgetDevice removes every in-memory sample and derivation baseline owned by
// a device. SQLite may reuse an INTEGER PRIMARY KEY after un-adoption; keeping
// any state under that number would attach the removed router's history to the
// next router that receives it.
func (s *Store) ForgetDevice(deviceID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.series {
		if k.DeviceID == deviceID {
			delete(s.series, k)
		}
	}
	s.forgetCounters(deviceID)
	delete(s.reboots, deviceID)
	for w := range s.lossy {
		if w.deviceID == deviceID {
			delete(s.lossy, w)
		}
	}
}

// Flush drains every window that has completely elapsed and returns the
// rollups, sorted for a deterministic write order.
//
// Only completed windows: the one `now` falls inside is still filling, and
// emitting it would write a partial average that a later flush could not
// correct without a read-modify-write on every tick.
func (s *Store) Flush(now time.Time) []Rollup {
	cutoff := now.Truncate(s.opts.Window).Unix()

	s.mu.Lock()
	defer s.mu.Unlock()

	// Age out baselines that no series retirement can reach: a counter whose
	// first reading never produced a sample has state but no ring, and the
	// iface_up pseudo-key is never a series at all.
	s.expireStale(now.Unix(), now.Add(-time.Duration(s.opts.IdleWindows)*s.opts.Window).Unix())

	var out []Rollup
	for k, r := range s.series {
		rolled := r.drain(cutoff, int64(s.opts.Window.Seconds()), s.pollBase)
		for _, w := range rolled {
			w.SeriesKey = k
			if s.lossy[lossyWindow{k.DeviceID, w.TS}] {
				w.PollFirst, w.PollLast = 0, 0
			}
			out = append(out, w)
		}
		if len(rolled) > 0 {
			r.idle = 0
			continue
		}
		// Retire a series that has produced nothing for several windows, along
		// with any counter baseline it left behind. Keeping them is a slow leak
		// keyed by client MAC, which is the one key guaranteed to churn.
		if r.empty() {
			r.idle++
			if r.idle >= s.opts.IdleWindows {
				delete(s.series, k)
				delete(s.counters, k)
			}
		}
	}
	// Every reading of a window before the cutoff has now been drained. A
	// window that lost a reading may have lost the one that mattered, a poll's
	// failed split, with nothing else of that poll left to drain: its rows
	// above carry no span, but a window none of whose rows were drained would
	// leave the record an earlier flush stored vouching for polls it no longer
	// counts. So the device's split record for every such window is written
	// again without a span (and with no reading), which no later flush gives
	// back: store.WriteRollups never restores a span to a row without one.
	emitted := map[lossyWindow]bool{}
	for _, w := range out {
		if w.Kind == KindPollRadioSplit && w.Key == "" {
			emitted[lossyWindow{w.DeviceID, w.TS}] = true
		}
	}
	for w := range s.lossy {
		if w.start >= cutoff {
			continue
		}
		delete(s.lossy, w)
		split := SeriesKey{DeviceID: w.deviceID, Kind: KindPollRadioSplit}
		if _, polled := s.series[split]; polled && !emitted[w] {
			out = append(out, Rollup{SeriesKey: split, TS: w.start})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TS != out[j].TS {
			return out[i].TS < out[j].TS
		}
		if out[i].DeviceID != out[j].DeviceID {
			return out[i].DeviceID < out[j].DeviceID
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// ring is a fixed-size circular buffer of samples for one series.
type ring struct {
	buf  []Sample
	head int // next write position
	n    int // live samples, <= len(buf)
	idle int // consecutive flushes that produced nothing
}

func newRing(capacity int) *ring { return &ring{buf: make([]Sample, capacity)} }

func (r *ring) empty() bool { return r.n == 0 }

// append adds a sample, returning the one it overwrote when the ring was full.
func (r *ring) append(s Sample) (Sample, bool) {
	// At capacity the oldest sample is overwritten. That is the intended
	// behaviour — a stalled flush must not grow memory without bound — and the
	// capacity is chosen so it cannot happen during normal operation.
	lost, full := r.buf[r.head], r.n == len(r.buf)
	r.buf[r.head] = s
	r.head = (r.head + 1) % len(r.buf)
	if !full {
		r.n++
	}
	return lost, full
}

// samples returns the live samples in chronological order.
func (r *ring) samples() []Sample {
	out := make([]Sample, 0, r.n)
	start := (r.head - r.n + len(r.buf)) % len(r.buf)
	for i := range r.n {
		out = append(out, r.buf[(start+i)%len(r.buf)])
	}
	return out
}

// drain aggregates and removes every sample older than cutoff, grouped into
// windows of windowSec seconds. A window's poll span is set only when every
// reading in it came from a poll.
func (r *ring) drain(cutoff, windowSec, pollBase int64) []Rollup {
	if r.n == 0 || windowSec <= 0 {
		return nil
	}
	all := r.samples()
	byWindow := map[int64][]Sample{}
	var kept []Sample
	for _, smp := range all {
		start := smp.TS - smp.TS%windowSec
		if start >= cutoff {
			kept = append(kept, smp)
			continue
		}
		byWindow[start] = append(byWindow[start], smp)
	}
	if len(byWindow) == 0 {
		return nil
	}

	starts := make([]int64, 0, len(byWindow))
	for start := range byWindow {
		starts = append(starts, start)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })

	out := make([]Rollup, 0, len(starts))
	for _, start := range starts {
		smps := byWindow[start]
		w := Rollup{TS: start, Cnt: len(smps)}
		sum := 0.0
		var first, last uint32
		polled := true
		for i, smp := range smps {
			v := float64(smp.V)
			sum += v
			if i == 0 || v < w.Min {
				w.Min = v
			}
			if i == 0 || v > w.Max {
				w.Max = v
			}
			polled = polled && smp.Poll != 0
			if i == 0 || smp.Poll < first {
				first = smp.Poll
			}
			last = max(last, smp.Poll)
		}
		w.Avg = sum / float64(len(smps))
		if polled {
			w.PollFirst, w.PollLast = pollBase+int64(first), pollBase+int64(last)
		}
		out = append(out, w)
	}

	// Rewrite the ring with only what is still accumulating.
	r.head, r.n = 0, 0
	for _, smp := range kept {
		r.append(smp)
	}
	return out
}
