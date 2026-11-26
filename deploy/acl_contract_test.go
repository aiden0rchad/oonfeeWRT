package deploy

import (
	"encoding/json"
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
