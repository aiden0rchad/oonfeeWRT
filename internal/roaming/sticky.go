package roaming

// Sticky-client detection, the inferred version (Phase 31).
//
// A sticky client is one that stays on a weak access point when it had
// somewhere else to go. Both halves are inferred, and the verdict says so:
//
//   - "Weak" is read from stored per-AP RSSI: the sta_rssi five-minute
//     rollups, written from iwinfo's assoclist on the focused poll tier only
//     (while a screen watches that AP), so history has gaps by design. It is
//     the AP's reading of the client, not the client's reading of the AP,
//     and its quality varies by driver.
//   - "Somewhere else" is the neighbour list the controller computed for the
//     client's BSS in its last 802.11k cycle (Distribute, widened by Union on
//     a partial cycle): the BSSes of the same SSID a client can roam to. It
//     does not say any of them hears the client. hostapd lists associated
//     stations only, so a candidate's signal is known only when the client
//     was associated to it recently, and then only as it was at that time.
//
// Nothing here reads a device or the clock: every input is passed in, so the
// same inputs give the same verdict.

// Sticky verdict states. Only StickyFlagged is a flag; the others say why a
// client is not flagged, so a missing flag can never be read as "checked and
// fine" when nothing was checked.
const (
	// StickyFlagged: weak for at least the minimum dwell, and at least one
	// candidate BSS was not ruled out.
	StickyFlagged = "sticky"
	// StickyNoAlternative: weak for long enough, but the client's BSS has no
	// candidate left: no neighbour of its SSID, or every one was also heard
	// weak.
	StickyNoAlternative = "weak_no_alternative"
	// StickyWeakShort: the latest reading is below the threshold, but not for
	// as long as the owner asked for.
	StickyWeakShort = "weak_short"
	// StickyNotWeak: the latest reading is at or above the threshold.
	StickyNotWeak = "not_weak"
	// StickyNoReading: no stored reading recent enough to judge. A gap is
	// unknown, never weak.
	StickyNoReading = "no_recent_reading"
)

// RSSIBucket is one stored five-minute average of one AP's reading of one
// client.
type RSSIBucket struct {
	TS     int64 // bucket start, Unix milliseconds
	AvgDBm float64
}

// Reading is a stored signal of a client on a candidate's AP.
type Reading struct {
	DBm float64
	At  int64 // bucket start, Unix milliseconds
}

// Candidate is one BSS the client could have roamed to.
type Candidate struct {
	BSSID    string
	SSID     string
	DeviceID int64 // 0 when no adopted device is known to carry this BSSID
	Iface    string
	// Reading is the latest stored reading of this client on the candidate's
	// AP within the window, nil when that AP never reported it (it was not
	// associated there): unknown, not weak.
	Reading *Reading
	// RuledOut is set by Judge when Reading is also below the threshold.
	RuledOut bool
}

// StickyInput is everything Judge needs.
type StickyInput struct {
	Now      int64 // Unix milliseconds
	BucketMS int64
	// Buckets are the client's stored readings on its current AP, ascending
	// by TS, at BucketMS resolution.
	Buckets      []RSSIBucket
	ThresholdDBm int
	MinDwellMS   int64
	// NotBefore is the earliest bucket start that can belong to the client's
	// current stay on this AP: the bucket after the latest one any other AP
	// stored for it. A run never reaches back past a stay elsewhere, so a
	// client that left and came back is judged from its return. Zero: no
	// other AP stored it.
	NotBefore  int64
	Candidates []Candidate
}

// StickyVerdict is the inferred answer and the inputs it used.
type StickyVerdict struct {
	State string
	// LatestDBm and LatestAt are the newest bucket; nil/0 with
	// StickyNoReading when there is none in the window.
	LatestDBm *float64
	LatestAt  int64
	// WeakSince is the start of the unbroken run of below-threshold buckets
	// ending at the latest one; DwellMS its length to the end of the latest
	// bucket. Zero unless the latest bucket is weak.
	WeakSince int64
	DwellMS   int64
	// Candidates is the input list with RuledOut filled in.
	Candidates []Candidate
}

// Judge decides whether a client is sticky.
//
// The weak run is unbroken five-minute buckets below the threshold, ending at
// the latest bucket. A missing bucket ends the run: a client the AP did not
// report for five minutes may have left and come back, and dwell must not be
// stretched across time nobody observed. A bucket before NotBefore ends it
// too. The latest bucket must also be recent and complete (it ended by Now
// and began at most three buckets before Now, allowing an unaligned flush
// ticker to store the next completed bucket), so a client that left an hour
// ago is not judged on what it was then, and a clock that went back judges
// nothing.
//
// Dwell is the span of the run's buckets, each a five-minute average: it is
// at most that long, and a bucket may rest on a single sample.
//
// A candidate is ruled out only by evidence: a stored reading on its AP that
// is also below the threshold. A candidate with no reading stays a
// candidate, and the verdict carries that it was not measured. The caller
// passes only candidates it has verified are distinct access points of the
// client's network that exist now.
func Judge(in StickyInput) StickyVerdict {
	out := StickyVerdict{State: StickyNoReading, Candidates: make([]Candidate, len(in.Candidates))}
	copy(out.Candidates, in.Candidates)
	threshold := float64(in.ThresholdDBm)
	for i := range out.Candidates {
		r := out.Candidates[i].Reading
		out.Candidates[i].RuledOut = r != nil && r.DBm < threshold
	}
	n := len(in.Buckets)
	if n == 0 || in.BucketMS <= 0 {
		return out
	}
	latest := in.Buckets[n-1]
	if latest.TS < in.Now-3*in.BucketMS || latest.TS+in.BucketMS > in.Now || latest.TS < in.NotBefore {
		return out
	}
	avg := latest.AvgDBm
	out.LatestDBm, out.LatestAt = &avg, latest.TS
	if latest.AvgDBm >= threshold {
		out.State = StickyNotWeak
		return out
	}
	start := n - 1
	for start > 0 {
		prev := in.Buckets[start-1]
		if prev.AvgDBm >= threshold || in.Buckets[start].TS-prev.TS != in.BucketMS || prev.TS < in.NotBefore {
			break
		}
		start--
	}
	out.WeakSince = in.Buckets[start].TS
	out.DwellMS = latest.TS + in.BucketMS - out.WeakSince
	if out.DwellMS < in.MinDwellMS {
		out.State = StickyWeakShort
		return out
	}
	for _, c := range out.Candidates {
		if !c.RuledOut {
			out.State = StickyFlagged
			return out
		}
	}
	out.State = StickyNoAlternative
	return out
}
