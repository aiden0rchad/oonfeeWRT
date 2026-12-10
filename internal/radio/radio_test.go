package radio

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestDecodeWirelessDevicesUsesStableKeyAndDropsSecrets(t *testing.T) {
	raw := []byte(`{
  "radio1":{"up":true,"config":{"band":"2g","channel":6,"htmode":"HT20"},"interfaces":[
    {"ifname":"phy1-ap1","config":{"mode":"ap","key":"never-retain-me"},"iwinfo":{"frequency":2437,"channel":6}},
    {"ifname":"phy1-ap0","config":{"mode":"ap","key":"also-secret"},"iwinfo":{"frequency":2437,"channel":6}}]},
  "radio0":{"up":false,"disabled":true,"config":{"band":"5g","channel":"auto"},"interfaces":[]}}`)
	got, err := DecodeWirelessDevices(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Key != "radio0" || got[1].Key != "radio1" {
		t.Fatalf("stable inventory = %+v", got)
	}
	if got[1].CurrentMHz == nil || *got[1].CurrentMHz != 2437 ||
		got[1].ConfiguredChannel != "6" || got[1].Interfaces[0].Name != "phy1-ap0" {
		t.Fatalf("radio1 = %+v", got[1])
	}
	encoded, _ := json.Marshal(got)
	for _, secret := range []string{"never-retain-me", "also-secret"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("decoded inventory retained %q: %s", secret, encoded)
		}
	}
}

func TestDecodeWirelessDevicesRefusesAmbiguousCurrentFrequency(t *testing.T) {
	got, err := DecodeWirelessDevices([]byte(`{"radio0":{"interfaces":[
 {"ifname":"wlan0","iwinfo":{"frequency":5180,"channel":36}},
 {"ifname":"wlan0-1","iwinfo":{"frequency":5200,"channel":40}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].CurrentAmbiguous || got[0].CurrentMHz != nil || got[0].CurrentChannel != nil {
		t.Fatalf("ambiguous radio became a current-channel claim: %+v", got[0])
	}
}

func TestFrequencyListDoesNotInventDFSFromRestricted(t *testing.T) {
	got, err := DecodeFrequencyList([]byte(`{"results":[
 {"band":"5g","channel":36,"mhz":5180,"restricted":false,"active":true,"flags":[]},
 {"band":"5g","channel":52,"mhz":5260,"restricted":true,"flags":["NO-IR"]},
 {"channel":149,"mhz":5745}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[1].Restricted == nil || !*got[1].Restricted || got[2].Restricted != nil {
		t.Fatalf("frequency truth was collapsed: %+v", got)
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(strings.ToLower(string(encoded)), "dfs") {
		t.Fatalf("restricted was relabelled as DFS: %s", encoded)
	}
}

func TestFrequencyListAcceptsObservedBandShapesWithoutInterpretingNumericEnums(t *testing.T) {
	got, err := DecodeFrequencyList([]byte(`{"results":[
 {"band":0,"channel":1,"mhz":2412,"restricted":false,"active":true,"flags":[]},
 {"band":"5g","channel":36,"mhz":5180,"restricted":false,"flags":[]},
 {"channel":5,"mhz":5975,"flags":[]},
 {"band":99,"channel":7,"mhz":3000,"flags":[]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	wantBands := map[int]string{2412: "2g", 3000: "", 5180: "5g", 5975: "6g"}
	if len(got) != len(wantBands) {
		t.Fatalf("frequency rows = %+v", got)
	}
	for _, row := range got {
		if row.Band != wantBands[row.MHz] {
			t.Fatalf("frequency %d band = %q, want %q", row.MHz, row.Band, wantBands[row.MHz])
		}
	}
	if got[0].Restricted == nil || *got[0].Restricted || got[0].Active == nil || !*got[0].Active {
		t.Fatalf("numeric band changed independent row facts: %+v", got[0])
	}
}

func TestFrequencyListRejectsMalformedBandScalarsAndRowBounds(t *testing.T) {
	for _, raw := range []string{
		`{"results":[{"band":true,"channel":1,"mhz":2412}]}`,
		`{"results":[{"band":1.5,"channel":1,"mhz":2412}]}`,
		`{"results":[{"channel":0,"mhz":2412}]}`,
		`{"results":[{"channel":1,"mhz":1999}]}`,
		`{"results":[{"channel":1,"mhz":8001}]}`,
	} {
		if _, err := DecodeFrequencyList([]byte(raw)); err == nil {
			t.Fatalf("malformed freqlist accepted: %s", raw)
		}
	}
	overLimit := `{"results":[` + strings.Repeat(`{"channel":1,"mhz":2412},`, maxFrequencies) +
		`{"channel":1,"mhz":2412}]}`
	if _, err := DecodeFrequencyList([]byte(overLimit)); err == nil {
		t.Fatal("oversized freqlist accepted")
	}
}

func TestDecodeScanBoundsValidatesAndDeduplicates(t *testing.T) {
	got, err := DecodeScan([]byte(`{"results":[
 {"bssid":"AA:BB:CC:DD:EE:FF","ssid":"one","mhz":2412,"channel":1,"signal":-70},
 {"bssid":"aa:bb:cc:dd:ee:ff","ssid":"one","mhz":2412,"channel":1,"signal":-50},
 {"bssid":"00:11:22:33:44:55","ssid":"","mhz":2437,"channel":6}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].BSSID != "aa:bb:cc:dd:ee:ff" || got[0].Signal == nil || *got[0].Signal != -50 {
		t.Fatalf("scan rows = %+v", got)
	}
	if _, err := DecodeScan([]byte(`{"results":[{"bssid":"bad","mhz":2412,"channel":1}]}`)); err == nil {
		t.Fatal("invalid BSSID accepted")
	}
}

// rpcd puts no top-level width on a scan result; the width is in the operation
// tables, as iwinfo maps them. iwinfo's HT channel_width comes from the wrong
// byte, so the secondary offset decides; a "160" is contiguous only when its
// centres say so.
func TestDecodeScanTakesTheWidthFromTheOperationTables(t *testing.T) {
	got, err := DecodeScan([]byte(`{"results":[
 {"bssid":"02:00:00:00:00:01","mhz":2412,"channel":1,"signal":-40,"width":80},
 {"bssid":"02:00:00:00:00:02","mhz":2437,"channel":6,"signal":-41,"ht_operation":{"primary_channel":6,"secondary_channel_offset":"no secondary","channel_width":2040}},
 {"bssid":"02:00:00:00:00:03","mhz":2462,"channel":11,"signal":-42,"ht_operation":{"primary_channel":11,"secondary_channel_offset":"below","channel_width":2040}},
 {"bssid":"02:00:00:00:00:09","mhz":2422,"channel":3,"signal":-49,"ht_operation":{"primary_channel":3,"secondary_channel_offset":"above","channel_width":20}},
 {"bssid":"02:00:00:00:00:04","mhz":5180,"channel":36,"signal":-43,"ht_operation":{"primary_channel":36,"secondary_channel_offset":"above","channel_width":2040},"vht_operation":{"channel_width":40,"center_freq_1":38,"center_freq_2":0}},
 {"bssid":"02:00:00:00:00:05","mhz":5200,"channel":40,"signal":-44,"vht_operation":{"channel_width":80,"center_freq_1":42,"center_freq_2":0}},
 {"bssid":"02:00:00:00:00:06","mhz":5220,"channel":44,"signal":-45,"vht_operation":{"channel_width":80,"center_freq_1":42,"center_freq_2":50}},
 {"bssid":"02:00:00:00:00:07","mhz":5745,"channel":149,"signal":-46,"vht_operation":{"channel_width":8080,"center_freq_1":155,"center_freq_2":106}},
 {"bssid":"02:00:00:00:00:0a","mhz":5765,"channel":153,"signal":-50,"vht_operation":{"channel_width":80,"center_freq_1":155,"center_freq_2":106}},
 {"bssid":"02:00:00:00:00:08","mhz":6115,"channel":33,"signal":-47,"he_operation":{"channel_width":160,"center_freq_1":47,"center_freq_2":0},"eht_operation":{"channel_width":320,"center_freq_1":63,"center_freq_2":0}},
 {"bssid":"02:00:00:00:00:0b","mhz":6135,"channel":37,"signal":-51,"he_operation":{"channel_width":160,"center_freq_1":39,"center_freq_2":47}},
 {"bssid":"02:00:00:00:00:0c","mhz":6455,"channel":101,"signal":-52,"he_operation":{"channel_width":160,"center_freq_1":103,"center_freq_2":135}},
 {"bssid":"02:00:00:00:00:0d","mhz":6535,"channel":117,"signal":-53,"he_operation":{"channel_width":80,"center_freq_1":119,"center_freq_2":0}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	// 0 is no width: a top-level width is not rpcd's and must not be trusted.
	want := map[int]int{2412: 0, 2437: 20, 2462: 40, 2422: 40, 5180: 40, 5200: 80, 5220: 160, 5745: 80, 5765: 80,
		6115: 320, 6135: 160, 6455: 80, 6535: 80}
	if len(got) != len(want) {
		t.Fatalf("decoded %d rows, want %d: %+v", len(got), len(want), got)
	}
	for _, row := range got {
		w, ok := want[row.MHz]
		switch {
		case !ok:
			t.Errorf("unexpected row %+v", row)
		case w == 0 && row.Width != nil:
			t.Errorf("%d MHz: width = %d, want none", row.MHz, *row.Width)
		case w != 0 && (row.Width == nil || *row.Width != w):
			t.Errorf("%d MHz: width = %v, want %d", row.MHz, row.Width, w)
		}
	}
}

func TestScoreChannelsOnlyUsesProvedEnabledChannels(t *testing.T) {
	no, yes := false, true
	minus50 := -50
	freqs := []Frequency{
		{Band: "2g", Channel: 1, MHz: 2412, Restricted: &no},
		{Band: "2g", Channel: 6, MHz: 2437, Restricted: &no},
		{Band: "2g", Channel: 11, MHz: 2462},
		{Band: "2g", Channel: 13, MHz: 2472, Restricted: &yes},
	}
	got := ScoreChannels(freqs, []ScanBSS{{MHz: 2412, Signal: &minus50}})
	if len(got) != 2 || got[0].Channel != 1 || got[1].Channel != 6 || got[1].Score <= got[0].Score {
		t.Fatalf("scores = %+v", got)
	}
}

func TestScoreChannelsPlacesABondedNeighbourInItsStandardBlock(t *testing.T) {
	no := false
	minus50, width80 := -50, 80
	got := ScoreChannels([]Frequency{
		{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
		{Band: "5g", Channel: 48, MHz: 5240, Restricted: &no},
		{Band: "5g", Channel: 52, MHz: 5260, Restricted: &no},
	}, []ScanBSS{{MHz: 5240, Channel: 48, Signal: &minus50, Width: &width80}})
	// Primary 48 at 80 MHz occupies 36–48 (5170–5250), not 5200–5280 centred on its primary.
	if len(got) != 3 || got[0].Score != 50 || got[1].Score != 50 || got[2].Score != 100 {
		t.Fatalf("80 MHz neighbour on primary 48 was not placed on 36–48: %+v", got)
	}
}

// A network of unknown width keeps the score's original centred 40 MHz: the
// side its secondary is on is not in the scan, so neither side is preferred.
func TestScoreChannelsDoesNotPickASideForAnUnknownWidth(t *testing.T) {
	no := false
	minus50 := -50
	got := ScoreChannels([]Frequency{
		{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
		{Band: "5g", Channel: 44, MHz: 5220, Restricted: &no},
	}, []ScanBSS{{MHz: 5200, Channel: 40, Signal: &minus50}})
	if len(got) != 2 || got[0].Score != got[1].Score || got[0].Score != 66.7 {
		t.Fatalf("an unknown-width neighbour on 40 must cost 36 and 44 the same: %+v", got)
	}
}

func TestOccupiedSpanFollowsTheBandsChannelisation(t *testing.T) {
	w := func(v int) *int { return &v }
	for _, tc := range []struct {
		name      string
		mhz       int
		width     *int
		from, to  int
		estimated bool
	}{
		{"5 GHz 20", 5180, w(20), 5170, 5190, false},
		{"5 GHz 80 from its top channel", 5240, w(80), 5170, 5250, false},
		{"5 GHz 160 above the gap", 5500, w(160), 5490, 5650, false},
		{"5 GHz upper block", 5805, w(80), 5735, 5815, false},
		{"5 GHz 160 has no block on 144", 5720, w(160), 5640, 5800, true},
		{"5 GHz 80 off the channel grid", 5195, w(80), 5155, 5235, true},
		{"5 GHz 40 off the channel grid", 5195, w(40), 5175, 5215, true},
		{"5 GHz unknown width is 40 centred", 5200, nil, 5180, 5220, true},
		{"6 GHz 160", 6035, w(160), 5945, 6105, false},
		{"6 GHz 320 in one channelisation only", 5955, w(320), 5945, 6265, false},
		{"6 GHz 320 in both channelisations", 6115, w(320), 5955, 6275, true},
		{"6 GHz 40 has no block on 233", 7115, w(40), 7095, 7135, true},
		{"2.4 GHz 20", 2437, w(20), 2427, 2447, false},
		{"2.4 GHz 40 side unknown", 2437, w(40), 2417, 2457, true},
		{"2.4 GHz never wider than 40", 2437, w(80), 2417, 2457, true},
		{"narrower than 20 is 20", 5180, w(10), 5170, 5190, false},
	} {
		got := OccupiedSpan(tc.mhz, tc.width, nil)
		if got.FromMHz != tc.from || got.ToMHz != tc.to || got.PlacementEstimated != tc.estimated || got.WidthKnown != (tc.width != nil) {
			t.Errorf("%s: span = %+v, want %d–%d estimated=%v", tc.name, got, tc.from, tc.to, tc.estimated)
		}
	}
}

func TestOccupiedSpanPlacesA24GHz40MHzNetworkOnItsReportedSide(t *testing.T) {
	w := func(v int) *int { return &v }
	for _, tc := range []struct {
		name     string
		mhz      int
		width    *int
		above    *bool
		from, to int
		wantEst  bool
	}{
		{"above", 2412, w(40), ptr(true), 2402, 2442, false},
		{"below", 2462, w(40), ptr(false), 2432, 2472, false},
		{"a reported 80 is held to 40 and still placed", 2437, w(80), ptr(true), 2427, 2467, false},
		{"5 GHz ignores a side", 5180, w(80), ptr(true), 5170, 5250, false},
		{"20 MHz ignores a side", 2437, w(20), ptr(true), 2427, 2447, false},
	} {
		got := OccupiedSpan(tc.mhz, tc.width, tc.above)
		if got.FromMHz != tc.from || got.ToMHz != tc.to || got.PlacementEstimated != tc.wantEst {
			t.Errorf("%s: span = %+v, want %d–%d estimated=%v", tc.name, got, tc.from, tc.to, tc.wantEst)
		}
	}
}

func TestDecodeScanKeepsTheHT40SecondarySideOnlyForA40MHzNetwork(t *testing.T) {
	rows, err := DecodeScan([]byte(`{"results":[
{"bssid":"02:00:00:00:00:01","mhz":2412,"channel":1,"ht_operation":{"secondary_channel_offset":"above"}},
{"bssid":"02:00:00:00:00:02","mhz":2462,"channel":11,"ht_operation":{"secondary_channel_offset":"below"}},
{"bssid":"02:00:00:00:00:03","mhz":2437,"channel":6,"ht_operation":{"secondary_channel_offset":"no secondary"}},
{"bssid":"02:00:00:00:00:04","mhz":2442,"channel":7}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "above", 11: "below", 6: "nil", 7: "nil"}
	for _, row := range rows {
		got := "nil"
		if row.SecondaryAbove != nil {
			got = map[bool]string{true: "above", false: "below"}[*row.SecondaryAbove]
		}
		if got != want[row.Channel] {
			t.Errorf("channel %d side = %s, want %s", row.Channel, got, want[row.Channel])
		}
	}
}

func TestHT40SecondarySideDeterminesOverlapAndSuggestion(t *testing.T) {
	rows, err := DecodeScan([]byte(`{"results":[
{"bssid":"02:00:00:00:00:01","mhz":2412,"channel":1,"signal":-50,"ht_operation":{"secondary_channel_offset":"above"}},
{"bssid":"02:00:00:00:00:02","mhz":2462,"channel":11,"signal":-50,"ht_operation":{"secondary_channel_offset":"below"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if got := overlapOf(2437, row); got != 0.75 {
			t.Errorf("channel %d overlap with channel 6 = %v, want 0.75", row.Channel, got)
		}
	}
	got := ScoreChannels([]Frequency{{MHz: 2412, Channel: 1}, {MHz: 2437, Channel: 6}, {MHz: 2462, Channel: 11}}, rows)
	for _, suggestion := range got {
		want := 50.0
		if suggestion.Channel == 6 {
			want = 40
		}
		if suggestion.Score != want {
			t.Errorf("channel %d score = %v, want %v", suggestion.Channel, suggestion.Score, want)
		}
	}
}

func TestAnalyseChannelsRollsUpEveryChannelAndValuesOnlyEnabledOnes(t *testing.T) {
	no, yes := false, true
	s := func(v int) *int { return &v }
	freqs := []Frequency{
		{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
		{Band: "5g", Channel: 40, MHz: 5200, Restricted: &no},
		{Band: "5g", Channel: 44, MHz: 5220, Restricted: &no},
		{Band: "5g", Channel: 52, MHz: 5260, Restricted: &yes},
		{Band: "5g", Channel: 149, MHz: 5745},
		{Band: "5g", Channel: 153, MHz: 5765, Restricted: &no},
	}
	observations := []ScanBSS{
		{BSSID: "02:00:00:00:00:01", MHz: 5180, Channel: 36, Signal: s(-50), Width: s(80)},
		{BSSID: "02:00:00:00:00:02", MHz: 5180, Channel: 36, Signal: s(-70), Width: s(20)},
		{BSSID: "02:00:00:00:00:03", MHz: 5200, Channel: 40},
		{BSSID: "02:00:00:00:00:04", MHz: 5260, Channel: 52, Signal: s(-80), Width: s(20)},
		{BSSID: "02:00:00:00:00:05", MHz: 5320, Channel: 64, Signal: s(-60), Width: s(20)},
	}
	got := AnalyseChannels(freqs, true, observations)
	if len(got.Channels) != len(freqs) || got.Unlisted != 1 || got.Basis != CongestionBasis {
		t.Fatalf("analysis = %+v", got)
	}
	byChannel := map[int]ChannelRollup{}
	for _, row := range got.Channels {
		byChannel[row.Channel] = row
	}
	c36 := byChannel[36]
	// 36 is the primary of two; the 80 MHz one and the unknown-width (40 MHz) one on 40 also cover it.
	if c36.Networks != 2 || c36.Overlapping != 3 || c36.StrongestDBm == nil || *c36.StrongestDBm != -50 ||
		c36.UnknownSignal != 1 || c36.UnknownWidth != 1 ||
		len(c36.Widths) != 2 || c36.Widths[0] != (WidthCount{MHz: 20, Networks: 1}) || c36.Widths[1] != (WidthCount{MHz: 80, Networks: 1}) {
		t.Fatalf("channel 36 roll-up = %+v", c36)
	}
	c44 := byChannel[44]
	// The 80 MHz network at -50 dBm covers all of 44 (penalty 100); the unknown-width one on 40, centred, covers
	// half of it with the 25 an unknown signal costs (12.5): score 100/2.125 = 47.1.
	if c44.Networks != 0 || c44.Overlapping != 2 || c44.Congestion == nil || *c44.Congestion != 52.9 {
		t.Fatalf("channel 44 roll-up = %+v", c44)
	}
	c153 := byChannel[153]
	if c153.Overlapping != 0 || c153.StrongestDBm != nil || c153.Congestion == nil || *c153.Congestion != 0 {
		t.Fatalf("an enabled channel nobody overlaps must read 0, not unknown: %+v", c153)
	}
	if r := byChannel[52]; r.Availability != AvailabilityRestricted || r.Congestion != nil || r.Networks != 1 {
		t.Fatalf("restricted channel = %+v: keep its roll-up, withhold the value", r)
	}
	if r := byChannel[149]; r.Availability != AvailabilityUnknown || r.Congestion != nil {
		t.Fatalf("unreported availability became a value: %+v", r)
	}
	// The suggestion and the congestion agree: the best score is the lowest congestion, exactly complementary.
	suggestions := ScoreChannels(freqs, observations)
	for _, suggestion := range suggestions {
		row := byChannel[suggestion.Channel]
		if row.Congestion == nil || *row.Congestion != math.Round((100-suggestion.Score)*10)/10 {
			t.Fatalf("channel %d: congestion %v is not 100 − score %v", suggestion.Channel, row.Congestion, suggestion.Score)
		}
	}
	if len(suggestions) != 4 {
		t.Fatalf("suggestions cover %d channels, want the 4 enabled ones", len(suggestions))
	}
}

func TestAnalyseChannelsWithoutAChannelListUsesWhatTheScanSaw(t *testing.T) {
	s := func(v int) *int { return &v }
	got := AnalyseChannels(nil, false, []ScanBSS{
		{BSSID: "02:00:00:00:00:01", MHz: 2462, Channel: 11, Signal: s(-60)},
		{BSSID: "02:00:00:00:00:02", MHz: 2412, Channel: 1, Signal: s(-40)},
		{BSSID: "02:00:00:00:00:03", MHz: 2412, Channel: 1},
	})
	if len(got.Channels) != 2 || got.Channels[0].Channel != 1 || got.Channels[1].Channel != 11 || got.Unlisted != 0 {
		t.Fatalf("rows = %+v", got.Channels)
	}
	for _, row := range got.Channels {
		if row.Availability != AvailabilityUnknown || row.Congestion != nil {
			t.Fatalf("a channel of unknown availability got a value: %+v", row)
		}
	}
	if got.Channels[0].Networks != 2 || *got.Channels[0].StrongestDBm != -40 {
		t.Fatalf("channel 1 = %+v", got.Channels[0])
	}
}

// A neighbour whose primary is not in the radio's list still counts on the
// listed channels its span covers, and a missing signal costs exactly 25.
func TestAnalyseChannelsCountsAnUnlistedNeighbourWhereItOverlaps(t *testing.T) {
	no := false
	s := func(v int) *int { return &v }
	got := AnalyseChannels([]Frequency{{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no}}, true, []ScanBSS{
		{BSSID: "02:00:00:00:00:01", MHz: 5220, Channel: 44, Signal: s(-50), Width: s(80)},
		{BSSID: "02:00:00:00:00:02", MHz: 5180, Channel: 36, Width: s(20)},
	})
	row := got.Channels[0]
	// Penalty 100 (−50 dBm, full overlap) + 25 (no signal, full overlap): score 100/2.25 = 44.4.
	if got.Unlisted != 1 || row.Overlapping != 2 || row.Networks != 1 || row.UnknownSignal != 1 ||
		row.Congestion == nil || *row.Congestion != 55.6 {
		t.Fatalf("analysis = %+v, channel 36 = %+v", got, row)
	}
}

func TestScoreChannelsUsesConservativeWidthWhenScanOmitsIt(t *testing.T) {
	no := false
	minus50 := -50
	got := ScoreChannels([]Frequency{
		{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
		{Band: "5g", Channel: 52, MHz: 5260, Restricted: &no},
	}, []ScanBSS{{MHz: 5200, Signal: &minus50}})
	if len(got) != 2 || got[0].Score >= got[1].Score || got[1].Score != 100 {
		t.Fatalf("unknown-width BSS became zero-width evidence: %+v", got)
	}
}
