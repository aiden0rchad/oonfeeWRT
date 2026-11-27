package deploy

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMonitorACLMatchesObservationScopeAndHasNoWriteGrant(t *testing.T) {
	var managed, monitor map[string]map[string]json.RawMessage
	if err := json.Unmarshal(ACL, &managed); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(MonitorACL, &monitor); err != nil {
		t.Fatal(err)
	}
	if len(monitor) != 1 {
		t.Fatalf("monitor ACL groups=%d, want exactly one", len(monitor))
	}
	monitorGroup, ok := monitor["oonfeewrt-monitor"]
	if !ok {
		t.Fatal("monitor ACL does not define oonfeewrt-monitor")
	}
	if _, ok := monitorGroup["write"]; ok {
		t.Fatal("monitor ACL grants a write section")
	}
	var managedRead, monitorRead any
	if err := json.Unmarshal(managed["oonfeewrt"]["read"], &managedRead); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(monitorGroup["read"], &monitorRead); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(monitorRead, managedRead) {
		t.Fatal("monitor ACL observation scope differs from the managed ACL")
	}
}

func TestProductionACLHasOnlyUsedWriteScope(t *testing.T) {
	var acl map[string]struct {
		Write struct {
			UBus map[string][]string `json:"ubus"`
			UCI  []string            `json:"uci"`
			File map[string][]string `json:"file"`
		} `json:"write"`
	}
	if err := json.Unmarshal(ACL, &acl); err != nil {
		t.Fatal(err)
	}
	w := acl["oonfeewrt"].Write
	for _, method := range []string{"rename", "order", "rollback"} {
		if slices.Contains(w.UBus["uci"], method) {
			t.Errorf("unused uci.%s remains granted", method)
		}
	}
	if _, ok := w.UBus["network"]; ok {
		t.Error("unused network.reload scope remains granted")
	}
	if slices.Contains(w.UCI, "system") {
		t.Error("unused system UCI write scope remains granted")
	}
	if slices.Contains(w.UBus["hostapd.*"], "del_client") {
		t.Error("client disconnection must not be granted")
	}
	if !slices.Contains(w.UBus["hostapd.*"], "rrm_nr_set") {
		t.Error("managed 802.11k neighbour updates require rrm_nr_set")
	}
	if len(w.File) != 0 {
		t.Errorf("unused write file commands remain granted: %v", w.File)
	}
}

func TestProductionACLGrantsReadOnlyUTCClockSources(t *testing.T) {
	var acl map[string]struct {
		Read struct {
			UBus map[string][]string `json:"ubus"`
		} `json:"read"`
		Write struct {
			UBus map[string][]string `json:"ubus"`
		} `json:"write"`
	}
	if err := json.Unmarshal(ACL, &acl); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"getLocaltime", "getUnixtime"} {
		if !slices.Contains(acl["oonfeewrt"].Read.UBus["luci"], method) {
			t.Errorf("read-only clock source luci.%s is not granted", method)
		}
		if slices.Contains(acl["oonfeewrt"].Write.UBus["luci"], method) {
			t.Errorf("clock source luci.%s was granted write access", method)
		}
	}
}

// Phase 35: the usteer read reaches a router only through the acknowledged
// controller-access refresh (router-change class (b)). The refresh payload is
// the adoption ACL plus exactly the two read-only usteer dumps; adoption and
// monitor-only devices never carry it, and nothing writes to usteer.
func TestRefreshACLAddsOnlyTheUsteerRead(t *testing.T) {
	type group struct {
		Description string                     `json:"description"`
		Read        map[string]json.RawMessage `json:"read"`
		Write       json.RawMessage            `json:"write"`
	}
	var base, refresh, monitor map[string]group
	for _, f := range []struct {
		raw []byte
		out *map[string]group
	}{{ACL, &base}, {RefreshACL, &refresh}, {MonitorACL, &monitor}} {
		if err := json.Unmarshal(f.raw, f.out); err != nil {
			t.Fatal(err)
		}
	}
	if len(refresh) != len(base) {
		t.Fatalf("refresh ACL groups = %d, adoption ACL groups = %d", len(refresh), len(base))
	}
	ubusOf := func(g group) map[string][]string {
		var u map[string][]string
		if err := json.Unmarshal(g.Read["ubus"], &u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	for name, b := range base {
		r, ok := refresh[name]
		if !ok {
			t.Fatalf("refresh ACL lacks group %s", name)
		}
		bu, ru := ubusOf(b), ubusOf(r)
		if bu["usteer"] != nil {
			t.Fatalf("%s: adoption ACL grants usteer; it must come only from the refresh", name)
		}
		want := []string(nil)
		if name == "oonfeewrt" {
			want = []string{"local_info", "remote_info"}
		}
		if !slices.Equal(ru["usteer"], want) {
			t.Fatalf("%s: refresh usteer read = %v, want %v", name, ru["usteer"], want)
		}
		if strings.Contains(string(r.Write), "usteer") {
			t.Fatalf("%s: refresh ACL writes to usteer", name)
		}
	}
	// Whole payloads: with the usteer grant and the descriptions removed, the
	// refresh ACL is the adoption ACL, so no other scope can ride along.
	var whole [2]map[string]map[string]any
	for i, raw := range [][]byte{ACL, RefreshACL} {
		if err := json.Unmarshal(raw, &whole[i]); err != nil {
			t.Fatal(err)
		}
		for _, g := range whole[i] {
			delete(g, "description")
			if read, ok := g["read"].(map[string]any); ok {
				if u, ok := read["ubus"].(map[string]any); ok {
					delete(u, "usteer")
				}
			}
		}
	}
	if !reflect.DeepEqual(whole[0], whole[1]) {
		t.Fatal("refresh ACL differs from the adoption ACL beyond the usteer read")
	}
	if strings.Contains(string(MonitorACL), "usteer") {
		t.Fatal("monitor ACL mentions usteer; monitor-only devices are excluded")
	}
}

// Phase 32: the temperature read. rpcd matches a file path against each
// ACL glob with fnmatch(pattern, path, FNM_NOESCAPE) (session.c:146), with no
// FNM_PATHNAME, so '*' and '?' cross '/'; from 25.12 it checks the
// symlink-resolved path too (file.c, commit e37ed9d). A thermal zone is a
// parentless class device, so its real directory is
// /sys/devices/virtual/thermal/thermal_zoneN on every board (drivers/base
// core.c); the collector asks for that path directly, so no symlink is
// followed on any release and the /sys/class/thermal alias is not granted.
// Sources: phase-32/refs/SOURCES.md. Every ACL, monitor-only included, must
// grant exactly the zone files the collector asks for and nothing else.
func TestThermalGrantIsExactlyTheCanonicalZoneFiles(t *testing.T) {
	const dir = "/sys/devices/virtual/thermal"
	want := map[string][]string{dir: {"list"}}
	for _, idx := range []string{"[0-9]", "[1-9][0-9]"} {
		for _, file := range []string{"temp", "type"} {
			want[dir+"/thermal_zone"+idx+"/"+file] = []string{"read"}
		}
	}
	granted := func(files map[string][]string, path, perm string) bool {
		for pattern, perms := range files {
			if slices.Contains(perms, perm) && rpcdMatch(pattern, path) {
				return true
			}
		}
		return false
	}
	for name, raw := range map[string][]byte{"adoption": ACL, "refresh": RefreshACL, "monitor": MonitorACL} {
		var acl map[string]struct {
			Read struct {
				File map[string][]string `json:"file"`
			} `json:"read"`
		}
		if err := json.Unmarshal(raw, &acl); err != nil {
			t.Fatal(err)
		}
		// rpcd grants a login the union of its groups, so every group's file
		// map counts (the adoption ACL also carries the probe group).
		files, got := map[string][]string{}, map[string][]string{}
		for _, group := range acl {
			for pattern, perms := range group.Read.File {
				files[pattern] = append(files[pattern], perms...)
				if strings.Contains(pattern, "thermal") {
					got[pattern] = append(got[pattern], perms...)
				}
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s ACL thermal grants = %v, want %v", name, got, want)
		}
		if !granted(files, dir, "list") {
			t.Errorf("%s ACL cannot list %s", name, dir)
		}
		for n := range 100 {
			for _, file := range []string{"temp", "type"} {
				path := fmt.Sprintf("%s/thermal_zone%d/%s", dir, n, file)
				if !granted(files, path, "read") {
					t.Errorf("%s ACL does not grant %s", name, path)
				}
			}
		}
		// Nothing else under the thermal class, through any glob in the file
		// (a '*' elsewhere included): not the /sys/class alias, no other zone
		// file, no zone the collector never asks for.
		for _, path := range []string{
			"/sys/class/thermal",
			"/sys/class/thermal/thermal_zone0/temp",
			"/sys/class/thermal/thermal_zone0/type",
			"/sys/devices/virtual/thermal/thermal_zone100/temp",
			"/sys/devices/virtual/thermal/thermal_zone01/temp",
			"/sys/class/thermal/thermal_zone0/device/temp",
			"/sys/class/thermal/thermal_zone0/subsystem/thermal_zone1/temp",
			"/sys/class/thermal/thermal_zone0/hwmon0/temp1_input",
			"/sys/class/thermal/thermal_zone0/trip_point_0_temp",
			"/sys/class/thermal/thermal_zone0/mode",
			"/sys/class/thermal/cooling_device0/cur_state",
			"/sys/devices/virtual/thermal/thermal_zone0/device/temp",
			"/sys/devices/virtual/thermal/thermal_zone0/emul_temp",
			"/sys/devices/virtual/thermal/cooling_device0/type",
			"/sys/devices/platform/soc/thermal/temp",
			"/sys/class/hwmon/hwmon0/temp1_input",
		} {
			for _, perm := range []string{"read", "write", "list", "exec"} {
				if granted(files, path, perm) {
					t.Errorf("%s ACL grants %s on %s", name, perm, path)
				}
			}
		}
		if granted(files, dir+"/thermal_zone0", "list") {
			t.Errorf("%s ACL lists more than %s", name, dir)
		}
		var whole map[string]map[string]json.RawMessage
		if err := json.Unmarshal(raw, &whole); err != nil {
			t.Fatal(err)
		}
		for _, group := range whole {
			if w, ok := group["write"]; ok && strings.Contains(string(w), "thermal") {
				t.Errorf("%s ACL grants a thermal write", name)
			}
		}
	}
}

// rpcdMatch is fnmatch(pattern, path, FNM_NOESCAPE) as musl implements it
// (src/regex/fnmatch.c, phase-32/refs/musl): no FNM_PATHNAME, so '*' and '?'
// match '/', and '[...]' is a bracket class with ranges and '!' or '^'.
func rpcdMatch(pattern, path string) bool {
	if pattern == "" {
		return path == ""
	}
	switch pattern[0] {
	case '*':
		for i := 0; i <= len(path); i++ {
			if rpcdMatch(pattern[1:], path[i:]) {
				return true
			}
		}
		return false
	case '?':
		return path != "" && rpcdMatch(pattern[1:], path[1:])
	case '[':
		end := strings.IndexByte(pattern[1:], ']')
		if end < 0 {
			return path != "" && path[0] == '[' && rpcdMatch(pattern[1:], path[1:])
		}
		class, rest := pattern[1:1+end], pattern[2+end:]
		if path == "" {
			return false
		}
		negate := class != "" && (class[0] == '!' || class[0] == '^')
		if negate {
			class = class[1:]
		}
		hit := false
		for i := 0; i < len(class); i++ {
			if i+2 < len(class) && class[i+1] == '-' {
				hit = hit || class[i] <= path[0] && path[0] <= class[i+2]
				i += 2
				continue
			}
			hit = hit || class[i] == path[0]
		}
		return hit != negate && rpcdMatch(rest, path[1:])
	}
	return path != "" && pattern[0] == path[0] && rpcdMatch(pattern[1:], path[1:])
}
