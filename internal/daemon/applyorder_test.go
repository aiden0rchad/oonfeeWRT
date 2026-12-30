package daemon

import (
	"context"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

func TestAStoppingControllerEndsTheRunBetweenDevices(t *testing.T) {
	firstAddr, secondAddr := startMock(t), startMock(t)
	d := openDaemon(t)
	first := seedAP(t, d, "02:00:00:00:12:01", "first-ap", firstAddr, capability.Present)
	second := seedAP(t, d, "02:00:00:00:12:02", "second-ap", secondAddr, capability.Present)
	for _, dev := range []*store.Device{first, second} {
		if err := d.Store.SetCapabilities(context.Background(), dev.ID,
			bindingCaps("Generic MAC80211"), string(capability.ClassA)); err != nil {
			t.Fatal(err)
		}
	}
	bindingSaveWLAN(t, d, []int64{first.ID, second.ID}, "stopping", "test-passphrase", model.PMFDisabled)
	req := boundApplyRequest(t, d, context.Background(), api.ApplyRequest{})
	before := bindingConfigFingerprint(t, d, first.ID)
	d.applies.close()
	res, err := d.ApplySite(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Aborted || len(res.Devices) != 1 || res.Devices[0].Outcome != "error" {
		t.Fatalf("a stopping controller went on: %+v", res)
	}
	if len(res.Remaining) != 1 || res.Remaining[0].DeviceID != second.ID {
		t.Fatalf("remaining = %+v, want the second device", res.Remaining)
	}
	if after := bindingConfigFingerprint(t, d, first.ID); after != before {
		t.Fatal("a device was written after the controller began to stop")
	}
}
