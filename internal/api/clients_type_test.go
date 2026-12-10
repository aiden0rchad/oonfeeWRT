package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/clienttype"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func TestClientsInferredTypeFiltersBeforePagingAndKeepsUnknownUnknown(t *testing.T) {
	h := newHarness(t)
	h.setup()
	now := time.Now()
	h.srv.Now = func() time.Time { return now }
	const (
		sonos      = "94:9f:3e:6a:9b:48" // Sonos, Inc. prefix, no name: a vendor guess
		homepod    = "10:9a:dd:89:d2:e4" // Apple prefix (not in the table), named
		iphone     = "e6:ee:e7:61:5e:f3" // randomised, named
		randomised = "96:9f:3e:6a:9b:48" // the Sonos bytes with the locally administered bit
		conflict   = "b4:e6:2d:3e:80:65" // Espressif prefix, a name that says TV
	)
	seen := []store.SeenClient{
		{MAC: sonos, Scope: store.ScopeLocal},
		{MAC: homepod, Name: "Kitchen-HomePod", Scope: store.ScopeLocal},
		{MAC: iphone, Name: "Robins-iPhone", Scope: store.ScopeLocal},
		{MAC: randomised, Scope: store.ScopeLocal},
		{MAC: conflict, Name: "Kitchen-TV", Scope: store.ScopeLocal},
	}
	if err := h.db.UpsertClients(context.Background(), seen, now.Unix()); err != nil {
		t.Fatal(err)
	}

	type page struct {
		Clients []clientView `json:"clients"`
		Total   int          `json:"total"`
		Facets  struct {
			Type []store.Facet `json:"type"`
		} `json:"facets"`
	}
	get := func(query string) page {
		t.Helper()
		w := h.do(http.MethodGet, "/api/v1/clients?presence=&scope="+query, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("clients %s: %d %s", query, w.Code, w.Body.String())
		}
		var p page
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	all := get("")
	got := map[string]clienttype.Guess{}
	for _, c := range all.Clients {
		got[c.MAC] = c.InferredType
	}
	for mac, want := range map[string]struct {
		kind     clienttype.Kind
		evidence clienttype.Evidence
		reason   string
	}{
		sonos:      {clienttype.Speaker, clienttype.OUIVendor, ""},
		homepod:    {clienttype.Speaker, clienttype.HostnameRule, ""},
		iphone:     {clienttype.Phone, clienttype.HostnameRule, ""},
		randomised: {clienttype.Unknown, clienttype.NoEvidence, clienttype.UnknownLocallyAdministered},
		conflict:   {clienttype.Unknown, clienttype.NoEvidence, clienttype.UnknownConflict},
	} {
		g := got[mac]
		if g.Kind != want.kind || g.Evidence != want.evidence || g.UnknownReason != want.reason {
			t.Errorf("%s inferred_type = %+v, want %s/%s/%s", mac, g, want.kind, want.evidence, want.reason)
		}
	}
	if got[randomised].Vendor != "" {
		t.Errorf("a randomised MAC was given a vendor: %+v", got[randomised])
	}

	facets := map[string]int{}
	for _, f := range all.Facets.Type {
		facets[f.Value] = f.Count
	}
	if facets["speaker"] != 2 || facets["phone"] != 1 || facets["unknown"] != 2 || len(facets) != 3 {
		t.Errorf("type facets = %v", facets)
	}

	// Filtered in SQL with the same answers the rows carry, before paging.
	speakers := get("&type=speaker&limit=1")
	if speakers.Total != 2 || len(speakers.Clients) != 1 || speakers.Clients[0].InferredType.Kind != clienttype.Speaker {
		t.Fatalf("speaker filter = %+v", speakers)
	}
	unknown := get("&type=unknown")
	macs := []string{}
	for _, c := range unknown.Clients {
		macs = append(macs, c.MAC)
	}
	sort.Strings(macs)
	if unknown.Total != 2 || !slices.Equal(macs, []string{randomised, conflict}) {
		t.Fatalf("unknown filter = %v (total %d)", macs, unknown.Total)
	}

	if w := h.do(http.MethodGet, "/api/v1/clients?type=fridge", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown type value: %d %s", w.Code, w.Body.String())
	}
}
