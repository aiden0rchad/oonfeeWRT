package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/reconcile"
	"github.com/aiden0rchad/oonfeewrt/internal/render"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

func boundApplyRequest(t testing.TB, d *Daemon, ctx context.Context,
	req api.ApplyRequest) api.ApplyRequest {
	t.Helper()
	preview, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatalf("preview before apply: %v", err)
	}
	req.PreviewToken = preview.PreviewToken
	return req
}

// The gateway applies last.
//
// The controller's traffic to every other device traverses it, so applying to
// the gateway first and breaking it would strand the rest of the queue
// mid-apply — rollback timers armed on devices nobody can now reach to confirm.
// IMPLEMENTATION §6 states the rule; this is the rule as code.
func TestApplyOrderPutsGatewaysLast(t *testing.T) {
	devs := []*store.Device{
		{ID: 1, Name: "gw", Role: "gateway"},
		{ID: 2, Name: "ap-a", Role: "ap"},
		{ID: 3, Name: "sw", Role: "switch"},
		{ID: 4, Name: "ap-b", Role: "ap"},
	}
	var got []string
	for _, d := range applyOrder(devs) {
		got = append(got, d.Name)
	}
	if got[len(got)-1] != "gw" {
		t.Errorf("order = %v; the gateway must be last", got)
	}
	// Stable within a role, so two previews of the same fleet compare cleanly.
	want := []string{"ap-a", "sw", "ap-b", "gw"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("order = %v, want %v", got, want)
			break
		}
	}
}

func TestApplyOrderWithSeveralGateways(t *testing.T) {
	devs := []*store.Device{
		{ID: 1, Name: "gw-a", Role: "gateway"},
		{ID: 2, Name: "ap", Role: "ap"},
		{ID: 3, Name: "gw-b", Role: "gateway"},
	}
	var got []string
	for _, d := range applyOrder(devs) {
		got = append(got, d.Name)
	}
	if got[0] != "ap" {
		t.Errorf("order = %v; every gateway goes after the APs", got)
	}
}

// A device with no capability record must be refused, not rendered with assumed
// capabilities: render gates options on what the probe found, and treating
// "unknown" as "everything works" sends a device options its hostapd rejects.
func TestDeviceWithoutCapabilitiesIsRefused(t *testing.T) {
	for _, caps := range []string{"", "{}"} {
		if _, err := deviceCaps(&store.Device{Name: "ap", CapsJSON: caps}); err == nil {
			t.Errorf("CapsJSON=%q was accepted; rendering against assumed "+
				"capabilities is how a device gets options it cannot take", caps)
		}
	}
	if _, err := deviceCaps(&store.Device{Name: "ap", CapsJSON: "{not json"}); err == nil {
		t.Error("an unreadable capability record was accepted")
	}
}

// A model-level mistake is reported once, not once per device.
func TestPreviewReportsSiteErrorsWithoutTouchingDevices(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "operator passphrase"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	// A WLAN that asks for a secured mode and has no passphrase — what a
	// half-finished settings screen leaves behind. The "unknown network"
	// case cannot be produced through the store at all: the foreign key
	// refuses it, so that arm of Site.Validate is defence in depth rather
	// than a reachable state.
	if _, err := d.Store.SQL().ExecContext(ctx,
		`INSERT INTO networks (id, name, vlan, cidr) VALUES (1,'lan',1,'192.168.1.1/24')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx,
		`INSERT INTO ap_groups (id, name) VALUES (1,'All')`); err != nil {
		t.Fatal(err)
	}
	w := &model.WLAN{SSID: "Home", NetworkID: 1, GroupID: 1,
		Bands:    []model.Band{model.Band2G},
		Security: model.Security{Mode: model.SecSAEMixed}, Enabled: true}
	if err := d.Store.SaveWLAN(ctx, w); err != nil {
		t.Fatal(err)
	}
	blob, err := d.Keys.SealCredential("aa:bb:cc:dd:ee:01", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	at := int64(1)
	// Port 1: nothing listens there, so if the preview tried to contact it the
	// test would take the dial timeout instead of returning immediately.
	if err := d.Store.UpsertDevice(ctx, &store.Device{
		MAC: "aa:bb:cc:dd:ee:01", Host: "127.0.0.1", Port: 1, Name: "ap",
		Scheme: "http", AdoptedAt: &at, CredEnc: blob, CapsJSON: `{"Class":"A"}`,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(res.SiteErrors) == 0 {
		t.Fatal("a secured WLAN with no passphrase produced no site error")
	}
	if len(res.Devices) != 0 {
		t.Errorf("devices were planned despite a site-level error: %+v; the same "+
			"error would then appear once per device", res.Devices)
	}
}

func TestPreviewReportsCorruptManagementModeWithoutTouchingDevice(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "corrupt management mode"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	at := int64(1)
	dev := &store.Device{
		MAC: "aa:bb:cc:dd:ee:21", Host: "127.0.0.1", Port: 1, Name: "uncertain-router",
		Role: "gateway", Functions: []string{"gateway"}, AdoptedAt: &at,
	}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, `PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx,
		`UPDATE devices SET management_mode='corrupt' WHERE id=?`, dev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, `PRAGMA ignore_check_constraints=OFF`); err != nil {
		t.Fatal(err)
	}

	res, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(res.Devices) != 1 || !strings.Contains(res.Devices[0].Error, "management mode is invalid") {
		t.Fatalf("preview did not surface corrupt mode: %+v", res.Devices)
	}
}

// An unreachable device becomes a row that says so, not a failure that hides
// the rest of the fleet.
func TestPreviewReportsAnUnreachableDeviceAsARow(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "operator passphrase"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	blob, err := d.Keys.SealCredential("aa:bb:cc:dd:ee:02", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	at := int64(1)
	if err := d.Store.UpsertDevice(ctx, &store.Device{
		MAC: "aa:bb:cc:dd:ee:02", Host: "127.0.0.1", Port: 1, Name: "gone",
		Scheme: "http", AdoptedAt: &at, CredEnc: blob, CapsJSON: `{"Class":"A"}`,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatalf("Preview returned an error instead of reporting the device: %v", err)
	}
	if len(res.Devices) != 1 {
		t.Fatalf("devices = %+v, want one row", res.Devices)
	}
	if res.Devices[0].Error == "" {
		t.Error("an unreachable device reported no error on its row")
	}
}

// A fleet preview does not contact a paused device: its row says it is
// paused, a fleet apply leaves it out, and only naming it by hand plans it.
func TestFleetPreviewAndApplyDoNotContactAPausedDevice(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "paused preview"), quietLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()

	var requests atomic.Int32
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "not a router", http.StatusInternalServerError)
	}))
	defer router.Close()
	blob, err := d.Keys.SealCredential("aa:bb:cc:dd:ee:31", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	at := int64(1)
	dev := &store.Device{
		MAC: "aa:bb:cc:dd:ee:31", Host: "127.0.0.1", Port: router.Listener.Addr().(*net.TCPAddr).Port,
		Name: "paused-ap", Scheme: "http", AdoptedAt: &at, CredEnc: blob, CapsJSON: `{"Class":"A"}`,
	}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Store.SetDevicePaused(ctx, dev.ID, &at); err != nil {
		t.Fatal(err)
	}

	preview, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(preview.Devices) != 1 || !preview.Devices[0].Paused || preview.Devices[0].Error != "" {
		t.Fatalf("preview rows = %+v, want one paused row without an error", preview.Devices)
	}
	res, err := d.ApplySite(ctx, api.ApplyRequest{PreviewToken: preview.PreviewToken})
	if err != nil {
		t.Fatalf("a fleet apply refused because a device is paused: %v", err)
	}
	if len(res.Devices) != 0 {
		t.Fatalf("a fleet apply wrote to a paused device: %+v", res.Devices)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the paused device was contacted %d time(s) by a fleet preview and apply", n)
	}

	// Named by hand, it is planned like any other device.
	selected, err := d.Preview(ctx, []int64{dev.ID})
	if err != nil {
		t.Fatalf("Preview including the paused device: %v", err)
	}
	if len(selected.Devices) != 1 || selected.Devices[0].Paused {
		t.Fatalf("selected preview rows = %+v, want the device planned", selected.Devices)
	}
	if requests.Load() == 0 {
		t.Fatal("a paused device the operator selected was not contacted")
	}
	if selected.PreviewToken == preview.PreviewToken {
		t.Fatal("the fleet preview's token also binds an apply that selects the paused device")
	}
}

// A fleet apply that is already running must not reach a device paused while
// its turn waits in the queue. The pause lands after preflight, so only the
// pre-connect fleet check can see it.
func TestQueuedFleetApplyDoesNotContactADevicePausedWhileItWaits(t *testing.T) {
	ctx := context.Background()
	firstAddr, secondAddr := startMock(t), startMock(t)
	var secondRequests atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: secondAddr})
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondRequests.Add(1)
		proxy.ServeHTTP(w, r)
	}))
	defer counted.Close()

	d := openDaemon(t)
	d.Config.ApplyDrain = applyengine.MinApplyBudget() + 5*time.Second
	first := seedAP(t, d, "02:00:00:00:15:01", "first-ap", firstAddr, capability.Present)
	second := seedAP(t, d, "02:00:00:00:15:02", "second-ap",
		strings.TrimPrefix(counted.URL, "http://"), capability.Present)
	for _, dev := range []*store.Device{first, second} {
		if err := d.Store.SetCapabilities(ctx, dev.ID,
			bindingCaps("Generic MAC80211"), string(capability.ClassA)); err != nil {
			t.Fatal(err)
		}
		bindingSetOption(t, d, dev.ID, "wireless", "default_radio0", "oonfeewrt", "1")
	}
	bindingSaveWLAN(t, d, []int64{first.ID, second.ID}, "OpenWrt", "hunter22", model.PMFDisabled)
	preview := bindingPreview(t, d)
	if len(preview.Devices) != 2 {
		t.Fatalf("preview rows = %+v, want two", preview.Devices)
	}
	for _, row := range preview.Devices {
		if row.Error != "" || row.Paused || len(row.Changes) == 0 {
			t.Fatalf("fixture did not give both devices pending changes: %+v", preview.Devices)
		}
	}
	before := bindingConfigFingerprint(t, d, second.ID)

	// Hold the second device's turn so the fleet apply waits on it.
	releaseSecond, err := d.deviceOps.acquire(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSecond()
	done := make(chan struct {
		res *api.ApplyResult
		err error
	}, 1)
	go func() {
		res, err := d.ApplySite(ctx, api.ApplyRequest{PreviewToken: preview.PreviewToken})
		done <- struct {
			res *api.ApplyResult
			err error
		}{res, err}
	}()
	waitForGateUsers(t, &d.deviceOps, second.ID, 2)

	pausedAt := time.Now().Unix()
	if _, err := d.Store.SetDevicePaused(ctx, second.ID, &pausedAt); err != nil {
		t.Fatal(err)
	}
	atPause := secondRequests.Load()
	releaseSecond()

	var got struct {
		res *api.ApplyResult
		err error
	}
	select {
	case got = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the fleet apply did not finish after the second device was released")
	}
	if got.err != nil || len(got.res.Devices) != 2 {
		t.Fatalf("fleet apply = %+v, %v; want a row for each device", got.res, got.err)
	}
	if row := got.res.Devices[0]; row.Outcome != string(applyengine.Applied) {
		t.Fatalf("first device = %+v, want applied (else the second was never reached)", row)
	}
	row := got.res.Devices[1]
	if row.Outcome != "error" || row.Changes != 0 || !strings.Contains(row.Reason, "stale") {
		t.Fatalf("paused device row = %+v, want a stale refusal with no changes", row)
	}
	if n := secondRequests.Load() - atPause; n != 0 {
		t.Fatalf("the device paused while its apply was queued got %d request(s)", n)
	}
	if after := bindingConfigFingerprint(t, d, second.ID); after != before {
		t.Fatal("the device paused while its apply was queued was written to")
	}
}

func TestPreviewBlocksCorruptGatewayFunctionsBeforeDeviceContact(t *testing.T) {
	dev := &store.Device{
		ID: 9, Name: "corrupt-gateway", Host: "127.0.0.1", Port: 1,
		Role: "gateway", Functions: []string{},
		FunctionError: "stored device functions are invalid",
	}
	p := (&Daemon{}).previewDevice(context.Background(), model.Site{}, dev)
	if p.Error == "" {
		t.Fatal("corrupt function set reached planning")
	}
	if p.Role != "gateway" || p.Functions == nil || len(p.Functions) != 0 {
		t.Fatalf("preview widened/relabeled corrupt row: role=%q functions=%v", p.Role, p.Functions)
	}
	if len(p.Changes) != 0 {
		t.Fatalf("corrupt function set produced changes: %+v", p.Changes)
	}
}

func TestMonitorOnlyDeviceIsExcludedFromPreviewAndRefusedByDirectApply(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, testConfig(t, "monitor-only-preview"), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	at := int64(1)
	dev := &store.Device{
		MAC: "02:00:00:00:21:20", Host: "127.0.0.1", Port: 1,
		Name: "observed-router", Role: "gateway", Functions: []string{"gateway"},
		ManagementMode: "monitor_only", AdoptedAt: &at, CapsJSON: `{"Class":"A"}`,
	}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}

	preview, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Devices) != 0 {
		t.Fatalf("monitor-only device entered site preview: %+v", preview.Devices)
	}
	if preview.PreviewToken == "" {
		t.Fatal("managed-fleet preview did not produce a token")
	}

	direct := d.previewDevice(ctx, model.Site{}, dev)
	if direct.Error == "" || !strings.Contains(direct.Error, "monitor-only") {
		t.Fatalf("direct preview did not fail closed: %+v", direct)
	}
	result, err := d.applyDeviceBound(ctx, model.Site{}, dev, false, "", "", "")
	if err == nil || result.Outcome != "error" || !strings.Contains(result.Reason, "monitor-only") {
		t.Fatalf("direct apply=(%+v,%v), want pre-write refusal", result, err)
	}
}

func TestApplyRechecksClientProvenanceAfterQueueBeforeWrite(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	addr := startMock(t)
	ap := seedAP(t, d, "02:00:00:00:23:41", "policy-ap", addr, capability.Present)
	if err := d.Store.SetCapabilities(ctx, ap.ID, bindingCaps("Generic MAC80211"),
		string(capability.ClassA)); err != nil {
		t.Fatal(err)
	}
	bindingSaveWLAN(t, d, []int64{ap.ID}, "scope-bound", "test-passphrase", model.PMFDisabled)
	at := int64(1)
	gateway := &store.Device{
		MAC: "02:00:00:00:23:42", Host: "192.0.2.1", Name: "managed-gateway",
		Role: "gateway", Functions: []string{"gateway"}, ManagementMode: "managed", AdoptedAt: &at,
	}
	if err := d.Store.UpsertDevice(ctx, gateway); err != nil {
		t.Fatal(err)
	}
	const clientMAC = "02:00:00:00:23:43"
	now := time.Now().Unix()
	if err := d.Store.UpsertClients(ctx, []store.SeenClient{{
		DeviceID: gateway.ID, MAC: clientMAC, Scope: store.ScopeLocal,
	}}, now); err != nil {
		t.Fatal(err)
	}
	blocked := true
	if _, err := d.Store.SaveClientPolicy(ctx, clientMAC, &blocked, nil, nil); err != nil {
		t.Fatal(err)
	}
	site, err := d.Store.Site(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := bindingConfigFingerprint(t, d, ap.ID)
	release, err := d.deviceOps.acquire(ctx, ap.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct {
		result api.DeviceApply
		err    error
	}, 1)
	go func() {
		result, err := d.applyDeviceBound(ctx, site, ap, false, "", "", "")
		done <- struct {
			result api.DeviceApply
			err    error
		}{result, err}
	}()
	waitForGateUsers(t, &d.deviceOps, ap.ID, 2)
	if err := d.Store.UpsertClients(ctx, []store.SeenClient{{
		DeviceID: gateway.ID, MAC: clientMAC, Scope: store.ScopeUpstream,
	}}, now+1); err != nil {
		t.Fatal(err)
	}
	release()
	select {
	case got := <-done:
		if got.err == nil || !strings.Contains(got.err.Error(), "no longer safely renderable") ||
			got.result.Outcome != "error" {
			t.Fatalf("apply after provenance change=(%+v,%v)", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queued apply did not finish")
	}
	if after := bindingConfigFingerprint(t, d, ap.ID); after != before {
		t.Fatal("provenance change was detected only after a router write")
	}
}

// A change to network or firewall config needs an explicit acknowledgment.
//
// Those configs carry the path the controller reaches the device through. The
// rollback still protects the change — that is what applying with one armed is
// for — but an operator should be told they are editing the road before driving
// down it, rather than learning from a device that stopped answering.
func TestTraversalDetection(t *testing.T) {
	wireless := &reconcile.DevicePlan{Plan: applyengine.Plan{Ops: []applyengine.Op{
		{Kind: applyengine.OpAdd, Config: "wireless", Section: "oowrt_wlan1_radio0"},
	}}}
	if touchesTraversal(wireless) {
		t.Error("a wireless-only change was flagged as touching the management path")
	}

	for _, config := range []string{"network", "firewall"} {
		p := &reconcile.DevicePlan{Plan: applyengine.Plan{Ops: []applyengine.Op{
			{Kind: applyengine.OpAdd, Config: "wireless", Section: "oowrt_wlan1_radio0"},
			{Kind: applyengine.OpAdd, Config: config, Section: "oowrt_bv45"},
		}}}
		if !touchesTraversal(p) {
			t.Errorf("a change to %s was not flagged; it carries the path the "+
				"controller reaches the device through", config)
		}
	}

	// dhcp is not traversal: losing a lease server does not cut a controller
	// that reaches the device by its static address.
	dhcp := &reconcile.DevicePlan{Plan: applyengine.Plan{Ops: []applyengine.Op{
		{Kind: applyengine.OpAdd, Config: "dhcp", Section: "oowrt_dhcp_iot"},
	}}}
	if touchesTraversal(dhcp) {
		t.Error("a dhcp-only change was flagged; the controller reaches devices " +
			"by address, not by lease")
	}
}

func TestConvergedApplyRepairsOwnedLedger(t *testing.T) {
	ctx := context.Background()
	addr := startMock(t)
	d := openDaemon(t)
	dev := seedAP(t, d, "02:00:00:00:0c:01", "ap-one", addr, capability.Present)

	caps := capability.NewRegistry()
	caps.Class = capability.ClassA
	caps.Radios = []capability.Radio{{
		Device: "wlan1", Phy: "phy1", Frequency: 2437,
		Hardware: "Generic MAC80211",
	}}
	if err := d.Store.SetCapabilities(ctx, dev.ID, caps, string(capability.ClassA)); err != nil {
		t.Fatal(err)
	}
	network := &model.Network{
		Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Zone: "lan", Enabled: true,
	}
	if err := d.Store.SaveNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	group := &model.APGroup{Name: "all", DeviceIDs: []int64{dev.ID}}
	if err := d.Store.SaveGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	wlan := &model.WLAN{
		SSID: "owned-ledger-test", NetworkID: network.ID, GroupID: group.ID,
		Bands: []model.Band{model.Band2G}, Security: model.Security{
			Mode: model.SecPSK2, Key: "test-passphrase",
		}, Enabled: true,
	}
	if err := d.Store.SaveWLAN(ctx, wlan); err != nil {
		t.Fatal(err)
	}
	site, err := d.Store.Site(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Put the desired section on the mock once, bypassing daemon.applyDevice's
	// runtime health gate. The second call below is the path under test: the
	// device is already converged, but its durable ownership ledger is missing.
	c, err := d.Connect(ctx, dev)
	if err != nil {
		t.Fatal(err)
	}
	r := reconcile.New(d.Store)
	plan, err := r.PlanDevice(ctx, c, site,
		model.Device{ID: dev.ID, Name: dev.Name, Role: model.RoleAP}, caps)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	if plan.Empty() || plan.Blocked() {
		c.Close()
		t.Fatalf("fixture did not produce an applicable plan: empty=%v blocked=%v",
			plan.Empty(), plan.Blocked())
	}
	if _, err := r.Apply(ctx, c, dev.ID, plan, nil); err != nil {
		c.Close()
		t.Fatal(err)
	}
	c.Close()
	if _, err := d.Store.SQL().ExecContext(ctx,
		`DELETE FROM owned_sections WHERE device_id=?`, dev.ID); err != nil {
		t.Fatal(err)
	}

	dev, err = d.Store.DeviceByID(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := d.applyDevice(ctx, site, dev, false)
	if got.Outcome != string(applyengine.Applied) || got.Changes != 0 {
		t.Fatalf("converged apply = %+v, want applied with zero device changes", got)
	}
	owned, err := d.Store.OwnedSections(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(owned) == 0 {
		t.Fatal("converged apply left the ownership ledger empty; un-adopt would not clean up the controller's section")
	}
}

// A single-device apply that writes to the radios withdraws the device's radio
// evidence before its quiesce ends: the next poll re-reads the radios, and
// until it does neither the band nor the per-radio split may read as current.
// The first cycle after the apply checks it, from inside its connect. The
// apply is held inside its write step (the mock holds uci.apply), where it
// certainly holds the device: no cycle may run there, and a pause and resume
// happen there. After the hold is released, its first step past the quiesce
// (the apply barrier's end) is held until the first cycle has checked, so a
// withdrawal moved past the release cannot slip in before that check. Paused
// and resumed, the replacement poller must also wait for the release (Park
// itself drops the evidence, so there the check is that it polls only after).
func TestApplyWithChangesWithdrawsRadioEvidence(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "held poller"
		if paused {
			name = "paused and resumed during the apply"
		}
		t.Run(name, func(t *testing.T) { applyWithdrawsBeforeRelease(t, paused) })
	}
}

// seedRadioApply stores one AP with a 2.4 GHz radio in a group that carries one
// WLAN, so an apply to it writes to its radios, and returns the device and site.
func seedRadioApply(t *testing.T, d *Daemon, addr string) (*store.Device, model.Site) {
	t.Helper()
	ctx := context.Background()
	d.Config.ApplyDrain = applyengine.MinApplyBudget() + 5*time.Second
	dev := seedAP(t, d, "02:00:00:00:0c:02", "ap-two", addr, capability.Present)
	caps := capability.NewRegistry()
	caps.Class = capability.ClassA
	caps.Radios = []capability.Radio{{Device: "wlan1", Phy: "phy1", Frequency: 2437, Hardware: "Generic MAC80211"}}
	if err := d.Store.SetCapabilities(ctx, dev.ID, caps, string(capability.ClassA)); err != nil {
		t.Fatal(err)
	}
	network := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Zone: "lan", Enabled: true}
	if err := d.Store.SaveNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	group := &model.APGroup{Name: "all", DeviceIDs: []int64{dev.ID}}
	if err := d.Store.SaveGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	if err := d.Store.SaveWLAN(ctx, &model.WLAN{
		SSID: "withdraw-test", NetworkID: network.ID, GroupID: group.ID,
		Bands:    []model.Band{model.Band2G},
		Security: model.Security{Mode: model.SecPSK2, Key: "test-passphrase"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	site, err := d.Store.Site(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dev, err = d.Store.DeviceByID(ctx, dev.ID); err != nil {
		t.Fatal(err)
	}
	return dev, site
}

// holdMockCall makes the mock hold every call to object.method until the
// returned release runs (also run at cleanup). held reports whether one such
// call is being held now, and waitHeld waits until one is.
func holdMockCall(t *testing.T, addr, object, method string) (held func() bool, waitHeld func(string), release func()) {
	t.Helper()
	ctx := context.Background()
	admin := ubus.New(ubus.Options{Host: addr})
	t.Cleanup(func() { admin.Close() })
	if err := admin.Login(ctx, "root", "good"); err != nil {
		t.Fatal(err)
	}
	if err := admin.Call(ctx, "__test", "hold", map[string]string{"object": object, "method": method}, nil); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			if err := admin.Call(ctx, "__test", "release_hold", nil, nil); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(release)
	held = func() bool {
		t.Helper()
		var state struct {
			Waiting []string `json:"waiting"`
		}
		if err := admin.Call(ctx, "__test", "held", nil, &state); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(state.Waiting, object+"."+method)
	}
	waitHeld = func(failure string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !held() {
			if time.Now().After(deadline) {
				t.Fatal(failure)
			}
			time.Sleep(time.Millisecond)
		}
	}
	return held, waitHeld, release
}

func applyWithdrawsBeforeRelease(t *testing.T, pause bool) {
	ctx := context.Background()
	addr := startMock(t)
	d := openDaemon(t)
	dev, site := seedRadioApply(t, d, addr)
	mac := "02:00:00:ab:0c:01"
	d.sink().Observe(ctx, radioEvidenceSnapshot(dev, mac, time.Now()))
	requireRadioEvidence(t, d, dev, mac, true, "before the apply")

	// The first cycle's connect records what it found and fails, so no poll
	// of the mock replaces the evidence under test.
	type firstCycle struct{ split, band, quiesced bool }
	first := make(chan firstCycle, 1)
	fleet := collector.New(d.sink(), collector.Options{Log: quietLogger()})
	hooked := d.target(dev)
	hooked.Connect = func(context.Context) (*ubus.Client, error) {
		v, _ := d.liveVitals(dev.ID)
		set, _ := d.liveStations(dev.ID)
		band := false
		for _, st := range set[mac] {
			band = band || (st.Band != "" && time.Now().Before(st.BandUntil))
		}
		select {
		case first <- firstCycle{split: v.RadioClients != nil, band: band, quiesced: fleet.Quiesced(dev.ID)}:
		default:
		}
		return nil, errors.New("the check is all this cycle is for")
	}
	// Not started until the apply holds the device: nothing polls before it.
	fleet.Add(hooked)
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()
	pollCtx, stopPolling := context.WithCancel(ctx)
	defer func() { stopPolling(); fleet.Stop() }()

	// The apply is held inside its own write step (uci.apply), where it
	// certainly holds the device: the pause and resume, and the start of
	// polling, all happen there.
	_, waitApplyHeld, releaseApply := holdMockCall(t, addr, "uci", "apply")
	applied := make(chan api.DeviceApply, 1)
	go func() { applied <- d.applyDevice(ctx, site, dev, false) }()
	waitApplyHeld("the apply never reached its write step")
	if !fleet.Quiesced(dev.ID) {
		t.Fatal("the apply reached its write step without quiescing the device")
	}
	if pause {
		d.Park(dev.ID)
		fleet.Add(hooked)
	}
	fleet.Start(pollCtx)
	select {
	case <-first:
		t.Fatal("a cycle ran while the apply was inside its write step")
	case <-time.After(300 * time.Millisecond): // several focused intervals
	}
	// The apply's last step after its quiesce ends (the barrier's end) waits
	// until the first cycle has checked, so nothing the apply does after the
	// release can land before that check.
	d.applies.mu.Lock()
	barrierHeld := true
	defer func() {
		if barrierHeld {
			d.applies.mu.Unlock()
		}
	}()
	releaseApply()

	select {
	case got := <-first:
		if got.quiesced {
			t.Fatal("the first cycle ran while the apply still held the device")
		}
		if got.split || got.band {
			t.Fatalf("the first cycle after the apply saw radio evidence still current: split=%v band=%v", got.split, got.band)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the device was never polled after the apply")
	}
	barrierHeld = false
	d.applies.mu.Unlock()
	got := <-applied
	if got.Outcome != string(applyengine.Applied) || got.Changes == 0 {
		t.Fatalf("fixture apply = %+v, want applied with device changes", got)
	}
}

// A poll already in flight when an apply begins races its completion: the
// apply waits for that poll before it writes, so the poll's pre-apply radio
// evidence lands first and the apply's withdrawal ends it, rather than the
// stale poll finishing after the apply and republishing it as current.
//
// The first cycle is held inside its connect, which runs under the cycle
// lock Quiesce waits on, and when let go it publishes a successful poll read
// before the apply. The apply is held at its write step (uci.apply).
func TestPollInFlightWhenAnApplyBeginsCannotOutliveItsWithdrawal(t *testing.T) {
	ctx := context.Background()
	addr := startMock(t)
	d := openDaemon(t)
	dev, site := seedRadioApply(t, d, addr)
	mac := "02:00:00:ab:0c:01"

	entered := make(chan struct{})
	letGo := make(chan struct{})
	type laterCycle struct{ split, band, quiesced bool }
	later := make(chan laterCycle, 1)
	var cycles atomic.Int32
	var fleet *collector.Collector
	// The first cycle's failed snapshot stands in for a successful poll that
	// read the radios before the apply; later cycles reach the real sink.
	staleOnce := sync.Once{}
	fleet = collector.New(collector.SinkFunc(func(ctx context.Context, s collector.Snapshot) {
		replaced := false
		staleOnce.Do(func() {
			d.sink().Observe(ctx, radioEvidenceSnapshot(dev, mac, time.Now()))
			replaced = true
		})
		if !replaced {
			d.sink().Observe(ctx, s)
		}
	}), collector.Options{Log: quietLogger()})
	hooked := d.target(dev)
	hooked.Connect = func(context.Context) (*ubus.Client, error) {
		if cycles.Add(1) == 1 {
			close(entered)
			<-letGo
			return nil, errors.New("held first cycle")
		}
		v, _ := d.liveVitals(dev.ID)
		set, _ := d.liveStations(dev.ID)
		band := false
		for _, st := range set[mac] {
			band = band || (st.Band != "" && time.Now().Before(st.BandUntil))
		}
		select {
		case later <- laterCycle{split: v.RadioClients != nil, band: band, quiesced: fleet.Quiesced(dev.ID)}:
		default:
		}
		return nil, errors.New("the check is all this cycle is for")
	}
	fleet.Add(hooked)
	d.mu.Lock()
	d.collector = fleet
	d.mu.Unlock()
	pollCtx, stopPolling := context.WithCancel(ctx)
	defer func() { stopPolling(); fleet.Stop() }()
	letGoOnce := sync.OnceFunc(func() { close(letGo) })
	defer letGoOnce()
	fleet.Start(pollCtx)
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first cycle never started")
	}

	heldWrite, waitApplyHeld, releaseApply := holdMockCall(t, addr, "uci", "apply")
	applied := make(chan api.DeviceApply, 1)
	go func() { applied <- d.applyDevice(ctx, site, dev, false) }()
	deadline := time.Now().Add(30 * time.Second)
	for !fleet.Quiesced(dev.ID) {
		if time.Now().After(deadline) {
			t.Fatal("the apply never asked to quiesce the device")
		}
		time.Sleep(time.Millisecond)
	}
	// Long enough for an apply that did not wait to plan and reach its write.
	time.Sleep(time.Second)
	if heldWrite() {
		t.Fatal("the apply reached its write step while a poll was still in flight")
	}
	select {
	case got := <-applied:
		t.Fatalf("the apply finished while a poll was in flight: %+v", got)
	default:
	}
	letGoOnce()
	waitApplyHeld("the apply never reached its write step once the poll finished")
	// The in-flight poll published before the apply wrote anything.
	requireRadioEvidence(t, d, dev, mac, true, "at the apply's write step")
	releaseApply()
	got := <-applied
	if got.Outcome != string(applyengine.Applied) || got.Changes == 0 {
		t.Fatalf("fixture apply = %+v, want applied with device changes", got)
	}
	requireRadioEvidence(t, d, dev, mac, false, "when the apply returned")
	select {
	case c := <-later:
		if c.quiesced || c.split || c.band {
			t.Fatalf("first cycle after the apply: %+v, want unquiesced with the evidence withdrawn", c)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the device was never polled after the apply")
	}
}

// The health gate must verify a removal, not just an addition.
//
// It confirmed only that the SSIDs it WROTE had appeared, so an apply that
// deleted a WLAN passed on "the lan interface is up" and the controller
// recorded the network as gone. STATUS §0 is fourteen hours of exactly that: a
// device beaconing an SSID that was in no config anywhere, while uci, the
// hostapd conf, iwinfo, ubus and `iw dev info` all agreed it was not.
func TestStillOnCatchesAnSSIDThatDidNotStop(t *testing.T) {
	onAir := map[string]bool{"kept": true, "removed-but-still-up": true}

	if got := stillOn(onAir, map[string]bool{"removed-but-still-up": true}); len(got) != 1 {
		t.Errorf("an SSID the change removed is still on the air and was not "+
			"reported: %v", got)
	}
	// One that genuinely stopped is not reported.
	if got := stillOn(onAir, map[string]bool{"actually-gone": true}); len(got) != 0 {
		t.Errorf("reported an SSID that is not being broadcast: %v", got)
	}
	// And the two halves read the same snapshot, so a change that both adds and
	// removes is judged on one view of the air.
	if got := missingFrom(onAir, map[string]bool{"kept": true}); len(got) != 0 {
		t.Errorf("an SSID that IS on the air was reported missing: %v", got)
	}
}

// The gate must REJECT a removal the device did not honour, end to end.
//
// The unit test above covers stillOn in isolation, which would still pass if
// healthCheck never called it — the trap that has produced six empty tests this
// week. This builds a real plan with a delete op and runs the returned gate
// against a device that is still broadcasting the SSID.
func TestHealthCheckRejectsAnSSIDThatSurvivedItsDeletion(t *testing.T) {
	ctx := context.Background()
	addr := startMock(t)
	c := ubus.New(ubus.Options{Host: addr})
	if err := c.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer c.Close()

	// What the mock is actually broadcasting, so the test cannot drift from it.
	onAir := readSSIDs(ctx, c)
	var victim string
	for s := range onAir {
		victim = s
		break
	}
	if victim == "" {
		t.Skip("the mock is broadcasting nothing to remove")
	}

	// A plan that DELETES the section carrying it, and writes nothing.
	plan := &reconcile.DevicePlan{
		Existing: render.NewExisting(map[string]map[string]map[string]string{
			"wireless": {"default_radio0": {".type": "wifi-iface", "ssid": victim}},
		}),
		Plan: applyengine.Plan{Ops: []applyengine.Op{
			{Kind: applyengine.OpDelete, Config: "wireless", Section: "default_radio0"},
		}},
	}

	err := healthCheck(plan)(ctx, c)
	if err == nil {
		t.Fatalf("the gate passed a change that removed %q while the device is "+
			"still broadcasting it — the controller would record it as gone",
			victim)
	}
	if !strings.Contains(err.Error(), "this change removed") {
		t.Errorf("the failure does not say what is wrong: %v", err)
	}
	// And it must not overstate what it checked: this reads hostapd, not the
	// air, and §0 is fourteen hours of those two disagreeing.
	if !strings.Contains(err.Error(), "not the air") {
		t.Errorf("the failure claims more than it verified: %v", err)
	}
}

// A RENAME makes the same claim as a delete: after this applies, the old name
// is not on the air.
//
// Checking only delete ops left a renamed WLAN able to go on broadcasting its
// old SSID while the controller recorded the new one — §0's failure with an
// extra step, and the harder one to notice because the new SSID does appear.
func TestHealthCheckVerifiesARenamedSSIDStopped(t *testing.T) {
	ctx := context.Background()
	addr := startMock(t)
	c := ubus.New(ubus.Options{Host: addr})
	if err := c.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer c.Close()

	onAir := readSSIDs(ctx, c)
	var old string
	for s := range onAir {
		old = s
		break
	}
	if old == "" {
		t.Skip("the mock is broadcasting nothing to rename")
	}

	// Rename the section's SSID rather than deleting the section. The new name
	// is not on the air either, but the gate must fail on the OLD one still
	// being there — that is the half a delete-only check missed.
	plan := &reconcile.DevicePlan{
		Existing: render.NewExisting(map[string]map[string]map[string]string{
			"wireless": {"default_radio0": {".type": "wifi-iface", "ssid": old}},
		}),
		Plan: applyengine.Plan{Ops: []applyengine.Op{{
			Kind: applyengine.OpSet, Config: "wireless", Section: "default_radio0",
			Values: map[string]string{"ssid": "renamed-to-this"},
		}}},
	}

	err := healthCheck(plan)(ctx, c)
	if err == nil {
		t.Fatalf("the gate passed a rename while %q is still being broadcast", old)
	}
	if !strings.Contains(err.Error(), "this change removed") {
		t.Errorf("the failure blames the wrong thing: %v", err)
	}
}

// A station joins an SSID and never broadcasts it. Turning an access point into
// an uplink of its own network must still prove the old BSS is gone, and
// removing an uplink must not wait for an SSID another access point publishes.
func TestHealthCheckDoesNotCountAnUplinkAsBroadcasting(t *testing.T) {
	ctx := context.Background()
	c := ubus.New(ubus.Options{Host: startMock(t)})
	if err := c.Login(ctx, "root", "good"); err != nil {
		t.Fatalf("login: %v", err)
	}
	defer c.Close()
	var onAir string
	for ssid := range readSSIDs(ctx, c) {
		onAir = ssid
		break
	}
	if onAir == "" {
		t.Fatal("the mock is broadcasting nothing")
	}
	existing := func(mode string) render.Existing {
		return render.NewExisting(map[string]map[string]map[string]string{
			"wireless": {"gone": {".type": "wifi-iface", "mode": mode, "ssid": onAir}}})
	}
	remove := applyengine.Plan{Ops: []applyengine.Op{
		{Kind: applyengine.OpDelete, Config: "wireless", Section: "gone"}}}

	if err := healthCheck(&reconcile.DevicePlan{Existing: existing("sta"), Plan: remove})(ctx, c); err != nil {
		t.Errorf("removing an uplink waited for an SSID it never broadcast: %v", err)
	}
	toUplink := &reconcile.DevicePlan{Existing: existing("ap"), Plan: remove,
		Doc: render.Doc{Sections: []render.Section{{Config: "wireless", Name: "oowrt_up1_radio0",
			Values: map[string]string{"mode": "sta", "ssid": onAir}}}}}
	if err := healthCheck(toUplink)(ctx, c); err == nil || !strings.Contains(err.Error(), "this change removed") {
		t.Errorf("a lingering access point passed because the new uplink names its SSID: %v", err)
	}
}

func TestFleetApplyStopsAfterAppliedDeviceOwnershipLedgerFailure(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	d.Config.ApplyDrain = applyengine.MinApplyBudget() + 5*time.Second
	first := seedAP(t, d, "02:00:00:00:0d:01", "ap-one", startMock(t), capability.Present)
	second := seedAP(t, d, "02:00:00:00:0d:02", "ap-two", startMock(t), capability.Present)

	caps := capability.NewRegistry()
	caps.Class = capability.ClassA
	caps.Radios = []capability.Radio{{
		Device: "wlan1", Phy: "phy1", Frequency: 2437,
		Hardware: "Generic MAC80211",
	}}
	for _, dev := range []*store.Device{first, second} {
		if err := d.Store.SetCapabilities(ctx, dev.ID, caps, string(capability.ClassA)); err != nil {
			t.Fatal(err)
		}
		// Keep the mock's runtime OpenWrt SSID for the health check, but remove
		// its foreign UCI section so the controller can create its own section
		// with that SSID without an ownership conflict.
		c, err := d.Connect(ctx, dev)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Call(ctx, "uci", "delete", map[string]any{
			"config": "wireless", "section": "default_radio0",
		}, nil); err != nil {
			c.Close()
			t.Fatal(err)
		}
		if err := c.Call(ctx, "uci", "commit", map[string]any{"config": "wireless"}, nil); err != nil {
			c.Close()
			t.Fatal(err)
		}
		c.Close()
	}

	network := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Enabled: true}
	if err := d.Store.SaveNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	group := &model.APGroup{Name: "all", DeviceIDs: []int64{first.ID, second.ID}}
	if err := d.Store.SaveGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	wlan := &model.WLAN{
		SSID: "OpenWrt", NetworkID: network.ID, GroupID: group.ID,
		Bands: []model.Band{model.Band2G}, Security: model.Security{
			Mode: model.SecPSK2, Key: "test-passphrase",
		}, Enabled: true,
	}
	if err := d.Store.SaveWLAN(ctx, wlan); err != nil {
		t.Fatal(err)
	}

	preview, err := d.Preview(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Devices) != 2 || len(preview.Devices[0].Changes) == 0 ||
		len(preview.Devices[1].Changes) == 0 {
		t.Fatalf("fixture preview = %+v", preview.Devices)
	}
	if _, err := d.Store.SQL().ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER reject_first_ownership
		BEFORE INSERT ON owned_sections WHEN NEW.device_id = %d BEGIN
			SELECT RAISE(ABORT, 'synthetic fleet ownership ledger failure');
		END`, first.ID)); err != nil {
		t.Fatal(err)
	}

	result, err := d.ApplySite(ctx, api.ApplyRequest{PreviewToken: preview.PreviewToken})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Devices) != 1 || !result.Aborted || result.AbortedAfter != first.Name {
		t.Fatalf("fleet result = %+v", result)
	}
	got := result.Devices[0]
	if got.DeviceID != first.ID || got.Outcome != "error" || got.Changes == 0 ||
		!strings.Contains(got.Reason, "device outcome was applied") ||
		!strings.Contains(got.Reason, "ownership recording failed") ||
		!strings.Contains(got.Reason, "synthetic fleet ownership ledger failure") {
		t.Fatalf("first device result = %+v", got)
	}

	ownedOnDevice := func(dev *store.Device) int {
		t.Helper()
		c, err := d.Connect(ctx, dev)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var out struct {
			Values map[string]map[string]any `json:"values"`
		}
		if err := c.Call(ctx, "uci", "get", map[string]any{"config": "wireless"}, &out); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, values := range out.Values {
			if fmt.Sprint(values[render.OwnershipTag]) == "1" {
				n++
			}
		}
		return n
	}
	if n := ownedOnDevice(first); n == 0 {
		t.Fatal("the first router was not configured before its ownership ledger failed")
	}
	if n := ownedOnDevice(second); n != 0 {
		t.Fatalf("later router has %d controller sections; fleet apply did not abort", n)
	}
	if owned, err := d.Store.OwnedSections(ctx, first.ID); err != nil || len(owned) != 0 {
		t.Fatalf("failed ledger contains %+v, err=%v", owned, err)
	}

	events, err := d.Store.DeviceEvents(ctx, first.ID, "config.apply", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Severity != "error" ||
		!strings.Contains(string(fmt.Appendf(nil, "%s", events[0].Detail)),
			"synthetic fleet ownership ledger failure") {
		t.Fatalf("first-device audit = %+v", events)
	}
	secondEvents, err := d.Store.DeviceEvents(ctx, second.ID, "config.apply", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(secondEvents) != 0 {
		t.Fatalf("later device was applied/audited after abort: %+v", secondEvents)
	}
}
