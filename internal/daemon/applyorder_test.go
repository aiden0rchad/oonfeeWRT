package daemon

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func stoppingFleet(t *testing.T, stopOnApply bool) (*Daemon, *store.Device, *store.Device) {
	t.Helper()
	d := openDaemon(t)
	d.Config.ApplyDrain = applyengine.MinApplyBudget() + 5*time.Second
	firstAddr := tapRouter(t, startMock(t), nil, func(body []byte) {
		if stopOnApply && bytes.Contains(body, []byte(`"apply"`)) {
			d.applies.close()
		}
	})
	first := seedAP(t, d, "02:00:00:00:12:01", "first-ap", firstAddr, capability.Present)
	second := seedAP(t, d, "02:00:00:00:12:02", "second-ap", startMock(t), capability.Present)
	for _, dev := range []*store.Device{first, second} {
		if err := d.Store.SetCapabilities(context.Background(), dev.ID,
			bindingCaps("Generic MAC80211"), string(capability.ClassA)); err != nil {
			t.Fatal(err)
		}
		bindingSetOption(t, d, dev.ID, "wireless", "default_radio0", "oonfeewrt", "1")
	}
	bindingSaveWLAN(t, d, []int64{first.ID, second.ID}, "OpenWrt", "test-passphrase", model.PMFDisabled)
	return d, first, second
}

func TestAStoppingControllerEndsTheRunBetweenDevices(t *testing.T) {
	d, first, second := stoppingFleet(t, true)
	req := boundApplyRequest(t, d, context.Background(), api.ApplyRequest{})
	before := bindingConfigFingerprint(t, d, second.ID)
	res, err := d.ApplySite(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Aborted || len(res.Devices) != 2 || res.Devices[0].DeviceID != first.ID ||
		res.Devices[0].Outcome != "applied" || res.Devices[1].Changes != 0 ||
		!strings.Contains(res.Devices[1].Reason, "controller is stopping") {
		t.Fatalf("a stopping controller went on: %+v", res)
	}
	if len(res.Remaining) != 1 || res.Remaining[0].DeviceID != second.ID {
		t.Fatalf("remaining = %+v, want the second device", res.Remaining)
	}
	if after := bindingConfigFingerprint(t, d, second.ID); after != before {
		t.Fatal("the second device was written after the controller began to stop")
	}
}

func TestShutdownRefusalIncludesTheUnstartedCurrentDevice(t *testing.T) {
	d, first, second := stoppingFleet(t, false)
	req := boundApplyRequest(t, d, context.Background(), api.ApplyRequest{})
	d.applies.close()
	res, err := d.ApplySite(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Aborted || len(res.Remaining) != 2 ||
		res.Remaining[0].DeviceID != first.ID || res.Remaining[1].DeviceID != second.ID {
		t.Fatalf("remaining = %+v, want both unstarted devices", res)
	}
}

func TestShutdownWhileWaitingForDeviceGateDoesNotWrite(t *testing.T) {
	d, first, _ := stoppingFleet(t, false)
	req := boundApplyRequest(t, d, context.Background(), api.ApplyRequest{})
	before := bindingConfigFingerprint(t, d, first.ID)
	release, err := d.deviceOps.acquire(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	done := make(chan struct{})
	var res *api.ApplyResult
	var applyErr error
	go func() {
		res, applyErr = d.ApplySite(context.Background(), req)
		close(done)
	}()
	waitForGateUsers(t, &d.deviceOps, first.ID, 2)
	d.applies.close()
	release()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("apply did not finish after releasing its gate")
	}
	if applyErr != nil {
		t.Fatal(applyErr)
	}
	if len(res.Devices) != 1 || res.Devices[0].Changes != 0 ||
		!strings.Contains(res.Devices[0].Reason, "controller is stopping") || len(res.Remaining) != 2 {
		t.Fatalf("queued device was not refused cleanly: %+v", res)
	}
	if bindingConfigFingerprint(t, d, first.ID) != before {
		t.Fatal("queued device was written")
	}
}

func TestShutdownDoesNotAbortForADeviceWithoutChanges(t *testing.T) {
	d, _, second := stoppingFleet(t, true)
	ctx := context.Background()
	// Converge the second device first. Stopping is triggered only by the first.
	req := boundApplyRequest(t, d, ctx, api.ApplyRequest{DeviceIDs: []int64{second.ID}, AcknowledgePartialFleet: true})
	if res, err := d.ApplySite(ctx, req); err != nil || res.Aborted {
		t.Fatalf("converge: %+v, %v", res, err)
	}
	req = boundApplyRequest(t, d, ctx, api.ApplyRequest{})
	res, err := d.ApplySite(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Aborted || len(res.Remaining) != 0 || len(res.Devices) != 2 ||
		res.Devices[1].Outcome != "applied" || res.Devices[1].Changes != 0 {
		t.Fatalf("no changed work remained, but shutdown aborted: %+v", res)
	}
}
