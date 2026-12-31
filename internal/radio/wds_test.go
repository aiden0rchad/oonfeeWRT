package radio

import "testing"

func TestWDSStationParent(t *testing.T) {
	for iface, want := range map[string]string{
		"phy2-ap0.sta1":  "phy2-ap0",
		"wlan0.sta12":    "wlan0",
		"phy2-ap0":       "",
		"phy0-sta0":      "",
		"wlan0.sta":      "",
		"wlan0.sta1x":    "",
		".sta1":          "",
		"wlan0.10.sta2":  "wlan0.10",
		"wlan0.sta1.100": "",
	} {
		if got := WDSStationParent(iface); got != want {
			t.Errorf("WDSStationParent(%q) = %q, want %q", iface, got, want)
		}
	}
}

func TestIsWDSStationNeedsItsParentInTheList(t *testing.T) {
	if !IsWDSStation([]string{"wlan1", "wlan1.sta1"}, "wlan1.sta1") {
		t.Error("a per-station netdev beside its access point was not recognised")
	}
	if IsWDSStation([]string{"wlan0", "wlan1.sta1"}, "wlan1.sta1") {
		t.Error("a name alone was taken as proof")
	}
}
