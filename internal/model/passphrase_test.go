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
	} {
		site := Site{Networks: []Network{{ID: 1, Name: "lan", VLAN: 1}}, Groups: []APGroup{{ID: 1}},
			WLANs: []WLAN{{ID: 1, SSID: "Home", NetworkID: 1, GroupID: 1, Bands: []Band{Band5G}, Security: Security{Mode: tc.mode, Key: tc.key}}}}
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
