package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func TestRouterClockUsesUTCLuCISourceAndStrictVersionFallback(t *testing.T) {
	p := &poller{c: New(newRecorder(), Options{}), target: Target{DeviceID: 1}}
	var clock call
	for _, spec := range p.buildCalls(Baseline, nil, nil) {
		if spec.clockMethod != "" {
			clock = spec
			break
		}
	}
	if clock.inv.Object != "luci" || clock.inv.Method != clockMethodUnix || !clock.optional {
		t.Fatalf("initial clock call=%+v", clock)
	}
	for _, tc := range []struct {
		status ubus.Status
		want   bool
	}{
		{ubus.StatusMethodNotFound, true},
		{ubus.StatusNotFound, false},
		{ubus.StatusPermissionDenied, false},
		{ubus.StatusNotSupported, false},
	} {
		if got := shouldFallbackClock(clockMethodUnix, tc.status); got != tc.want {
			t.Errorf("getUnixtime %s fallback=%v, want %v", tc.status, got, tc.want)
		}
		if shouldFallbackClock(clockMethodLocal, tc.status) {
			t.Errorf("legacy method %s triggered another fallback", tc.status)
		}
	}
	for _, tc := range []struct {
		method string
		status ubus.Status
		want   bool
	}{
		{clockMethodUnix, ubus.StatusNotFound, true},
		{clockMethodUnix, ubus.StatusMethodNotFound, false},
		{clockMethodLocal, ubus.StatusMethodNotFound, true},
		{clockMethodLocal, ubus.StatusNotFound, true},
		{clockMethodLocal, ubus.StatusPermissionDenied, false},
	} {
		if got := clockSourceUnavailable(tc.method, tc.status); got != tc.want {
			t.Errorf("%s %s unavailable=%v, want %v", tc.method, tc.status, got, tc.want)
		}
	}

	snap := Snapshot{DeviceID: 1, clockAttempted: true,
		clockMethodMissing: clockMethodUnix}
	p.succeed(snap)
	if got := p.clockSourceMethod(); got != clockMethodLocal {
		t.Fatalf("clock source after METHOD_NOT_FOUND=%q", got)
	}
	p.succeed(Snapshot{DeviceID: 1, clockAttempted: true, clockUnavailable: true})
	if got := p.clockSourceMethod(); got != "" {
		t.Fatalf("clock source after both methods absent=%q", got)
	}
	for _, spec := range p.buildCalls(Baseline, nil, nil) {
		if spec.clockMethod != "" {
			t.Fatalf("unavailable clock source was retried: %+v", spec.inv)
		}
	}
}

func TestDecodeRouterUnixTimeRequiresNumericResult(t *testing.T) {
	for _, want := range []int64{0, 1788253200, maxExactClockInteger} {
		var snap Snapshot
		raw := json.RawMessage(fmt.Sprintf(`{"result":%d}`, want))
		if err := decodeRouterUnixTime(raw, &snap); err != nil {
			t.Fatalf("decode %d: %v", want, err)
		}
		if snap.RouterUnixTime == nil || *snap.RouterUnixTime != want {
			t.Fatalf("router Unix time=%v, want %d", snap.RouterUnixTime, want)
		}
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{}`),
		json.RawMessage(`{"result":"1788253200"}`),
		json.RawMessage(`{"result":null}`),
		json.RawMessage(`{"result":-1}`),
		json.RawMessage(`{"result":9007199254740992}`),
		json.RawMessage(`{"result":1.5}`),
		json.RawMessage(`{"result":9223372036854775808}`),
	} {
		if err := decodeRouterUnixTime(raw, &Snapshot{}); err == nil {
			t.Errorf("accepted invalid clock response %s", raw)
		}
	}
}

func TestLogReadCallsUseBoundedNonStreamingSlowCadence(t *testing.T) {
	now := time.Unix(100, 0)
	c := New(newRecorder(), Options{Now: func() time.Time { return now }})
	p := &poller{c: c, target: Target{DeviceID: 1}}
	assert := func(calls []call, want int) {
		t.Helper()
		got := 0
		for _, call := range calls {
			if call.inv.Object != "log" || call.inv.Method != "read" {
				continue
			}
			got++
			args, ok := call.inv.Args.(map[string]any)
			if !ok || args["lines"] != 512 || args["stream"] != false {
				t.Fatalf("log.read args=%#v", call.inv.Args)
			}
		}
		if got != want {
			t.Fatalf("log.read calls=%d, want %d", got, want)
		}
	}
	assert(p.buildCalls(Baseline, nil, nil), 1)
	assert(p.buildCalls(Focused, nil, nil), 0)
	now = now.Add(logReadInterval)
	assert(p.buildCalls(Focused, nil, nil), 1)
}

func TestLogReadDecodersRequireRowsBootAndOneRunningPID(t *testing.T) {
	var snap Snapshot
	if err := decodeLogBootID(json.RawMessage(`{"data":"01234567-89ab-cdef-0123-456789abcdef\n"}`), &snap); err != nil {
		t.Fatal(err)
	}
	if err := decodeLogService(json.RawMessage(`{"log":{"instances":{"logd":{"running":true,"pid":321}}}}`), &snap); err != nil {
		t.Fatal(err)
	}
	if err := decodeLogRows(json.RawMessage(`{"log":[{"msg":"ready","id":4,"priority":30,"source":2,"time":1787160000123}]}`), &snap); err != nil {
		t.Fatal(err)
	}
	snap.LogsFresh = snap.logReadOK && snap.logBootOK && snap.logPIDOK
	if !snap.LogsFresh || snap.LogEpoch.PID != 321 || len(snap.Logs) != 1 {
		t.Fatalf("snapshot=%+v", snap)
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"data":"not-a-boot-id"}`),
		json.RawMessage(`{"log":{"instances":{}}}`),
	} {
		var bad Snapshot
		var err error
		if string(raw) == `{"data":"not-a-boot-id"}` {
			err = decodeLogBootID(raw, &bad)
		} else {
			err = decodeLogService(raw, &bad)
		}
		if err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestDecodeAssoclistPreservesQualityFieldAvailability(t *testing.T) {
	var snap Snapshot
	raw := json.RawMessage(`{"results":[
		{"mac":"aa:bb:cc:11:22:33","signal":0,"rx":{"bytes":0,"rate":0},"tx":{"bytes":0,"rate":0,"packets":0,"retries":0,"failed":0}},
		{"mac":"aa:bb:cc:11:22:44","tx":{"packets":3,"retries":0}}
	]}`)
	if err := decodeAssoclist("phy0-ap1")(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Stations) != 2 {
		t.Fatalf("stations=%d", len(snap.Stations))
	}
	complete, partial := snap.Stations[0], snap.Stations[1]
	if !complete.PresenceKnown || !complete.SignalKnown || !complete.TXQualityKnown ||
		!complete.RX.BytesKnown || !complete.RX.RateKnown ||
		!complete.TX.BytesKnown || !complete.TX.RateKnown {
		t.Fatalf("present zero fields lost: %+v", complete)
	}
	if !partial.PresenceKnown || partial.SignalKnown || partial.TXQualityKnown ||
		partial.RX.BytesKnown || partial.RX.RateKnown ||
		partial.TX.BytesKnown || partial.TX.RateKnown {
		t.Fatalf("missing fields became observed zeroes: %+v", partial)
	}
}

func TestDecodeNetDevicesPreservesPerDirectionCounterPresence(t *testing.T) {
	var snap Snapshot
	raw := json.RawMessage(`{"eth0":{"up":true,"statistics":{"rx_bytes":0}},"eth1":{"statistics":{"tx_bytes":7}}}`)
	if err := decodeNetDevices(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.NetDevsFresh || !snap.Interfaces["eth0"].Stats.RxBytesKnown ||
		snap.Interfaces["eth0"].Stats.TxBytesKnown ||
		snap.Interfaces["eth1"].Stats.RxBytesKnown ||
		!snap.Interfaces["eth1"].Stats.TxBytesKnown {
		t.Fatalf("counter presence was flattened: %+v", snap.Interfaces)
	}
}

func TestDecodeSurveyRequiresFrequencyAndCounterPresence(t *testing.T) {
	var snap Snapshot
	if err := decodeSurvey("phy0-ap0")(json.RawMessage(
		`{"results":[{"mhz":5180,"active_time":0,"busy_time":0}]}`), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Surveys) != 1 || !snap.Surveys[0].MHzKnown ||
		!snap.Surveys[0].ActiveTimeKnown || !snap.Surveys[0].BusyTimeKnown {
		t.Fatalf("survey presence=%+v", snap.Surveys)
	}
	before := len(snap.Surveys)
	if err := decodeSurvey("phy0-ap0")(json.RawMessage(
		`{"results":[{"mhz":5180,"busy_time":9}]}`), &snap); err == nil {
		t.Fatal("survey without active_time was accepted")
	}
	if len(snap.Surveys) != before {
		t.Fatal("a rejected partial survey mutated the snapshot")
	}
}

func TestDegradationCauseKeepsFailureDomainsDistinct(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status ubus.Status
		want   DegradationCause
	}{
		{"permission status", errors.New("denied"), ubus.StatusPermissionDenied, CausePermission},
		{"unsupported status", errors.New("no method"), ubus.StatusNotSupported, CauseUnsupported},
		{"timeout status", errors.New("late"), ubus.StatusTimeout, CauseTransport},
		{"device error status", errors.New("remote failure"), ubus.StatusUnknownError, CauseDevice},
		{"invalid request", errors.New("bad args"), ubus.StatusInvalidArgument, CauseProtocol},
		{"ACL denial", &ubus.DeniedError{Retried: true}, ubus.StatusOK, CausePermission},
		{"protocol response", &ubus.ProtocolError{Code: 502, Message: "bad gateway"}, ubus.StatusOK, CauseProtocol},
		{"unclassified", errors.New("busy"), ubus.StatusOK, CauseUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := degradationCause(tc.err, tc.status); got != tc.want {
				t.Fatalf("cause = %q, want %q", got, tc.want)
			}
		})
	}
}

// The baseline poll keeps WHICH clients an AP has, not just how many, and
// lower-cases their MACs on the way in.
//
// hostapd.get_clients already carries every MAC and its RSSI on every poll;
// the decoder kept len() and dropped the rest, so the clients grid reported
// "unknown" for connection, access point and signal while two devices were
// associated and hostapd was reporting both.
//
// Case matters because the sources disagree. These locally administered
// fixtures preserve the measured upper/lower-case mismatch without retaining
// client identifiers. A join that does not normalize misses every row.
func TestAPClientsKeepsMACsAndLowerCasesThem(t *testing.T) {
	var s Snapshot
	raw := []byte(`{"clients":{"02:00:00:AB:61:02":{"assoc":true,"signal":-46},
	                            "02:00:00:ab:61:03":{"assoc":true}}}`)
	if err := decodeAPClients("phy0-ap0")(raw, &s); err != nil {
		t.Fatal(err)
	}
	ap := s.ap("phy0-ap0")
	if ap.Clients == nil || *ap.Clients != 2 {
		t.Fatalf("client count = %v, want 2", ap.Clients)
	}
	st, ok := ap.Stations["02:00:00:ab:61:02"]
	if !ok {
		t.Fatalf("upper-case MAC was not normalised: %v", keysOf(ap.Stations))
	}
	if st.Signal == nil || *st.Signal != -46 {
		t.Errorf("signal = %v, want -46", st.Signal)
	}
	if st.Iface != "phy0-ap0" {
		t.Errorf("iface = %q", st.Iface)
	}
	// A station hostapd lists without an RSSI is associated and unmeasured.
	quiet, ok := ap.Stations["02:00:00:ab:61:03"]
	if !ok {
		t.Fatal("a station with no signal field was dropped")
	}
	if quiet.Signal != nil {
		t.Errorf("signal = %v; nothing reported one", *quiet.Signal)
	}
}

// A get_clients answer without a clients map did not count anybody; reading it
// as an empty AP would record a confident zero on that radio.
func TestAPClientsWithoutAMapIsNotAnEmptyAP(t *testing.T) {
	for _, raw := range []string{`{}`, `{"clients":null}`} {
		var s Snapshot
		if err := decodeAPClients("phy0-ap0")([]byte(raw), &s); err == nil {
			t.Errorf("%s decoded as a population", raw)
		}
		if ap := s.ap("phy0-ap0"); ap.Clients != nil || ap.Stations != nil {
			t.Errorf("%s left a count: %+v", raw, ap)
		}
	}
	var s Snapshot
	if err := decodeAPClients("phy0-ap0")([]byte(`{"clients":{}}`), &s); err != nil || *s.ap("phy0-ap0").Clients != 0 {
		t.Errorf("an explicit empty map is a measured zero: err=%v", err)
	}
}

// A station still in its handshake is associated but not authorized, and a
// wireless bridge's backhaul carries the wds flag. Both still count as
// associated stations; what they prove is up to the reader.
func TestAPClientsKeepTheAuthorizedAndWDSFlags(t *testing.T) {
	var s Snapshot
	if err := decodeAPClients("phy0-ap0")([]byte(`{"freq":2437,"clients":{
		"02:00:00:ab:61:01":{"assoc":true,"authorized":true,"wds":false},
		"02:00:00:ab:61:02":{"assoc":true,"authorized":false,"wds":false},
		"02:00:00:ab:61:03":{"assoc":true,"authorized":true,"wds":true},
		"02:00:00:ab:61:04":{"assoc":true}}}`), &s); err != nil {
		t.Fatal(err)
	}
	ap := s.ap("phy0-ap0")
	if ap.Clients == nil || *ap.Clients != 4 {
		t.Fatalf("clients=%v, want 4", ap.Clients)
	}
	for mac, want := range map[string][2]bool{"02:00:00:ab:61:01": {true, false}, "02:00:00:ab:61:02": {false, false},
		"02:00:00:ab:61:03": {true, true}, "02:00:00:ab:61:04": {false, false}} {
		if st := ap.Stations[mac]; st.Authorized != want[0] || st.WDS != want[1] {
			t.Errorf("%s: authorized=%v wds=%v, want %v", mac, st.Authorized, st.WDS, want)
		}
	}
}

// hostapd lists stations it holds any state for, flagged; one only
// authenticated, or still held by the BSS it roamed away from, has
// "assoc": false. It is not a client there: not counted, no sighting, so a
// roamed client has one association, not two. hostapd flags every station,
// so one without the flag is unverified: no sighting, and that BSS's count
// is unknown rather than short.
func TestAPClientsCountsOnlyAssociatedStations(t *testing.T) {
	var s Snapshot
	if err := decodeAPClients("phy0-ap0")([]byte(`{"freq":2437,"clients":{
		"02:00:00:ab:61:01":{"auth":true,"assoc":true,"signal":-50},
		"02:00:00:ab:61:02":{"auth":true,"assoc":false,"signal":-80}}}`), &s); err != nil {
		t.Fatal(err)
	}
	if err := decodeAPClients("phy1-ap0")([]byte(`{"freq":5180,"clients":{
		"02:00:00:ab:61:02":{"auth":true,"assoc":true,"signal":-55}}}`), &s); err != nil {
		t.Fatal(err)
	}
	old := s.ap("phy0-ap0")
	if old.Clients == nil || *old.Clients != 1 || old.ClientsFreq != 2437 {
		t.Fatalf("stations = %v freq = %d, want 1 associated station at 2437", keysOf(old.Stations), old.ClientsFreq)
	}
	if _, ok := old.Stations["02:00:00:ab:61:02"]; ok {
		t.Error("a station flagged assoc:false was kept as a client")
	}
	s.APsFresh = true
	stations, complete := s.LiveStations()
	if !complete {
		t.Fatal("complete reads reported incomplete")
	}
	if got := stations["02:00:00:ab:61:02"]; len(got) != 1 || got[0].Iface != "phy1-ap0" {
		t.Fatalf("roamed client = %+v, want one association, on phy1-ap0", got)
	}
	if total, ok := s.ClientCount(); !ok || total != 2 {
		t.Fatalf("total = %d known=%v, want a known 2", total, ok)
	}

	// The same BSS listing a station without the flag.
	if err := decodeAPClients("phy0-ap0")([]byte(`{"freq":2437,"clients":{
		"02:00:00:ab:61:01":{"auth":true,"assoc":true,"signal":-50},
		"02:00:00:ab:61:03":{"signal":-60}}}`), &s); err != nil {
		t.Fatal(err)
	}
	if old := s.ap("phy0-ap0"); old.Clients != nil {
		t.Fatalf("count = %d with an unverified station, want unknown", *old.Clients)
	}
	stations, complete = s.LiveStations()
	if complete {
		t.Error("stations from a BSS with an unverified entry were marked complete")
	}
	if _, ok := stations["02:00:00:ab:61:03"]; ok {
		t.Error("a station without an association flag became a sighting")
	}
	if got := stations["02:00:00:ab:61:01"]; len(got) != 1 {
		t.Errorf("the flagged station = %+v, want it kept as a sighting", got)
	}
	if total, ok := s.ClientCount(); ok {
		t.Errorf("total = %d known with an unverified station, want unknown", total)
	}
}

func TestLiveStationsPreservesOneMACOnCompetingBSSes(t *testing.T) {
	signalA, signalB := -46, -71
	s := Snapshot{APsFresh: true, APs: []AP{
		{Iface: "phy1-ap0", Stations: map[string]LiveStation{
			"AA:BB:CC:DD:EE:FF": {Iface: "phy1-ap0", Signal: &signalB},
		}},
		{Iface: "phy0-ap0", Stations: map[string]LiveStation{
			"aa:bb:cc:dd:ee:ff": {Iface: "phy0-ap0", Signal: &signalA},
		}},
	}}
	stations, known := s.LiveStations()
	if !known {
		t.Fatal("complete AP reads reported unknown")
	}
	got := stations["aa:bb:cc:dd:ee:ff"]
	if len(got) != 2 || got[0].Iface != "phy0-ap0" || got[1].Iface != "phy1-ap0" {
		t.Fatalf("competing BSS sightings were collapsed or unstable: %+v", got)
	}
}

// triBand is a three-radio snapshot: radio0 configured 2g with no measured
// frequency, radio1 measured on 5 GHz, radio2 measured on 6 GHz.
func triBand() Snapshot {
	mhz5, mhz6 := 5180, 5975
	one, two, zero := 1, 2, 0
	station := func(iface string) map[string]LiveStation {
		return map[string]LiveStation{"02:00:00:00:00:" + iface[3:4] + "1": {Iface: iface}}
	}
	return Snapshot{
		APsFresh: true, RadiosKnown: true,
		IfaceRadios: map[string]string{"phy0-ap0": "radio0", "phy1-ap0": "radio1", "phy1-ap1": "radio1", "phy2-ap0": "radio2"},
		Radios: []radio.LiveState{
			{InventoryRadio: radio.InventoryRadio{Key: "radio0", Band: "2g"}, InventoryObservedAt: 1_000},
			{InventoryRadio: radio.InventoryRadio{Key: "radio1", Band: "5g", CurrentMHz: &mhz5}, InventoryObservedAt: 1_000},
			{InventoryRadio: radio.InventoryRadio{Key: "radio2", Band: "6g", CurrentMHz: &mhz6}, InventoryObservedAt: 1_000},
		},
		APs: []AP{
			{Iface: "phy0-ap0", Freq: 2412, Clients: &one, Stations: station("phy0-ap0")},
			{Iface: "phy1-ap0", Freq: 5180, Clients: &one, Stations: station("phy1-ap0")},
			{Iface: "phy1-ap1", Freq: 5180, Clients: &zero, Stations: map[string]LiveStation{}},
			{Iface: "phy2-ap0", Clients: &two, Stations: map[string]LiveStation{
				"02:00:00:00:00:21": {Iface: "phy2-ap0"}, "02:00:00:00:00:22": {Iface: "phy2-ap0"},
			}},
		},
	}
}

func TestLiveStationsJoinsEachBSSToItsRadioBand(t *testing.T) {
	bandOf := func(s Snapshot, mac string) string {
		t.Helper()
		stations, known := s.LiveStations()
		if !known || len(stations[mac]) != 1 {
			t.Fatalf("stations = %+v known=%v", stations, known)
		}
		return stations[mac][0].Band
	}
	s := triBand()
	for mac, want := range map[string]string{
		"02:00:00:00:00:01": "2g", // configured band, no measurement
		"02:00:00:00:00:11": "5g",
		"02:00:00:00:00:21": "6g", // no hostapd frequency: the inventory decides
	} {
		if got := bandOf(s, mac); got != want {
			t.Errorf("%s band = %q, want %q", mac, got, want)
		}
	}
	// The band carries its own expiry: the inventory entry's, so a cached
	// station set cannot serve it after the inventory itself went stale.
	if stations, _ := s.LiveStations(); !stations["02:00:00:00:00:11"][0].BandUntil.Equal(time.UnixMilli(1_000).Add(rediscoverInterval)) {
		t.Errorf("band expiry = %v", stations["02:00:00:00:00:11"][0].BandUntil)
	}

	// Each way the join can fail leaves the band empty rather than guessed.
	for name, mutate := range map[string]func(*Snapshot){
		"stale inventory":        func(s *Snapshot) { s.RadiosStale = true },
		"inventory never read":   func(s *Snapshot) { s.RadiosKnown = false },
		"interface maps to none": func(s *Snapshot) { delete(s.IfaceRadios, "phy1-ap0") },
		"hostapd disagrees":      func(s *Snapshot) { s.APs[1].Freq = 2437 },
		// A sibling BSS on the same radio contradicting it puts the whole
		// radio's mapping in doubt, not only that BSS.
		"sibling BSS disagrees": func(s *Snapshot) { s.APs[2].Freq = 2437 },
		"measured contradicts configured": func(s *Snapshot) {
			mhz := 2412
			s.Radios[1].CurrentMHz = &mhz
		},
		"measured in no band": func(s *Snapshot) {
			mhz := 900
			s.Radios[1].CurrentMHz = &mhz
		},
		// Same band, another channel: two 5 GHz radios only differ in MHz,
		// so a BSS off its radio's measured channel is on the other radio.
		"hostapd on another channel of the band": func(s *Snapshot) { s.APs[1].Freq = 5200 },
		"unmeasured radio, siblings on two channels": func(s *Snapshot) {
			s.Radios[1].CurrentMHz = nil
			s.APs[2].Freq = 5200
		},
		// The BSS's get_clients reply moved channel since its get_status.
		"get_clients on another channel": func(s *Snapshot) { s.APs[1].ClientsFreq = 5200 },
	} {
		s := triBand()
		mutate(&s)
		if got := bandOf(s, "02:00:00:00:00:11"); got != "" {
			t.Errorf("%s: band = %q, want none", name, got)
		}
	}
}

func TestRadioClientsCountsUnderTheRadioKeyAllOrNothing(t *testing.T) {
	tri := triBand()
	got, ok := tri.RadioClients()
	want := []RadioClients{{"radio0", "2g", 1}, {"radio1", "5g", 1}, {"radio2", "6g", 2}}
	if !ok || !slices.Equal(got, want) {
		t.Fatalf("radio clients = %+v ok=%v, want %+v", got, ok, want)
	}
	// The split expires with the oldest inventory entry it rests on.
	tri.Radios[2].InventoryObservedAt = 500
	if until := tri.RadioClientsUntil(); !until.Equal(time.UnixMilli(500).Add(rediscoverInterval)) {
		t.Errorf("split expiry = %v, want the oldest entry's", until)
	}

	for name, mutate := range map[string]func(*Snapshot){
		"AP list incomplete":    func(s *Snapshot) { s.APsFresh = false },
		"one BSS did not count": func(s *Snapshot) { s.APs[3].Clients = nil },
		"one BSS maps to none":  func(s *Snapshot) { delete(s.IfaceRadios, "phy1-ap1") },
		"stale inventory":       func(s *Snapshot) { s.RadiosStale = true },
		// hostapd placing a BSS in another band than its radio means the
		// interface map is wrong for that radio, so its count is too.
		"hostapd contradicts radio": func(s *Snapshot) { s.APs[2].Freq = 2437 },
		// The same poll's interface list names a BSS this poll never asked.
		"BSS discovered but not asked": func(s *Snapshot) {
			s.IfacesFresh = true
			s.Ifaces = []string{"phy0-ap0", "phy1-ap0", "phy1-ap1", "phy1-ap2", "phy2-ap0"}
		},
		// iwinfo.devices failed, but the inventory read of the same poll names
		// a new AP interface the batch did not ask.
		"BSS in the inventory but not asked": func(s *Snapshot) {
			s.radioInventoryOK = true
			s.IfaceModes = map[string]string{"phy0-ap0": "ap", "phy1-ap0": "ap", "phy1-ap1": "ap", "phy1-ap2": "ap", "phy2-ap0": "ap"}
			s.wirelessIfaces = []string{"phy0-ap0", "phy1-ap0", "phy1-ap1", "phy1-ap2", "phy2-ap0"}
		},
		// The same, for an interface the reply names without a mode.
		"mode-less BSS in the inventory but not asked": func(s *Snapshot) {
			s.radioInventoryOK = true
			s.wirelessIfaces = []string{"phy0-ap0", "phy1-ap0", "phy1-ap1", "phy1-ap2", "phy2-ap0"}
		},
		// No band to compare against, and the evidence still contradicts itself.
		"configured 5g, measured 2.4 GHz": func(s *Snapshot) {
			mhz := 2412
			s.Radios[1].CurrentMHz = &mhz
		},
		"unlabelled radio, BSSes in two bands": func(s *Snapshot) {
			s.Radios[1].Band, s.Radios[1].CurrentMHz = "", nil
			s.APs[2].Freq = 2412
		},
		"hostapd on another channel of the band": func(s *Snapshot) { s.APs[2].Freq = 5200 },
		"unmeasured radio, siblings on two channels": func(s *Snapshot) {
			s.Radios[1].CurrentMHz = nil
			s.APs[1].Freq = 5200
		},
		"get_clients on another channel": func(s *Snapshot) { s.APs[2].ClientsFreq = 5200 },
		// A discovery read was due and both failed: the cached list behind
		// this batch was not re-checked.
		"both discovery reads failed":       func(s *Snapshot) { s.ifacesAsked, s.radioInventoryAsked = true, true },
		"the one discovery read due failed": func(s *Snapshot) { s.ifacesAsked = true },
		// None was due on this batch, but the last attempt failed in full
		// and none has answered since.
		"discovery unconfirmed since the last attempt": func(s *Snapshot) { s.discoveryUnconfirmed = true },
	} {
		s := triBand()
		mutate(&s)
		if got, ok := s.RadioClients(); ok {
			t.Errorf("%s: reported %+v as known", name, got)
		}
	}

	none := Snapshot{APsFresh: true}
	if got, ok := none.RadioClients(); !ok || got == nil || len(got) != 0 {
		t.Errorf("no BSS: %+v ok=%v, want a known empty list", got, ok)
	}

	// A batch that missed a BSS cannot mark its sightings complete either.
	short := triBand()
	short.radioInventoryOK = true
	short.wirelessIfaces = []string{"phy1-ap2"}
	if _, complete := short.LiveStations(); complete {
		t.Error("stations from a batch that missed a discovered BSS were marked complete")
	}
}

// A client mid-roam that two BSSes of one device both list in the same batch
// is one client. On one radio it is counted once there; across two radios the
// total still counts it once, and the split is withheld because its band is in
// doubt (summing either way puts a client on a band twice or on the wrong one).
func TestRoamingStationIsCountedOnce(t *testing.T) {
	one, two := 1, 2
	sameRadio := triBand()
	sameRadio.APs[2].Clients = &one
	sameRadio.APs[2].Stations = map[string]LiveStation{"02:00:00:00:00:11": {Iface: "phy1-ap1"}}
	if total, ok := sameRadio.ClientCount(); !ok || total != 4 {
		t.Errorf("same radio: total = %d,%v, want 4", total, ok)
	}
	want := []RadioClients{{"radio0", "2g", 1}, {"radio1", "5g", 1}, {"radio2", "6g", 2}}
	if got, ok := sameRadio.RadioClients(); !ok || !slices.Equal(got, want) {
		t.Errorf("same radio: split = %+v,%v, want %+v", got, ok, want)
	}

	crossRadio := triBand()
	crossRadio.APs[0].Clients = &two
	crossRadio.APs[0].Stations = map[string]LiveStation{
		"02:00:00:00:00:01": {Iface: "phy0-ap0"}, "02:00:00:00:00:11": {Iface: "phy0-ap0"},
	}
	if total, ok := crossRadio.ClientCount(); !ok || total != 4 {
		t.Errorf("two radios: total = %d,%v, want 4", total, ok)
	}
	if got, ok := crossRadio.RadioClients(); ok {
		t.Errorf("two radios: split %+v reported as known", got)
	}
}

// iwinfo.devices answering without a devices array did not list anything, so
// it cannot vouch that the batch asked every BSS.
func TestDecodeIfacesRequiresADevicesList(t *testing.T) {
	for _, raw := range []string{`{}`, `{"devices":null}`} {
		var s Snapshot
		if err := decodeIfaces(json.RawMessage(raw), &s); err == nil || s.IfacesFresh {
			t.Errorf("%s: err=%v fresh=%v, want an error and no fresh list", raw, err, s.IfacesFresh)
		}
	}
	var s Snapshot
	if err := decodeIfaces(json.RawMessage(`{"devices":[]}`), &s); err != nil || !s.IfacesFresh || len(s.Ifaces) != 0 {
		t.Errorf("empty list: err=%v fresh=%v ifaces=%v, want a known empty list", err, s.IfacesFresh, s.Ifaces)
	}
}

func keysOf(m map[string]LiveStation) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
