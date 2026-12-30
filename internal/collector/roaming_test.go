package collector

import (
	"encoding/json"
	"testing"
)

// The read-back must keep "not set" and "off" apart: an absent option falls
// back to a wifi-scripts default the controller does not assume, and JSON null
// would otherwise decode as false.
func TestParseConfigFlag(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want ConfigFlag
	}{
		{"", FlagNotSet},
		{"null", FlagNotSet},
		{"true", FlagOn},
		{"false", FlagOff},
		{"1", FlagOn},
		{"0", FlagOff},
		{"2", FlagUnrecognised},
		{`"1"`, FlagOn},
		{`"0"`, FlagOff},
		{`"yes"`, FlagOn},
		{`"Off"`, FlagOff},
		{`"maybe"`, FlagUnrecognised},
		{`["1"]`, FlagUnrecognised},
	} {
		if got := parseConfigFlag(json.RawMessage(c.raw)); got != c.want {
			t.Errorf("parseConfigFlag(%s) = %v, want %v", c.raw, got, c.want)
		}
	}
}

// The ownership marker counts only as the renderer writes it and an apply's
// prune tests it: the string "1". Every other spelling a UCI boolean allows
// would promise a removal the prune does not make.
func TestOwnershipMarkedOnlyAsThePruneReadsIt(t *testing.T) {
	for raw, want := range map[string]bool{
		`"1"`: true, `"on"`: false, `"yes"`: false, `"true"`: false, `true`: false, `1`: false, `"0"`: false,
		`" 1"`: false, `null`: false, ``: false,
	} {
		if got := ownershipMarked(json.RawMessage(raw)); got != want {
			t.Errorf("ownershipMarked(%s) = %v, want %v", raw, got, want)
		}
	}
}

// The counters come from an OpenWrt patch. A build without them, or with a
// table that lost a field or carries one of another type, reports "not
// reported", never zero, and keeps the rest of the reply.
func TestAPStatusCountersAbsentOrPartialAreNil(t *testing.T) {
	for name, raw := range map[string]string{
		"absent":       `{"bssid":"02:00:00:00:00:01","ssid":"x"}`,
		"partial wnm":  `{"bssid":"02:00:00:00:00:01","ssid":"x","rrm":{},"wnm":{"bss_transition_query_rx":1}}`,
		"renamed rrm":  `{"bssid":"02:00:00:00:00:01","ssid":"x","rrm":{"nr_tx":3}}`,
		"mistyped rrm": `{"bssid":"02:00:00:00:00:01","ssid":"x","rrm":{"neighbor_report_tx":"3"},"wnm":[]}`,
	} {
		var s Snapshot
		if err := decodeAPStatus("wlan0")(json.RawMessage(raw), &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ap := s.APs[0]
		if ap.RRM != nil || ap.WNM != nil {
			t.Errorf("%s: counters invented: rrm=%+v wnm=%+v", name, ap.RRM, ap.WNM)
		}
		if ap.BSSID != "02:00:00:00:00:01" || ap.SSID != "x" {
			t.Errorf("%s: the rest of the reply was lost: %+v", name, ap)
		}
	}
}

// Against the mock: an option the device's configuration sets is read back,
// one it does not set stays "not set", and the get_status counters arrive in
// the stock shape.
func TestRoamingReadBackAndCountersFromMock(t *testing.T) {
	m := newMockPoll(t)
	if err := m.admin.Call(m.ctx, "uci", "add", map[string]any{
		"config": "wireless", "name": "oowrt_wlan1_radio0", "type": "wifi-iface",
		"values": map[string]string{"device": "radio0", "mode": "ap", "ssid": "Roam",
			"network": "lan", "encryption": "psk2", "key": "not-read",
			"ieee80211r": "0", "ieee80211k": "1"},
	}, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	// apply, not commit: the mock rebuilds its runtime wireless state on apply,
	// as a device reloads wifi then.
	if err := m.admin.Call(m.ctx, "uci", "apply", map[string]any{"rollback": false}, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	first := m.poll()
	cfg, ok := first.WirelessRoaming["oowrt_wlan1_radio0"]
	if !ok {
		t.Fatalf("section not read back: %+v", first.WirelessRoaming)
	}
	if cfg != (RoamingConfig{FT: FlagOff, RRM: FlagOn, BTM: FlagNotSet, SSID: "Roam", Radio: "radio0", Mode: "ap"}) {
		t.Errorf("read back %+v", cfg)
	}
	iface := ""
	for name, section := range first.IfaceSections {
		if section == "oowrt_wlan1_radio0" {
			iface = name
		}
	}
	if iface == "" {
		t.Fatalf("no interface for the section: %v", first.IfaceSections)
	}

	m.call("set_hostapd_counters", map[string]any{"ifname": iface, "counters": map[string]any{
		"neighbor_report_tx": 5, "bss_transition_request_tx": 2}})
	m.discovery(false)
	second := m.poll()
	if second.WirelessRoaming != nil {
		t.Error("a poll that did not read the configuration carried a read-back")
	}
	for _, ap := range second.APs {
		if ap.Iface != iface {
			continue
		}
		if ap.RRM == nil || ap.RRM.NeighborReportTx != 5 {
			t.Errorf("rrm = %+v", ap.RRM)
		}
		if ap.WNM == nil || ap.WNM.BSSTransitionRequestTx != 2 || ap.WNM.BSSTransitionQueryRx != 0 {
			t.Errorf("wnm = %+v", ap.WNM)
		}
		return
	}
	t.Fatalf("%s was not asked: %+v", iface, second.APs)
}
