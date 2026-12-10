package telemetry

import (
	"strconv"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

// observePorts records a switch's per-port series (Phase 28b) from the
// readings this poll carries, the same ones the ports view reads
// (collector/switchports.go). Each port gets at most one reading per poll,
// from one source, and a reading the source did not give records nothing:
//
//   - DSA, on a poll whose getNetworkDevices answered: LuCI's reading of every
//     DSA user port. Its carrier counts as "no link" only beside a stated
//     IFF_UP=true (the kernel gives no carrier for an interface that is not
//     running; see daemon dsaPorts). Its error counters give way to netifd's
//     in the same poll, which leaves out a counter it could not read.
//   - DSA, on any other full poll: netifd's network.device status row for
//     the ports of the newest port list (only the ports its configuration
//     names), while that list is within the ports view's freshness limit; a
//     refused or failed port list, a failed poll or a re-probe ends it, as in
//     the ports view, and its "no link" counts only for a port the list
//     stated switched on.
//   - swconfig: the link line of each port of each switch whose show
//     answered, except ip17xx's fixed CPU string, a port board.json does not
//     draw (its CPU port, or one it leaves out), and a switch the same poll's
//     list no longer names. No error counters.
//
// Speed is recorded only beside a reading of link. Error counts are the
// increase since the port's previous reading; the first reading, one after a
// reboot, one more than two read intervals after the last (portErrorsMaxSpan)
// and any decrease (a reset) record nothing. LuCI writes 0 for a counter it
// could not read, so a 0 from LuCI alone is a gap: it neither records nor
// sets or refreshes a baseline.
func (s *Store) observePorts(dev, ts int64, snap *collector.Snapshot, gauge func(Kind, string, float64)) {
	r := snap.SwitchPorts
	carrier := func(key string, link bool, speed *int) {
		v := 0.0
		if link {
			v = 1
		}
		gauge(KindPortCarrier, key, v)
		if link && speed != nil {
			gauge(KindPortSpeed, key, float64(*speed))
		}
	}
	errs := func(kind Kind, key string, counter uint64, luci bool) {
		// LuCI writes 0 for a sysfs read that failed (strtoull of nothing), which
		// cannot be told from a true 0: taking it as a baseline would count every
		// error since boot as new at the next real reading.
		if luci && counter == 0 {
			return
		}
		k := SeriesKey{DeviceID: dev, Kind: kind, Key: key}
		if v, ok := s.delta(k, ts, counter); ok {
			s.appendLocked(k, ts, v)
		}
	}

	switch {
	case r != nil && r.NetDevsPart.Answered:
		list := dsaPortList{at: ts, adminUp: map[string]bool{}, standIn: true}
		for _, nd := range r.NetDevs {
			if nd.DevType != "dsa" {
				continue
			}
			list.names = append(list.names, nd.Name)
			// LuCI's false is "no link" only beside a stated IFF_UP=true: the
			// kernel gives no carrier for an interface that is not running.
			up := nd.AdminUp != nil && *nd.AdminUp
			list.adminUp[nd.Name] = up
			if nd.Carrier != nil && (*nd.Carrier || up) {
				carrier(nd.Name, *nd.Carrier, nd.SpeedMbps)
			}
			// netifd's counters in the same poll are preferred: it leaves out a
			// counter it could not read, where LuCI writes 0.
			st, fromStatus := snap.Interfaces[nd.Name]
			fromStatus = fromStatus && snap.NetDevsFresh
			switch {
			case fromStatus && st.Stats.RxErrorsKnown && st.Stats.RxErrors >= 0:
				errs(KindPortRxErrors, nd.Name, uint64(st.Stats.RxErrors), false)
			case nd.RxErrors != nil:
				errs(KindPortRxErrors, nd.Name, *nd.RxErrors, true)
			}
			switch {
			case fromStatus && st.Stats.TxErrorsKnown && st.Stats.TxErrors >= 0:
				errs(KindPortTxErrors, nd.Name, uint64(st.Stats.TxErrors), false)
			case nd.TxErrors != nil:
				errs(KindPortTxErrors, nd.Name, *nd.TxErrors, true)
			}
		}
		// A port the newest answered list no longer names loses its counter
		// baselines: whatever comes back under that name later counts from its
		// own first reading, not from the old port's. The comparison is with the
		// last answered list even when a failure ended netifd's stand-in since.
		if old, ok := s.dsaPorts[dev]; ok {
			for _, name := range old.names {
				if _, still := list.adminUp[name]; !still {
					s.forgetPortCounters(dev, name)
				}
			}
		}
		s.dsaPorts[dev] = list
	case r != nil && r.NetDevsPart.Asked:
		// A refused or failed port list: as in the ports view, netifd does not
		// stand in for it until LuCI lists the ports again.
		s.endDSAStandInLocked(dev)
	case snap.NetDevsFresh && s.dsaPorts[dev].standIn &&
		ts-s.dsaPorts[dev].at <= int64(collector.SwitchPortsStaleAfter/time.Second):
		list := s.dsaPorts[dev]
		for _, name := range list.names {
			st, ok := snap.Interfaces[name]
			if !ok {
				continue
			}
			// The ports view reads netifd's carrier as up whatever the list said,
			// but its "no link" only for a port the list stated switched on: one
			// listed switched off stays "disabled" there, so no zero here.
			if st.CarrierKnown && (st.Carrier || list.adminUp[name]) {
				carrier(name, st.Carrier, st.SpeedMbps)
			}
			if st.Stats.RxErrorsKnown && st.Stats.RxErrors >= 0 {
				errs(KindPortRxErrors, name, uint64(st.Stats.RxErrors), false)
			}
			if st.Stats.TxErrorsKnown && st.Stats.TxErrors >= 0 {
				errs(KindPortTxErrors, name, uint64(st.Stats.TxErrors), false)
			}
		}
	}

	if r == nil {
		return
	}
	if r.BoardPart.Answered {
		// board.json's ports of each switch it names, CPU ports left out: the
		// ports view draws exactly these for that switch, and only these.
		drawn := map[string]map[int]bool{}
		for name, ports := range r.Board {
			nums := map[int]bool{}
			for _, bp := range ports {
				if !bp.CPU {
					nums[bp.Num] = true
				}
			}
			drawn[name] = nums
		}
		s.boardPorts[dev] = drawn
	}
	listed := map[string]bool{}
	for _, name := range r.SwitchNames {
		listed[name] = true
	}
	for _, sw := range r.Switches {
		// A show for a switch the same poll's answered list no longer names is
		// not a reading of a port the ports view draws.
		if !sw.Part.Answered || (r.ListPart.Answered && !listed[sw.Name]) {
			continue
		}
		drawn, boardKnown := s.boardPorts[dev][sw.Name]
		for _, p := range sw.Ports {
			if p.Link != collector.LinkUp && p.Link != collector.LinkDown || p.FixedCPU || boardKnown && !drawn[p.Num] {
				continue
			}
			carrier(sw.Name+":"+strconv.Itoa(p.Num), p.Link == collector.LinkUp, p.SpeedMbps)
		}
	}
}

// dsaPortList is the DSA user port names of a device's newest answered
// getNetworkDevices, whether each was stated switched on, and when it was
// read. netifd stands in for it (standIn) for as long as the ports view
// would (collector.SwitchPortsStaleAfter); a failed full poll or a refused
// list ends that but keeps the names, so the next answered list can still
// tell which ports left. A re-probe forgets it whole.
type dsaPortList struct {
	names   []string
	adminUp map[string]bool
	at      int64
	standIn bool
}

// endDSAStandInLocked stops netifd standing in for a device's DSA port list.
func (s *Store) endDSAStandInLocked(dev int64) {
	if list, ok := s.dsaPorts[dev]; ok {
		list.standIn = false
		s.dsaPorts[dev] = list
	}
}

// forgetPortCounters drops a port's error counter baselines.
func (s *Store) forgetPortCounters(dev int64, key string) {
	delete(s.counters, SeriesKey{DeviceID: dev, Kind: KindPortRxErrors, Key: key})
	delete(s.counters, SeriesKey{DeviceID: dev, Kind: KindPortTxErrors, Key: key})
}

// portErrorsMaxSpan is the longest time, in seconds, an error count may span:
// two port-read intervals. An increase over a longer gap (missed polls) is not
// recorded, since it would put errors that happened at any time in the gap into
// the one bucket where they were read; the gap stays a gap and the reading
// becomes the next baseline.
const portErrorsMaxSpan = int64(2 * collector.SwitchPortsInterval / time.Second)

// delta is a counter's increase since its previous reading, when that reading
// is at most portErrorsMaxSpan old. Unlike rate() there is no wrap
// reconstruction: an error counter that went backwards was reset (or LuCI read
// nothing and wrote 0), and four billion errors between two polls is not a wrap
// anyone needs reconstructed.
func (s *Store) delta(k SeriesKey, ts int64, counter uint64) (float64, bool) {
	st := s.counters[k]
	if st == nil {
		st = &counterState{}
		s.counters[k] = st
	}
	prev, valid := st.last, st.valid && ts > st.lastTS && ts-st.lastTS <= portErrorsMaxSpan
	st.last, st.lastTS, st.valid = counter, ts, true
	if !valid || counter < prev {
		return 0, false
	}
	return float64(counter - prev), true
}
