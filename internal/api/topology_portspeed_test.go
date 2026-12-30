package api

import (
	"context"
	"errors"
	"testing"
)

// Phase 28b. A current link gets its parent port's speed exactly as the ports view gives it, only for a DSA port
// the view lists; a swconfig switch, an unreadable device or a port the view does not list leaves it absent.
func TestTopologyLinkCarriesTheParentPortSpeedOfTheDSAPortItNames(t *testing.T) {
	mbps, half := 100, "half"
	calls := map[int64]int{}
	s := &Server{SwitchPorts: func(_ context.Context, id int64) (*SwitchPortsResult, error) {
		calls[id]++
		switch id {
		case 1:
			fresh := int64(600)
			return &SwitchPortsResult{Kind: "dsa", Ports: []SwitchPort{
				{Interface: "lan1", Link: "up", SpeedMbps: &mbps, Duplex: &half, FreshForSeconds: &fresh},
				{Interface: "lan2", Link: "up", SpeedReason: "The router reported a link but not its speed."},
				{Interface: "lan3", Link: "down"},
				{Interface: "lan4", Link: "unknown", LinkReason: "it was last read 2 hours ago."},
			}}, nil
		case 2:
			return &SwitchPortsResult{Kind: "swconfig", Ports: []SwitchPort{{Key: "switch0:1", Link: "up", SpeedMbps: &mbps}}}, nil
		}
		return nil, errors.New("not readable")
	}}
	id := func(v int64) *int64 { return &v }
	views := []topologyEdgeView{
		{ParentDeviceID: id(1), ParentPort: "lan1"}, {ParentDeviceID: id(1), ParentPort: "lan2"},
		{ParentDeviceID: id(1), ParentPort: "lan3"}, {ParentDeviceID: id(1), ParentPort: "lan4"},
		{ParentDeviceID: id(1), ParentPort: "lan9"}, {ParentDeviceID: id(1)},
		{ParentDeviceID: id(2), ParentPort: "switch0:1"}, {ParentDeviceID: id(3), ParentPort: "lan1"},
	}
	s.addTopologyPortSpeeds(context.Background(), views)
	if p := views[0].ParentPortSpeed; p == nil || p.Mbps == nil || *p.Mbps != 100 || p.Duplex == nil || *p.Duplex != "half" ||
		p.FreshForSeconds == nil || p.Reason != "" {
		t.Fatalf("lan1 = %+v", p)
	}
	if p := views[1].ParentPortSpeed; p == nil || p.Mbps != nil || p.Reason == "" {
		t.Fatalf("lan2 = %+v", p)
	}
	for _, i := range []int{2, 3} {
		if p := views[i].ParentPortSpeed; p == nil || p.Mbps != nil || p.Duplex != nil || p.Reason == "" {
			t.Fatalf("view %d = %+v", i, p)
		}
	}
	for _, i := range []int{4, 5, 6, 7} {
		if views[i].ParentPortSpeed != nil {
			t.Fatalf("view %d has a speed: %+v", i, views[i].ParentPortSpeed)
		}
	}
	if calls[1] != 1 {
		t.Fatalf("device 1 asked %d times, want once per request", calls[1])
	}
}
