package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
)

type radioFleetStub struct {
	*stubFleet
	states   map[int64][]radio.LiveState
	statuses map[int64]radio.CollectionStatus
}

func (f *radioFleetStub) RadioStatus(deviceID int64) (radio.CollectionStatus, bool) {
	status, ok := f.statuses[deviceID]
	return status, ok
}

func (f *radioFleetStub) Radios(deviceID int64) ([]radio.LiveState, bool) {
	rows, ok := f.states[deviceID]
	return rows, ok
}

type radioScannerStub struct {
	deviceID int64
	radioKey string
	calls    int
}

func (s *radioScannerStub) ScanRadio(_ context.Context, deviceID int64, key string) (model.RadioScan, []model.RadioScanBSS, error) {
	s.deviceID, s.radioKey, s.calls = deviceID, key, s.calls+1
	finished := int64(20)
	return model.RadioScan{ID: 9, Radio: model.RadioKey{DeviceID: deviceID, Section: key},
			StartedAt: 10, FinishedAt: &finished, Status: model.RadioScanCompleted},
		[]model.RadioScanBSS{{ScanID: 9, BSSID: "00:11:22:33:44:55", MHz: 5180, Channel: 36}}, nil
}

func TestRadiosPreserveUnknownDFSAndUseStableKeys(t *testing.T) {
	h := newHarness(t)
	h.setup()
	device := h.seedDevice("radio-ap", true, nil)
	caps := capability.NewRegistry()
	caps.Set(capability.FeatRadioScan, capability.Present)
	if err := h.db.SetCapabilities(context.Background(), device.ID, caps, "A"); err != nil {
		t.Fatal(err)
	}
	no, yes := false, true
	mhz, channel := 5180, 36
	const observedAt = int64(1_787_100_000_000)
	h.srv.Now = func() time.Time { return time.UnixMilli(observedAt + 60_000) }
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: observedAt, LastPollAt: observedAt, LastPollOK: true,
		}}, states: map[int64][]radio.LiveState{
			device.ID: {{InventoryRadio: radio.InventoryRadio{Key: "radio0", Band: "5g",
				CurrentMHz: &mhz, CurrentChannel: &channel, Interfaces: []radio.Interface{{Name: "phy0-ap0", Mode: "ap"}}},
				InventoryObservedAt: observedAt, FrequenciesObservedAt: observedAt,
				FrequenciesKnown: true, Frequencies: []radio.Frequency{
					{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no, Active: &yes, Flags: []string{}},
					{Band: "5g", Channel: 44, MHz: 5220, Restricted: &no, Flags: []string{}},
					{Band: "5g", Channel: 52, MHz: 5260, Restricted: &yes, Flags: []string{"NO-IR"}},
				}},
			}}}

	scan := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"}, StartedAt: observedAt - 1_000}
	if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
		t.Fatal(err)
	}
	signal := -45
	if err := h.db.FinishRadioScan(context.Background(), scan.ID, model.RadioScanCompleted, observedAt, nil,
		[]model.RadioScanBSS{{BSSID: "00:11:22:33:44:55", MHz: 5180, Channel: 36, Signal: &signal}}); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("radios: %d %s", w.Code, w.Body.String())
	}
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Devices) != 1 || len(response.Devices[0].Radios) != 1 {
		t.Fatalf("response = %+v", response)
	}
	got := response.Devices[0].Radios[0]
	if got.Key != "radio0" || got.Channels[0].State != "in-use" ||
		got.Channels[1].State != "enabled" || got.Channels[2].State != "restricted" {
		t.Fatalf("channel plan = %+v", got)
	}
	for _, row := range got.Channels {
		if row.DFS != nil || row.Excluded != nil {
			t.Fatalf("unknown DFS/exclusion became a verdict: %+v", row)
		}
	}
	if got.Suggested == nil || got.Suggested.Channel != 44 || got.ScanCapability != "present" {
		t.Fatalf("suggestion/capability = %+v", got)
	}
	if response.GeneratedAt == got.InventoryObservedAt || got.Stale || len(response.Gaps) != 0 {
		t.Fatalf("generation/source freshness collapsed: response=%+v radio=%+v", response, got)
	}
}

func TestCurrentChannelDoesNotEraseUnknownAvailability(t *testing.T) {
	mhz := 5745
	got := viewChannel(radio.Frequency{Band: "5g", Channel: 149, MHz: mhz}, &mhz)
	if got.State != "in-use" || !got.InUse || got.Availability != "unknown" || got.Restricted != nil {
		t.Fatalf("current unknown channel collapsed availability: %+v", got)
	}
}

func TestRadiosSerializeUnconfiguredInterfacesAsAnEmptyArray(t *testing.T) {
	h := newHarness(t)
	h.setup()
	device := h.seedDevice("disabled-radio-ap", true, nil)
	const observedAt = int64(1_787_100_000_000)
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {ObservedAt: observedAt, LastPollOK: true}},
		states: map[int64][]radio.LiveState{device.ID: {{
			InventoryRadio:      radio.InventoryRadio{Key: "radio0", Interfaces: nil},
			InventoryObservedAt: observedAt,
		}}}}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("radios: %d %s", w.Code, w.Body.String())
	}
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if got := response.Devices[0].Radios[0].Interfaces; got == nil || len(got) != 0 {
		t.Fatalf("interfaces = %#v, want non-nil empty array", got)
	}
	if !strings.Contains(w.Body.String(), `"interfaces":[]`) {
		t.Fatalf("response flattened empty interfaces to null: %s", w.Body.String())
	}
}

func TestRadiosDoNotTurnAnOldScanIntoACurrentSuggestion(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Now = func() time.Time { return now }
	h.setup()
	device := h.seedDevice("old-scan-ap", true, nil)
	no := false
	observedAt := now.Add(-25 * time.Hour).UnixMilli()
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: now.UnixMilli(), LastPollAt: now.UnixMilli(), LastPollOK: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {{
			InventoryRadio:      radio.InventoryRadio{Key: "radio0", Band: "5g"},
			InventoryObservedAt: now.UnixMilli(), FrequenciesObservedAt: now.UnixMilli(),
			FrequenciesKnown: true, Frequencies: []radio.Frequency{
				{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
			},
		}}}}
	scan := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"},
		StartedAt: observedAt - 1_000}
	if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
		t.Fatal(err)
	}
	signal := -50
	if err := h.db.FinishRadioScan(context.Background(), scan.ID, model.RadioScanCompleted,
		observedAt, nil, []model.RadioScanBSS{{BSSID: "00:11:22:33:44:55",
			MHz: 5180, Channel: 36, Signal: &signal}}); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || response.Devices[0].Radios[0].Suggested != nil || len(response.Gaps) == 0 {
		t.Fatalf("old scan rendered as current suggestion: status=%d response=%+v", w.Code, response)
	}
}

func TestRadiosRollUpTheStoredScanAsADatedSnapshot(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Now = func() time.Time { return now }
	h.setup()
	device := h.seedDevice("analysed-ap", true, nil)
	no, yes := false, true
	observedAt := now.Add(-25 * time.Hour).UnixMilli()
	frequencies := []radio.Frequency{
		{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
		{Band: "5g", Channel: 40, MHz: 5200, Restricted: &no},
		{Band: "5g", Channel: 52, MHz: 5260, Restricted: &yes},
	}
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: now.UnixMilli(), LastPollAt: now.UnixMilli(), LastPollOK: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {
			{InventoryRadio: radio.InventoryRadio{Key: "radio0", Band: "5g"},
				InventoryObservedAt: now.UnixMilli(), FrequenciesObservedAt: now.UnixMilli(),
				FrequenciesKnown: true, Frequencies: frequencies},
			{InventoryRadio: radio.InventoryRadio{Key: "radio1", Band: "5g"},
				InventoryObservedAt: now.UnixMilli(), FrequenciesObservedAt: now.UnixMilli(),
				FrequenciesKnown: true, Frequencies: frequencies},
		}}}
	completed := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"}, StartedAt: observedAt - 1_000}
	failed := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio1"}, StartedAt: observedAt - 1_000}
	for _, scan := range []*model.RadioScan{completed, failed} {
		if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
			t.Fatal(err)
		}
	}
	signal, width := -50, 80
	if err := h.db.FinishRadioScan(context.Background(), completed.ID, model.RadioScanCompleted, observedAt, nil,
		[]model.RadioScanBSS{{BSSID: "00:11:22:33:44:55", MHz: 5200, Channel: 40, Signal: &signal, Width: &width}}); err != nil {
		t.Fatal(err)
	}
	if err := h.db.FinishRadioScan(context.Background(), failed.ID, model.RadioScanFailed, observedAt, nil, nil); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("radios: %d %s", w.Code, w.Body.String())
	}
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	analysed, unscanned := response.Devices[0].Radios[0], response.Devices[0].Radios[1]
	// A day-old scan gives no suggestion, but its roll-up is still shown, dated.
	if analysed.Suggested != nil || analysed.Analysis == nil ||
		analysed.Analysis.ObservedAt != observedAt || analysed.Analysis.ScanID != completed.ID {
		t.Fatalf("analysis = %+v suggested = %+v", analysed.Analysis, analysed.Suggested)
	}
	rows := analysed.Analysis.Channels
	if len(rows) != 3 || rows[0].Congestion == nil || rows[1].Congestion == nil || rows[2].Congestion != nil ||
		*rows[0].Congestion != 50 || rows[1].Networks != 1 {
		t.Fatalf("roll-up = %+v", rows)
	}
	if got := analysed.LatestObservations; len(got) != 1 || got[0].FromMHz != 5170 || got[0].ToMHz != 5250 || !got[0].WidthKnown {
		t.Fatalf("observation span = %+v", got)
	}
	if unscanned.LatestScan == nil || unscanned.Analysis != nil {
		t.Fatalf("a failed scan produced a roll-up: %+v", unscanned)
	}
}

// Only a completed scan with a finish time is analysed or scored: a running
// one, and a completed record that lost its finish time, give neither, even
// when they are fresh enough that a suggestion would otherwise be made.
func TestRadiosAnalyseOnlyAFinishedCompletedScan(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Now = func() time.Time { return now }
	h.setup()
	device := h.seedDevice("unfinished-ap", true, nil)
	no := false
	frequencies := []radio.Frequency{{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no}}
	live := func(key string) radio.LiveState {
		return radio.LiveState{InventoryRadio: radio.InventoryRadio{Key: key, Band: "5g"},
			InventoryObservedAt: now.UnixMilli(), FrequenciesObservedAt: now.UnixMilli(),
			FrequenciesKnown: true, Frequencies: frequencies}
	}
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: now.UnixMilli(), LastPollAt: now.UnixMilli(), LastPollOK: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {live("radio0"), live("radio1")}}}
	started := now.Add(-time.Minute).UnixMilli()
	running := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"}, StartedAt: started}
	unfinished := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio1"}, StartedAt: started}
	for _, scan := range []*model.RadioScan{running, unfinished} {
		if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
			t.Fatal(err)
		}
	}
	signal := -50
	if err := h.db.FinishRadioScan(context.Background(), unfinished.ID, model.RadioScanCompleted, started+9_000, nil,
		[]model.RadioScanBSS{{BSSID: "00:11:22:33:44:55", MHz: 5180, Channel: 36, Signal: &signal}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.SQL().ExecContext(context.Background(),
		`UPDATE radio_scans SET finished_at=NULL WHERE id=?`, unfinished.ID); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("radios: %d %s", w.Code, w.Body.String())
	}
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	for _, view := range response.Devices[0].Radios {
		if view.LatestScan == nil || view.Analysis != nil || view.Suggested != nil {
			t.Fatalf("%s: scan %+v gave analysis %+v suggested %+v", view.Key, view.LatestScan, view.Analysis, view.Suggested)
		}
	}
}

// A PHY can list frequencies of several bands. The suggestion and the roll-up
// use the same channels of the radio's band (configured, or that of its
// current frequency), so the suggested channel is always the roll-up's least
// congested one, never a channel the strip omits. With no band to go by, a
// mixed list gives no suggestion.
func TestRadiosSuggestTheRollUpsLeastCongestedChannelInTheRadiosBand(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Now = func() time.Time { return now }
	h.setup()
	device := h.seedDevice("mixed-band-ap", true, nil)
	no := false
	current := 5180
	live := func(inventory radio.InventoryRadio) radio.LiveState {
		return radio.LiveState{InventoryRadio: inventory,
			InventoryObservedAt: now.UnixMilli(), FrequenciesObservedAt: now.UnixMilli(), FrequenciesKnown: true,
			Frequencies: []radio.Frequency{
				{Band: "2g", Channel: 1, MHz: 2412, Restricted: &no},
				{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
				{Band: "5g", Channel: 40, MHz: 5200, Restricted: &no},
				{Band: "5g", Channel: 44, MHz: 5220, Restricted: &no},
			}}
	}
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: now.UnixMilli(), LastPollAt: now.UnixMilli(), LastPollOK: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {
			live(radio.InventoryRadio{Key: "radio0", Band: "5g"}),
			live(radio.InventoryRadio{Key: "radio1", CurrentMHz: &current}),
			live(radio.InventoryRadio{Key: "radio2"}),
		}}}
	strong, weak, width := -50, -60, 20
	for _, key := range []string{"radio0", "radio1", "radio2"} {
		scan := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: key}, StartedAt: now.UnixMilli() - 20_000}
		if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
			t.Fatal(err)
		}
		if err := h.db.FinishRadioScan(context.Background(), scan.ID, model.RadioScanCompleted, now.UnixMilli(), nil, []model.RadioScanBSS{
			{BSSID: "00:11:22:33:44:01", MHz: 5180, Channel: 36, Signal: &strong, Width: &width},
			{BSSID: "00:11:22:33:44:02", MHz: 5220, Channel: 44, Signal: &weak, Width: &width},
		}); err != nil {
			t.Fatal(err)
		}
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
		t.Fatalf("radios: %d %v %s", w.Code, err, w.Body.String())
	}
	for _, view := range response.Devices[0].Radios[:2] {
		if view.Analysis == nil || view.Suggested == nil {
			t.Fatalf("%s: analysis %+v suggested %+v", view.Key, view.Analysis, view.Suggested)
		}
		var least *radio.ChannelRollup
		for i, row := range view.Analysis.Channels {
			if row.Band != "5g" {
				t.Fatalf("%s: roll-up lists channel %d of band %s on a 5 GHz radio", view.Key, row.Channel, row.Band)
			}
			if row.Congestion != nil && (least == nil || *row.Congestion < *least.Congestion) {
				least = &view.Analysis.Channels[i]
			}
		}
		if least == nil || view.Suggested.MHz != least.MHz || view.Suggested.Score != 100-*least.Congestion {
			t.Fatalf("%s: suggested %+v, least congested row %+v", view.Key, view.Suggested, least)
		}
		if view.Suggested.MHz != 5200 {
			t.Fatalf("%s: suggested %d MHz, want channel 40 (5200 MHz), the one channel no network overlaps", view.Key, view.Suggested.MHz)
		}
	}
	unresolved := response.Devices[0].Radios[2]
	if unresolved.Suggested != nil || unresolved.Analysis == nil {
		t.Fatalf("a radio of unknown band with a mixed list: suggested %+v analysis %+v", unresolved.Suggested, unresolved.Analysis)
	}
}

func TestRadiosRetainFreshScanButDoNotSuggestAfterFailedRadioRefresh(t *testing.T) {
	h := newHarness(t)
	now := time.Unix(1_800_000_000, 0)
	h.srv.Now = func() time.Time { return now }
	h.setup()
	device := h.seedDevice("stale-suggestion-ap", true, nil)
	no := false
	observedAt := now.UnixMilli()
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: observedAt - 60_000, LastPollAt: observedAt,
			LastPollOK: true, ConsecutiveFailures: 0, LastSourceAttemptAt: observedAt,
			LastSourceAttemptOK: false, Stale: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {{
			InventoryRadio:      radio.InventoryRadio{Key: "radio0", Band: "5g"},
			InventoryObservedAt: observedAt - 60_000, FrequenciesObservedAt: observedAt,
			FrequenciesKnown: true, Frequencies: []radio.Frequency{
				{Band: "5g", Channel: 36, MHz: 5180, Restricted: &no},
			},
		}}}}
	scan := &model.RadioScan{Radio: model.RadioKey{DeviceID: device.ID, Section: "radio0"},
		StartedAt: observedAt - 120_000}
	if err := h.db.CreateRadioScan(context.Background(), scan); err != nil {
		t.Fatal(err)
	}
	signal := -50
	if err := h.db.FinishRadioScan(context.Background(), scan.ID, model.RadioScanCompleted,
		observedAt-60_000, nil, []model.RadioScanBSS{{BSSID: "00:11:22:33:44:55",
			MHz: 5180, Channel: 36, Signal: &signal}}); err != nil {
		t.Fatal(err)
	}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	got := response.Devices[0].Radios[0]
	if w.Code != http.StatusOK || got.LatestScan == nil || got.Suggested != nil || len(response.Gaps) == 0 {
		t.Fatalf("stale radio state qualified a suggestion: status=%d response=%+v", w.Code, response)
	}
}

func TestRadiosRetainOfflineLastKnownStateButLabelItStale(t *testing.T) {
	h := newHarness(t)
	h.setup()
	device := h.seedDevice("offline-ap", true, nil)
	observedAt := int64(1_700_000_000_000)
	h.srv.Fleet = &radioFleetStub{stubFleet: h.fleet,
		statuses: map[int64]radio.CollectionStatus{device.ID: {
			ObservedAt: observedAt, LastPollAt: observedAt + 60_000,
			LastPollOK: false, ConsecutiveFailures: 1, Stale: true,
		}}, states: map[int64][]radio.LiveState{device.ID: {{
			InventoryRadio:      radio.InventoryRadio{Key: "radio0", Band: "5g"},
			InventoryObservedAt: observedAt,
		}}}}

	w := h.do(http.MethodGet, "/api/v1/radios", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("radios: %d %s", w.Code, w.Body.String())
	}
	var response radiosResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Devices) != 1 || len(response.Devices[0].Radios) != 1 ||
		!response.Devices[0].Radios[0].Stale || response.Devices[0].Status == nil ||
		response.Devices[0].Status.LastPollOK || len(response.Gaps) == 0 ||
		response.GeneratedAt == observedAt {
		t.Fatalf("offline state claimed fresh: %+v", response)
	}
}

func TestRadioScanRequiresCSRFAndDisruptionAcknowledgement(t *testing.T) {
	h := newHarness(t)
	h.setup()
	device := h.seedDevice("scan-ap", true, nil)
	scanner := &radioScannerStub{}
	h.srv.RadioScan = scanner
	path := fmt.Sprintf("/api/v1/devices/%d/radios/radio0/scan", device.ID)

	csrf := h.csrf
	h.csrf = ""
	w := h.do(http.MethodPost, path, map[string]bool{"acknowledge_disruption": true})
	if w.Code != http.StatusForbidden || scanner.calls != 0 {
		t.Fatalf("missing CSRF: status=%d calls=%d", w.Code, scanner.calls)
	}
	h.csrf = csrf
	w = h.do(http.MethodPost, path, map[string]bool{"acknowledge_disruption": false})
	if w.Code != http.StatusBadRequest || scanner.calls != 0 {
		t.Fatalf("missing acknowledgement: status=%d calls=%d", w.Code, scanner.calls)
	}
	w = h.do(http.MethodPost, path, map[string]bool{"acknowledge_disruption": true})
	if w.Code != http.StatusOK || scanner.calls != 1 || scanner.deviceID != device.ID || scanner.radioKey != "radio0" {
		t.Fatalf("acknowledged scan: status=%d calls=%d target=%d/%s body=%s",
			w.Code, scanner.calls, scanner.deviceID, scanner.radioKey, w.Body.String())
	}
}
