package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// CPU utilisation, read from the kernel's /proc/stat through rpcd's
// file.read inside the poll's own batch: no request of its own, though its
// bytes count toward the size at which ubus.Batch splits a batch.
//
// /proc/stat holds counters, not a percentage: jiffies each CPU has spent in
// each state since boot. A share of time busy exists only between two
// readings, so this poller keeps the previous reading and reports
//
//	busy% = Δbusy / (Δbusy + Δidle)
//
// per core and for the "cpu" line that sums them. Every case where the two
// readings may not be measuring the same interval of the same counters gives
// no figure rather than a guessed one: the first reading, a router restart, a
// counter that went backwards (reset or wrap), a reading that is not from the
// immediately preceding full poll (a gap), and a change in which cores the
// kernel lists. Each says why it is settling. A denied, missing or unreadable
// read says why it is unavailable. None of them is ever a zero.

// cpuStatPath is the one file this reads for counters. Every shipped ACL
// grants it (deploy/acl/*.json, "/proc/stat": ["read"]), as has every ACL
// since the first commit. bootIDPath is the kernel's boot ID, granted in every
// shipped ACL since Phase 4 and already read for router logs: two readings
// are compared only when both carry the same one.
const (
	cpuStatPath = "/proc/stat"
	bootIDPath  = "/proc/sys/kernel/random/boot_id"
)

// CPUState says whether a poll produced a CPU figure and, if not, which kind
// of "no".
type CPUState string

const (
	// CPUNotRead: this snapshot carries no CPU reading at all (an auxiliary
	// poll, a failed poll, a hand-built snapshot).
	CPUNotRead CPUState = ""
	// CPUMeasured: Total holds busy over total between this poll's reading
	// and the previous one.
	CPUMeasured CPUState = "measured"
	// CPUSettling: the read worked but there is no comparable earlier
	// reading yet (first sample, restart, counter reset or wrap, gap).
	CPUSettling CPUState = "settling"
	// CPUUnavailable: the read was refused, the file is missing, or its
	// contents are not CPU counters.
	CPUUnavailable CPUState = "unavailable"
)

// CPUReading is one poll's CPU figure, or the reason it has none.
type CPUReading struct {
	State CPUState
	// Reason is set for settling and unavailable, in words for a person.
	Reason string
	// Total is the whole device's busy share in percent, 0–100. Set only
	// when State is CPUMeasured.
	Total float64
	// Cores is each core's busy share in kernel order. A core that the
	// previous reading did not list (hotplug) has Known false.
	Cores []CoreCPU
	// Interval is the time between the two readings compared.
	Interval time.Duration
}

// Measured reports the total busy share when there is one.
func (r CPUReading) Measured() (float64, bool) {
	return r.Total, r.State == CPUMeasured
}

// CoreCPU is one core's busy share.
type CoreCPU struct {
	Name  string // "cpu0", "cpu1", ...
	Pct   float64
	Known bool
}

// cpuCounters is one "cpu" or "cpuN" line: the eight time fields
// user nice system idle iowait irq softirq steal. guest and guest_nice are
// left out because the kernel already counts them inside user and nice.
type cpuCounters struct {
	name string
	n    [8]uint64
}

const cpuIdle, cpuIowait = 3, 4

// cpuSample is one decoded read of /proc/stat. all is the summary "cpu" line.
type cpuSample struct {
	all   cpuCounters
	cores []cpuCounters
}

// cpuBaseline is the previous reading the next one is compared with.
type cpuBaseline struct {
	sample cpuSample
	at     time.Time
	uptime int64
	bootID string
	// maxGap is the longest the next reading may be away and still count as
	// the next poll.
	maxGap time.Duration
}

func cpuStatCall() call {
	return call{
		inv: ubus.Invocation{Object: "file", Method: "read",
			Args: map[string]any{"path": cpuStatPath}},
		decode:   decodeCPUStat,
		optional: true,
		cpuStat:  true,
	}
}

// cpuBootIDCall reads the kernel boot ID just before (before) or just after
// the /proc/stat read.
func cpuBootIDCall(before bool) call {
	decode := func(raw json.RawMessage, s *Snapshot) error {
		id, err := decodeBootID(raw)
		if err != nil {
			return err
		}
		if before {
			s.cpuBootBefore = id
		} else {
			s.cpuBootAfter = id
		}
		return nil
	}
	return call{
		inv: ubus.Invocation{Object: "file", Method: "read",
			Args: map[string]any{"path": bootIDPath}},
		decode:   decode,
		optional: true,
	}
}

func decodeBootID(raw json.RawMessage) (string, error) {
	var v struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", errors.New("file.read did not answer with a data field")
	}
	id := strings.ToLower(strings.TrimSpace(v.Data))
	if !validBootID(id) {
		return "", errors.New("invalid kernel boot ID")
	}
	return id, nil
}

func decodeCPUStat(raw json.RawMessage, s *Snapshot) error {
	var v struct {
		Data *string `json:"data"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return errors.New("file.read did not answer with a data field")
	}
	if v.Data == nil {
		return errors.New("file.read returned no data")
	}
	sample, err := parseProcStat(*v.Data)
	if err != nil {
		return err
	}
	s.cpuSample = &sample
	return nil
}

// parseProcStat reads the "cpu" summary line and every "cpuN" line. A file
// without the summary line, or with a cpu line of fewer than the four fields
// every kernel since 2.4 prints, is refused rather than partly used. Errors
// carry only controller-written text and validated, length-bounded names,
// never the router's own bytes: they reach logs and the device detail.
func parseProcStat(data string) (cpuSample, error) {
	var out cpuSample
	haveAll := false
	for line := range strings.SplitSeq(data, "\n") {
		if !strings.HasPrefix(line, "cpu") {
			continue
		}
		fields := strings.Fields(line)
		name := fields[0]
		if name != "cpu" {
			// "cpu" and at most five digits: a 16-bit index, written without
			// padding, so no name can be long.
			if len(name) > 8 || len(name) > 4 && name[3] == '0' {
				return cpuSample{}, errors.New("a line starting \"cpu\" is neither the summary nor a numbered core")
			}
			if _, err := strconv.ParseUint(name[3:], 10, 16); err != nil {
				return cpuSample{}, errors.New("a line starting \"cpu\" is neither the summary nor a numbered core")
			}
		}
		if len(fields) < 5 {
			return cpuSample{}, fmt.Errorf("%s has %d counters, want at least 4", name, len(fields)-1)
		}
		c := cpuCounters{name: name}
		for i := 0; i < len(c.n) && i+1 < len(fields); i++ {
			v, err := strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				return cpuSample{}, fmt.Errorf("%s counter %d is not a whole number", name, i+1)
			}
			c.n[i] = v
		}
		if name == "cpu" {
			if haveAll {
				return cpuSample{}, errors.New("two summary cpu lines")
			}
			out.all, haveAll = c, true
			continue
		}
		out.cores = append(out.cores, c)
	}
	if !haveAll {
		return cpuSample{}, errors.New("no summary cpu line")
	}
	return out, nil
}

// cpuShareResult says how a comparison of two readings of one line ended.
type cpuShareResult int

const (
	shareOK cpuShareResult = iota
	shareBackwards
	shareNoTicks
)

// cpuShare compares two readings of one line, field by field: a decrease in
// one field cannot be hidden by an increase in another. iowait alone may
// step back on NO_HZ kernels (proc(5)); that counts as no iowait in the
// interval, not as a reset. Deltas are summed in float64, so no sum of
// router-supplied counters can overflow.
func cpuShare(prev, cur cpuCounters) (pct float64, res cpuShareResult) {
	var busy, total float64
	for i := range cur.n {
		if cur.n[i] < prev.n[i] {
			if i == cpuIowait {
				continue
			}
			return 0, shareBackwards
		}
		d := float64(cur.n[i] - prev.n[i])
		total += d
		if i != cpuIdle && i != cpuIowait {
			busy += d
		}
	}
	if total == 0 {
		return 0, shareNoTicks
	}
	return busy * 100 / total, shareOK
}

// cpuUnavailableReason words a failed read for the owner.
func cpuUnavailableReason(status ubus.Status, cause DegradationCause) string {
	switch {
	case cause == CausePermission:
		return "the router's access list does not let the controller read /proc/stat; " +
			"refreshing controller access on this device installs the current list, which grants it"
	case status == ubus.StatusNotFound:
		return "the router has no /proc/stat to read"
	case cause == CauseDecode:
		return "the router's /proc/stat did not read as CPU counters"
	case cause == CauseTransport:
		return "the router did not answer the /proc/stat read in time"
	}
	return "the router could not read /proc/stat"
}

// takeCPU reports whether this poll should ask for /proc/stat. A permanent
// refusal is asked again only on the slow rediscovery cadence (or at once
// after an access refresh), the same rule system.board follows, so a router
// on an old ACL does not carry a refused call in every poll. In between, the
// held reason is what the snapshot says.
func (p *poller) takeCPU() (ask bool, held string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cpuDeniedAt.IsZero() {
		return true, ""
	}
	if p.c.now().Sub(p.cpuDeniedAt) >= rediscoverInterval {
		p.cpuDeniedAt = time.Time{}
		return true, ""
	}
	return false, p.cpuDeniedReason
}

// settleCPU turns this poll's /proc/stat sample into a CPU reading by
// comparing it with the previous poll's, and makes this sample the next
// poll's baseline. Called once per answered full poll, after decoding.
func (p *poller) settleCPU(snap *Snapshot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	prev := p.cpuPrev
	p.cpuPrev = nil
	if p.cpuCycleGen != p.cpuGen {
		// The target was replaced while this poll was in flight: its
		// reading may be of the old router, so it neither yields a figure
		// nor becomes the new target's baseline.
		if snap.CPU.State != CPUUnavailable {
			snap.CPU = CPUReading{State: CPUSettling,
				Reason: "the device's connection changed during this poll, so this poll starts a new pair of readings"}
		}
		return
	}
	if snap.CPU.State == CPUUnavailable {
		return
	}
	cur := snap.cpuSample
	if cur == nil {
		// Asked and not answered usably: that is unavailable, and it breaks
		// the chain of readings like any other gap.
		if snap.CPU.State == CPUNotRead && snap.cpuAsked {
			snap.CPU = CPUReading{State: CPUUnavailable, Reason: "the router could not read /proc/stat"}
		}
		return
	}
	if snap.UptimeUnknown {
		// Without an uptime a restart between the two readings cannot be
		// ruled out, so neither reading is used as a baseline.
		snap.CPU = CPUReading{State: CPUSettling,
			Reason: "the router did not report its uptime, so a restart since the last reading cannot be ruled out"}
		return
	}
	bootID := snap.cpuBootAfter
	if snap.cpuBootBefore == "" || bootID == "" {
		// Not a passing state: with no boot ID no reading can become a
		// baseline, so this would never turn into a figure on its own.
		snap.CPU = CPUReading{State: CPUUnavailable,
			Reason: "the router did not report its kernel boot ID, so a restart between readings cannot be ruled out; " +
				"if the device's access list refuses that read, refreshing controller access on this device installs the current one"}
		return
	}
	if snap.cpuBootBefore != bootID {
		snap.CPU = CPUReading{State: CPUSettling,
			Reason: "the router restarted during this poll, so this poll starts a new pair of readings"}
		return
	}
	p.cpuPrev = &cpuBaseline{sample: *cur, at: snap.At, uptime: snap.Uptime, bootID: bootID, maxGap: p.cpuMaxGapLocked()}
	snap.CPU = compareCPU(prev, *cur, snap.At, snap.Uptime, bootID)
}

// cpuMaxGapLocked is the furthest away the next full poll's reading can be.
// That poll is due one interval from now: the focused or baseline interval,
// widened as it is, never the failure backoff a success clears. Twice that,
// plus half for a widening step this poll may still cause; a reading further
// off is not the next poll's. Add recomputes it when the schedule changes.
func (p *poller) cpuMaxGapLocked() time.Duration {
	base := p.baselineLocked()
	if p.focus > 0 {
		base = p.c.opts.Focused
	}
	next := clamp(base<<p.widen, base, max(p.c.opts.MaxInterval, base))
	return 2*next + next/2
}

// compareCPU is the decision itself, apart from the poller's bookkeeping.
func compareCPU(prev *cpuBaseline, cur cpuSample, at time.Time, uptime int64, bootID string) CPUReading {
	settling := func(reason string) CPUReading { return CPUReading{State: CPUSettling, Reason: reason} }
	if prev == nil {
		return settling("CPU use is the change between two readings; the first one has been taken and the figure follows on the next poll")
	}
	elapsed := at.Sub(prev.at)
	if elapsed <= 0 || elapsed > prev.maxGap {
		return settling("the previous reading is too old to compare with, so this poll starts a new pair of readings")
	}
	// The kernel boot ID decides a restart; the uptime test (the one the
	// telemetry store applies to counters, 10 % plus 5 s allowance) stays as
	// a second check that costs nothing.
	secs := int64(elapsed / time.Second)
	restarted := prev.bootID != bootID || uptime < prev.uptime+secs-(secs/10+5)
	if restarted {
		return settling("the router restarted since the last reading, so its CPU counters started again; the figure follows on the next poll")
	}
	total, res := cpuShare(prev.sample.all, cur.all)
	switch res {
	case shareBackwards:
		return settling("a CPU counter went backwards (reset or wrap), so this poll starts a new pair of readings")
	case shareNoTicks:
		return settling("the router's CPU counters did not move between the two readings, so there is no share to take; this poll starts a new pair")
	}
	out := CPUReading{State: CPUMeasured, Total: total, Interval: elapsed}
	prevCores := make(map[string]cpuCounters, len(prev.sample.cores))
	for _, c := range prev.sample.cores {
		prevCores[c.name] = c
	}
	out.Cores = make([]CoreCPU, len(cur.cores))
	for i, c := range cur.cores {
		out.Cores[i].Name = c.name
		if before, had := prevCores[c.name]; had {
			pct, res := cpuShare(before, c)
			out.Cores[i].Pct, out.Cores[i].Known = pct, res == shareOK
		}
	}
	return out
}

// cpuReadFailed records a refused or failed /proc/stat read on the snapshot
// and, for a permanent refusal, holds the reason until the next retry.
func (p *poller) cpuReadFailed(snap *Snapshot, status ubus.Status, cause DegradationCause, permanent bool) {
	reason := cpuUnavailableReason(status, cause)
	snap.CPU = CPUReading{State: CPUUnavailable, Reason: reason}
	if !permanent {
		return
	}
	p.mu.Lock()
	// A refusal by a target Add has since replaced says nothing about the new one.
	if p.cpuCycleGen == p.cpuGen {
		p.cpuDeniedAt, p.cpuDeniedReason = p.c.now(), reason
	}
	p.mu.Unlock()
}
