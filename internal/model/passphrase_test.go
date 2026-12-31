package model

import (
	"strings"
	"testing"
)

func TestPasswordsTheAccessPointRefusesAreReported(t *testing.T) {
	hexKey := strings.Repeat("a", 64)
	for _, tc := range []struct {
		mode SecurityMode
		key  string
		ok   bool
	}{
		{SecPSK2, "seven77", false},
		{SecPSK2, "eight888", true},
		{SecPSK2, strings.Repeat("a", 63), true},
		{SecPSK2, hexKey, true},
		{SecPSK2, strings.Repeat("z", 64), false},
		{SecPSK2, strings.Repeat("a", 65), false},
		{SecSAE, "seven77", false},
		{SecSAE, "eight888", true},
		{SecSAE, hexKey, false},
		{SecSAEMixed, hexKey, false},
		{SecPSK2, strings.Repeat("ж", 31), true},
		{SecPSK2, strings.Repeat("ж", 32), false},
	} {
		site := Site{Networks: []Network{{ID: 1, Name: "lan", VLAN: 1}}, Groups: []APGroup{{ID: 1}},
			WLANs: []WLAN{{ID: 1, SSID: "Home", NetworkID: 1, GroupID: 1, Bands: []Band{Band5G}, Security: Security{Mode: tc.mode, Key: tc.key}, Enabled: true}}}
		reported := false
		for _, err := range site.Validate() {
			reported = reported || strings.Contains(err.Error(), "8 to 63 characters")
			if strings.Contains(err.Error(), tc.key) {
				t.Error("the password is in the message")
			}
		}
		if reported == tc.ok {
			t.Errorf("%s with %d characters: reported %v", tc.mode, len(tc.key), reported)
		}
	}
}

// A network that is switched off is not rendered, so an old key in it must not
// stop changes to the rest of the site.
func TestADisabledNetworksPasswordIsNotReported(t *testing.T) {
	site := Site{UUID: "abc", Networks: []Network{{ID: 1, Name: "lan", VLAN: 1}}, Groups: []APGroup{{ID: 1}},
		WLANs: []WLAN{{ID: 1, SSID: "Old", NetworkID: 1, GroupID: 1, Bands: []Band{Band5G}, Security: Security{Mode: SecPSK2, Key: "seven77"}}}}
	if errs := site.Validate(); len(errs) != 0 {
		t.Fatalf("disabled: %v", errs)
	}
	site.WLANs[0].Enabled = true
	if errs := site.Validate(); len(errs) != 1 {
		t.Fatalf("enabled: %v, want the password reported", errs)
	}
}

func TestTheMessageNamesTheWayOut(t *testing.T) {
	for key, want := range map[string]string{strings.Repeat("a", 64): "choose WPA2 to keep it", strings.Repeat("ж", 40): "counts as two or more"} {
		if got := keyError(WLAN{SSID: "Home", Security: Security{Mode: SecSAEMixed, Key: key}}).Error(); !strings.Contains(got, want) || strings.Contains(got, key) {
			t.Errorf("message %q, want %q and no key", got, want)
		}
	}
}
