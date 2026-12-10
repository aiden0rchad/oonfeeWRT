package radio

import (
	"math"
	"sort"
)

// Suggestion is a transparent least-occupied-channel score. It is not DFS
// advice and does not override a restricted/unknown availability state.
type Suggestion struct {
	Channel int     `json:"channel"`
	MHz     int     `json:"mhz"`
	Score   float64 `json:"score"`
	Basis   string  `json:"basis"`
}

const (
	SuggestionBasis = "scan-v2: RSSI-weighted overlap of each neighbour's occupied span with the candidate's 20 MHz; " +
		"a reported bonded width on 5 or 6 GHz is placed in the one standard channel block that holds its primary; " +
		"a 2.4 GHz 40 MHz network is placed on the side of its primary that its secondary channel reports; " +
		"an unknown width is conservatively 40 MHz centred on the primary; higher is better"
	CongestionBasis = "scan-v2 congestion = 100 − the scan-v2 score: the same RSSI-weighted overlap of the networks one scan saw; " +
		"0 means no weighted overlap (none seen, or too weak to count); it is not airtime and not a percentage"
	candidateWidthMHz       = 20
	unknownObservedWidthMHz = 40
)

// Availability of a channel for scoring. Only a reported restricted=false is
// enabled; a missing field is unknown, never enabled.
const (
	AvailabilityEnabled    = "enabled"
	AvailabilityRestricted = "restricted"
	AvailabilityUnknown    = "unknown"
)

// Span is the part of the spectrum one neighbour occupies, as far as the scan
// establishes it. The scan's MHz is the primary channel. A reported bonded
// width on 5 or 6 GHz is placed in the standard block that holds the primary
// as one of its 20 MHz channels, when exactly one does. Otherwise the span is
// centred on the primary and PlacementEstimated is set: an unknown width
// (assumed 40 MHz), a 2.4 GHz 40 MHz network whose secondary side was not
// recorded (an older scan), a 6 GHz 320 MHz network whose primary lies in
// both 320 MHz channelisations, a width no standard block allows on that
// primary, and a primary off the 20 MHz channel grid. A 2.4 GHz 40 MHz network
// that reports its secondary side is placed exactly: primary-10 to primary+30
// above, primary-30 to primary+10 below.
type Span struct {
	FromMHz            int  `json:"span_from_mhz"`
	ToMHz              int  `json:"span_to_mhz"`
	WidthMHz           int  `json:"span_width_mhz"`
	WidthKnown         bool `json:"span_width_known"`
	PlacementEstimated bool `json:"span_placement_estimated,omitempty"`
}

// channelBlock is one standard bonded channel: its lowest MHz and its width.
type channelBlock struct{ from, width int }

// The bonded blocks of 5 GHz (U-NII-1 to U-NII-4) and 6 GHz, as the operating
// classes of IEEE 802.11 Annex E list them. 6 GHz 320 MHz has two
// channelisations (320-1 and 320-2) that overlap by half.
var bondedBlocks = func() map[string][]channelBlock {
	blocks := map[string][]channelBlock{"5g": nil, "6g": nil}
	for _, from := range []int{5170, 5210, 5250, 5290, 5490, 5530, 5570, 5610, 5650, 5690, 5735, 5775, 5815, 5855} {
		blocks["5g"] = append(blocks["5g"], channelBlock{from, 40})
	}
	for _, from := range []int{5170, 5250, 5490, 5570, 5650, 5735, 5815} {
		blocks["5g"] = append(blocks["5g"], channelBlock{from, 80})
	}
	for _, from := range []int{5170, 5490, 5735} {
		blocks["5g"] = append(blocks["5g"], channelBlock{from, 160})
	}
	const sixLow, sixHigh = 5945, 7125
	for _, width := range []int{40, 80, 160} {
		for from := sixLow; from+width <= sixHigh; from += width {
			blocks["6g"] = append(blocks["6g"], channelBlock{from, width})
		}
	}
	for _, first := range []int{sixLow, sixLow + 160} {
		for from := first; from+320 <= sixHigh; from += 320 {
			blocks["6g"] = append(blocks["6g"], channelBlock{from, 320})
		}
	}
	return blocks
}()

// OccupiedSpan places one observation. A width below 20 MHz is drawn and
// scored as 20; 2.4 GHz is never wider than 40. secondaryAbove is the side of
// a 40 MHz network's second 20 MHz, nil when unknown.
func OccupiedSpan(mhz int, width *int, secondaryAbove *bool) Span {
	if width == nil {
		return Span{FromMHz: mhz - unknownObservedWidthMHz/2, ToMHz: mhz + unknownObservedWidthMHz/2,
			WidthMHz: unknownObservedWidthMHz, PlacementEstimated: true}
	}
	span := Span{WidthMHz: min(320, max(candidateWidthMHz, *width)), WidthKnown: true}
	band := BandForMHz(mhz)
	if band == "2g" {
		span.WidthMHz = min(span.WidthMHz, 40)
	}
	if span.WidthMHz == candidateWidthMHz {
		span.FromMHz, span.ToMHz = mhz-10, mhz+10
		return span
	}
	found := 0
	for _, block := range bondedBlocks[band] {
		if block.width == span.WidthMHz && mhz > block.from && mhz < block.from+block.width && (mhz-block.from)%candidateWidthMHz == candidateWidthMHz/2 {
			span.FromMHz, span.ToMHz = block.from, block.from+block.width
			found++
		}
	}
	if band == "2g" && span.WidthMHz == 40 && secondaryAbove != nil {
		// 2.4 GHz has no fixed 40 MHz blocks; the side fixes the span.
		span.FromMHz, span.ToMHz = mhz-30, mhz+10
		if *secondaryAbove {
			span.FromMHz, span.ToMHz = mhz-10, mhz+30
		}
		return span
	}
	if found != 1 {
		span.FromMHz, span.ToMHz = mhz-span.WidthMHz/2, mhz+span.WidthMHz/2
		span.PlacementEstimated = true
	}
	return span
}

// WidthCount is how many overlapping networks reported one channel width.
type WidthCount struct {
	MHz      int `json:"mhz"`
	Networks int `json:"networks"`
}

// ChannelRollup is one channel of the radio's list against one stored scan.
// Overlapping counts every network whose span covers any of this channel's
// 20 MHz, including those whose primary is this channel (Networks).
// Congestion is set only for an enabled channel.
type ChannelRollup struct {
	Band          string       `json:"band,omitempty"`
	Channel       int          `json:"channel"`
	MHz           int          `json:"mhz"`
	Availability  string       `json:"availability"`
	Networks      int          `json:"networks"`
	Overlapping   int          `json:"overlapping"`
	StrongestDBm  *int         `json:"strongest_dbm,omitempty"`
	UnknownSignal int          `json:"unknown_signal"`
	Widths        []WidthCount `json:"widths"`
	UnknownWidth  int          `json:"unknown_width"`
	Congestion    *float64     `json:"congestion"`
}

// ChannelAnalysis is the per-channel roll-up of one scan. Unlisted counts the
// networks whose primary channel is not in the radio's channel list; they
// still count against any listed channel their span covers.
type ChannelAnalysis struct {
	Basis    string          `json:"basis"`
	Channels []ChannelRollup `json:"channels"`
	Unlisted int             `json:"unlisted"`
}

// AnalyseChannels rolls one scan up per channel. With a known channel list
// the rows are that list; without one they are the primary channels the scan
// saw, all of unknown availability. Every enabled channel gets a congestion
// value, and the best-scored channel of ScoreChannels is always the one with
// the lowest congestion.
func AnalyseChannels(frequencies []Frequency, known bool, observations []ScanBSS) ChannelAnalysis {
	rows := frequencies
	if !known {
		seen := map[[2]int]bool{}
		rows = nil
		for _, bss := range observations {
			id := [2]int{bss.Channel, bss.MHz}
			if !seen[id] {
				seen[id] = true
				rows = append(rows, Frequency{Band: BandForMHz(bss.MHz), Channel: bss.Channel, MHz: bss.MHz})
			}
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].MHz == rows[j].MHz {
				return rows[i].Channel < rows[j].Channel
			}
			return rows[i].MHz < rows[j].MHz
		})
	}
	listed := map[[2]int]bool{}
	for _, frequency := range rows {
		listed[[2]int{frequency.Channel, frequency.MHz}] = true
	}
	out := ChannelAnalysis{Basis: CongestionBasis, Channels: make([]ChannelRollup, 0, len(rows))}
	for _, bss := range observations {
		if !listed[[2]int{bss.Channel, bss.MHz}] {
			out.Unlisted++
		}
	}
	for _, frequency := range rows {
		row := ChannelRollup{Band: frequency.Band, Channel: frequency.Channel, MHz: frequency.MHz,
			Availability: availabilityOf(frequency), Widths: []WidthCount{}}
		if row.Band == "" {
			row.Band = BandForMHz(frequency.MHz)
		}
		widths := map[int]int{}
		for _, bss := range observations {
			if overlapOf(frequency.MHz, bss) == 0 {
				continue
			}
			row.Overlapping++
			if bss.MHz == frequency.MHz {
				row.Networks++
			}
			if bss.Signal == nil {
				row.UnknownSignal++
			} else if row.StrongestDBm == nil || *bss.Signal > *row.StrongestDBm {
				row.StrongestDBm = ptr(*bss.Signal)
			}
			if bss.Width == nil {
				row.UnknownWidth++
			} else {
				widths[OccupiedSpan(bss.MHz, bss.Width, bss.SecondaryAbove).WidthMHz]++
			}
		}
		for mhz, count := range widths {
			row.Widths = append(row.Widths, WidthCount{MHz: mhz, Networks: count})
		}
		sort.Slice(row.Widths, func(i, j int) bool { return row.Widths[i].MHz < row.Widths[j].MHz })
		if row.Availability == AvailabilityEnabled {
			row.Congestion = ptr(math.Round((100-score(penaltyOf(frequency.MHz, observations)))*10) / 10)
		}
		out.Channels = append(out.Channels, row)
	}
	return out
}

func availabilityOf(frequency Frequency) string {
	switch {
	case frequency.Restricted == nil:
		return AvailabilityUnknown
	case *frequency.Restricted:
		return AvailabilityRestricted
	default:
		return AvailabilityEnabled
	}
}

// ScoreChannels scores only frequencies proved unrestricted. A missing
// Restricted field is unknown, not enabled. Unknown RSSI contributes a modest
// penalty rather than becoming zero-strength evidence.
func ScoreChannels(frequencies []Frequency, observations []ScanBSS) []Suggestion {
	out := []Suggestion{}
	for _, frequency := range frequencies {
		if availabilityOf(frequency) != AvailabilityEnabled {
			continue
		}
		out = append(out, Suggestion{Channel: frequency.Channel, MHz: frequency.MHz,
			Score: score(penaltyOf(frequency.MHz, observations)), Basis: SuggestionBasis})
	}
	return out
}

// score is rounded to one decimal; congestion is 100 minus this rounded value,
// so the two can never disagree about which channel is best.
func score(penalty float64) float64 {
	return math.Round(100/(1+penalty/100)*10) / 10
}

func penaltyOf(candidateMHz int, observations []ScanBSS) float64 {
	penalty := 0.0
	for _, bss := range observations {
		overlap := overlapOf(candidateMHz, bss)
		if overlap == 0 {
			continue
		}
		strength := 25.0
		if bss.Signal != nil {
			strength = math.Max(0, math.Min(100, float64(*bss.Signal+100)*2))
		}
		penalty += strength * overlap
	}
	return penalty
}

// overlapOf is the share of the candidate's 20 MHz that the observation's span
// covers, 0..1.
func overlapOf(candidateMHz int, observed ScanBSS) float64 {
	span := OccupiedSpan(observed.MHz, observed.Width, observed.SecondaryAbove)
	low, high := max(candidateMHz-candidateWidthMHz/2, span.FromMHz), min(candidateMHz+candidateWidthMHz/2, span.ToMHz)
	if high <= low {
		return 0
	}
	return math.Min(1, float64(high-low)/candidateWidthMHz)
}
