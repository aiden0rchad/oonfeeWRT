package radio

import (
	"slices"
	"strings"
)

// IsWDSStation reports whether iface is a WDS per-station netdev of an access
// point in the same list.
//
// An access point with `wds '1'` gets one `<ap>.sta<N>` netdev for each
// connected 4-address station, and iwinfo.devices lists it beside the access
// point. It is a peer of that access point, not a BSS and not a radio.
func IsWDSStation(ifaces []string, iface string) bool {
	parent := WDSStationParent(iface)
	return parent != "" && slices.Contains(ifaces, parent)
}

// WDSStationParent returns the AP interface a hostapd WDS per-station
// interface (`<ap>.sta<N>`) hangs off, or "" when the name is not one.
func WDSStationParent(iface string) string {
	i := strings.LastIndex(iface, ".sta")
	if i <= 0 || i+len(".sta") == len(iface) {
		return ""
	}
	for _, r := range iface[i+len(".sta"):] {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return iface[:i]
}
