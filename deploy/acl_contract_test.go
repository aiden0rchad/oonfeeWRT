package deploy

import (
	"encoding/json"
	"fmt"
	"os"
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
// (src/regex/fnmatch.c, phase-33/refs/musl): no FNM_PATHNAME, so '*' and '?'
// match '/', and '[...]' is a bracket class with ranges, '!' or '^', a
// leading ']' taken literally, and the POSIX classes ([:alpha:] and the rest,
// fnmatch.c:136-152). A '[' with no closing ']' is a literal '['.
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
		if hit, rest, ok := rpcdBracket(pattern, path); ok {
			return hit && rpcdMatch(rest, path[1:])
		}
	}
	return path != "" && pattern[0] == path[0] && rpcdMatch(pattern[1:], path[1:])
}

// rpcdBracket matches path's first byte against the class pattern opens
// with. ok is false when the class is not closed.
func rpcdBracket(pattern, path string) (hit bool, rest string, ok bool) {
	i := 1
	negate := i < len(pattern) && (pattern[i] == '!' || pattern[i] == '^')
	if negate {
		i++
	}
	start := i
	var c byte
	if path != "" {
		c = path[0]
	}
	for ; i < len(pattern); i++ {
		if pattern[i] == ']' && i > start {
			return path != "" && hit != negate, pattern[i+1:], true
		}
		if pattern[i] == '[' && i+1 < len(pattern) && strings.IndexByte(":.=", pattern[i+1]) >= 0 {
			// [:class:], and [.x.] or [=x=], which musl skips (they match
			// nothing); without their terminator the bracket is unclosed.
			z := pattern[i+1]
			end := strings.Index(pattern[i+2:], string(z)+"]")
			if end < 0 {
				return false, "", false
			}
			if z == ':' {
				hit = hit || posixClass(pattern[i+2:i+2+end], c)
			}
			i += end + 3
			continue
		}
		if i+2 < len(pattern) && pattern[i+1] == '-' && pattern[i+2] != ']' {
			hit = hit || pattern[i] <= c && c <= pattern[i+2]
			i += 2
			continue
		}
		hit = hit || pattern[i] == c
	}
	return false, "", false
}

// posixClass is iswctype for the C locale classes musl's fnmatch accepts; an
// unknown class name matches nothing.
func posixClass(name string, c byte) bool {
	switch name {
	case "alnum":
		return posixClass("alpha", c) || posixClass("digit", c)
	case "alpha":
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
	case "blank":
		return c == ' ' || c == '\t'
	case "cntrl":
		return c < 0x20 || c == 0x7f
	case "digit":
		return '0' <= c && c <= '9'
	case "graph":
		return 0x20 < c && c < 0x7f
	case "lower":
		return 'a' <= c && c <= 'z'
	case "print":
		return 0x20 <= c && c < 0x7f
	case "punct":
		return posixClass("graph", c) && !posixClass("alnum", c)
	case "space":
		return c == ' ' || '\t' <= c && c <= '\r'
	case "upper":
		return 'A' <= c && c <= 'Z'
	case "xdigit":
		return posixClass("digit", c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
	}
	return false
}

// The matcher itself: a broken one would let every check above pass.
func TestRPCDMatchFollowsMuslFnmatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"/usr/bin/wg show interfaces", "/usr/bin/wg show interfaces", true},
		{"/usr/bin/wg *", "/usr/bin/wg show all dump", true}, // '*' crosses spaces and '/'
		{"/usr/bin/w?", "/usr/bin/wg", true},
		{"/sbin/ip -[46] addr show", "/sbin/ip -6 addr show", true},
		{"/sbin/ip -[46] addr show", "/sbin/ip -5 addr show", false},
		{"/usr/bin/[[:alpha:]]g show all dump", "/usr/bin/wg show all dump", true},
		{"/usr/bin/w[[:alpha:]] show all dump", "/usr/bin/w1 show all dump", false},
		{"/usr/bin/wg show all [[:lower:]]ump", "/usr/bin/wg show all dump", true},
		{"/usr/bin/wg show all[[:space:]]dump", "/usr/bin/wg show all dump", true},
		{"/usr/bin/[!x]g", "/usr/bin/wg", true},
		{"/usr/bin/[^w]g", "/usr/bin/wg", false},
		{"/usr/bin/[]w]g", "/usr/bin/wg", true}, // a leading ']' is literal
		{"/usr/bin/[a-z]g", "/usr/bin/wg", true},
		{"/usr/bin/[wg", "/usr/bin/[wg", true}, // unclosed: literal '['
		{"/usr/bin/[wg", "/usr/bin/wg", false},
	} {
		if got := rpcdMatch(tc.pattern, tc.path); got != tc.want {
			t.Errorf("rpcdMatch(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

// Phases 33, 34 and 41: the WireGuard reads. rpcd's file.exec (file.c 24.10
// :815-846, 25.12+ :1055-1086) first allows any argument list when the bare
// executable path is granted, and otherwise joins the path and each argument
// with single spaces and matches that line with the same fnmatch as file
// paths (session.c:146), where '*' crosses spaces. So only exact,
// wildcard-free lines are safe. OpenWrt's wireguard-tools installs wg at
// /usr/bin/wg on 23.05 to main (Makefile lines 55-57). `interfaces`,
// `latest-handshakes`, `transfer`, `endpoints`, `allowed-ips` and
// `public-key` print interface names, public keys, timestamps, byte counts,
// endpoint addresses and allowed-IP prefixes only (`public-key` prints each
// interface's own public key through maybe_key(device->public_key), the
// same at v1.0.20210914 and v1.0.20260223, src_show.c:295-298); `dump`,
// `showconf`, `private-key`, `preshared-keys` and the bare `show` can print
// private or preshared keys (src_show.c). Sources: phase-33/refs/SOURCES.md,
// phase-34/refs/SOURCES.md and phase-41/refs/SOURCES.md. Every controller
// ACL grants exactly these six lines and no other wg command line through
// any pattern; the separately installed helper's ACL grants no exec at all.
func TestWireGuardGrantIsExactlyTheSixPublicShowCommands(t *testing.T) {
	want := []string{
		"/usr/bin/wg show all allowed-ips",
		"/usr/bin/wg show all endpoints",
		"/usr/bin/wg show all latest-handshakes",
		"/usr/bin/wg show all public-key",
		"/usr/bin/wg show all transfer",
		"/usr/bin/wg show interfaces",
	}
	// Every wg command line shape worth refusing: each subcommand, with each
	// target and each show parameter, at every path a wg binary could be at.
	var lines []string
	for _, bin := range []string{"/usr/bin/wg", "/usr/sbin/wg", "/bin/wg", "/sbin/wg", "/usr/bin/wg-quick"} {
		lines = append(lines, bin)
		for _, sub := range []string{"show", "showconf", "set", "setconf", "addconf", "syncconf", "genkey", "genpsk", "pubkey", "help"} {
			lines = append(lines, bin+" "+sub)
			for _, target := range []string{"all", "interfaces", "wg0", "wg0 peer x remove", "wg0 /tmp/conf"} {
				lines = append(lines, bin+" "+sub+" "+target)
				for _, param := range []string{"public-key", "private-key", "listen-port", "fwmark", "peers",
					"preshared-keys", "endpoints", "allowed-ips", "latest-handshakes", "transfer",
					"persistent-keepalive", "dump", "transfer extra", "latest-handshakes dump"} {
					lines = append(lines, bin+" "+sub+" "+target+" "+param)
				}
			}
		}
	}
	execPatterns := func(raw []byte) map[string]bool {
		var acl map[string]map[string]json.RawMessage
		if err := json.Unmarshal(raw, &acl); err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		// rpcd grants the union of a login's groups, read and write alike.
		for _, group := range acl {
			for key, rawSection := range group {
				if key == "description" {
					continue
				}
				var section struct {
					File map[string][]string `json:"file"`
				}
				if err := json.Unmarshal(rawSection, &section); err != nil {
					t.Fatal(err)
				}
				for pattern, perms := range section.File {
					// rpcd matches the permission with the same fnmatch
					// (session.c:146), so "*" or "ex*" grant exec too.
					for _, perm := range perms {
						if rpcdMatch(perm, "exec") {
							out[pattern] = true
						}
					}
				}
			}
		}
		return out
	}
	helper, err := os.ReadFile("openwrt-agent/files/oonfeewrt-agent.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := execPatterns(helper); len(got) != 0 {
		t.Errorf("helper ACL grants exec: %v", got)
	}
	for name, raw := range map[string][]byte{"adoption": ACL, "refresh": RefreshACL, "monitor": MonitorACL} {
		patterns := execPatterns(raw)
		var granted []string
		for _, line := range lines {
			for pattern := range patterns {
				if rpcdMatch(pattern, line) {
					granted = append(granted, line+" (by "+pattern+")")
				}
			}
		}
		slices.Sort(granted)
		wantGranted := make([]string, len(want))
		for i, line := range want {
			wantGranted[i] = line + " (by " + line + ")"
		}
		if !slices.Equal(granted, wantGranted) {
			t.Errorf("%s ACL wg command lines granted = %q, want exactly %q", name, granted, wantGranted)
		}
		for pattern := range patterns {
			if strings.Contains(pattern, "wg") && !slices.Contains(want, pattern) {
				t.Errorf("%s ACL has another wg exec pattern %q", name, pattern)
			}
		}
	}
}

// Every controller ACL is exactly the reviewed one of Phase 40 (commit
// e3075e0, kept under testdata/acl-e3075e0) plus Phase 41's one wg line, as
// exec in the controller group's read section: per group and access level,
// every ubus, uci and file entry and its permissions. A grant moved to
// another group or level, widened, removed, or added for anything else fails
// here, however the matcher above reads its pattern.
func TestACLsAreTheReviewedBaselinePlusTheOwnKeyLine(t *testing.T) {
	wg := []string{"/usr/bin/wg show all public-key"}
	for _, tc := range []struct {
		file, group string
		raw         []byte
	}{
		{"oonfeewrt.json", "oonfeewrt", ACL},
		{"oonfeewrt-refresh.json", "oonfeewrt", RefreshACL},
		{"oonfeewrt-monitor.json", "oonfeewrt-monitor", MonitorACL},
	} {
		baseRaw, err := os.ReadFile("testdata/acl-e3075e0/" + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		var want, got map[string]map[string]any
		if err := json.Unmarshal(baseRaw, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(tc.raw, &got); err != nil {
			t.Fatal(err)
		}
		files := want[tc.group]["read"].(map[string]any)["file"].(map[string]any)
		for _, line := range wg {
			if _, dup := files[line]; dup {
				t.Fatalf("%s: the baseline already has %q", tc.file, line)
			}
			files[line] = []any{"exec"}
		}
		if !reflect.DeepEqual(got, want) {
			for group := range mergeKeys(got, want) {
				for level := range mergeKeys(got[group], want[group]) {
					if !reflect.DeepEqual(got[group][level], want[group][level]) {
						t.Errorf("%s: group %q %q = %v, want the reviewed baseline plus the wg line: %v",
							tc.file, group, level, got[group][level], want[group][level])
					}
				}
			}
		}
	}
}

func mergeKeys[V any](a, b map[string]V) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}
