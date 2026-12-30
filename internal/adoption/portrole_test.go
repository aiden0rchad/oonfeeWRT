package adoption

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/render"
)

type portRestoreCaller struct {
	*faultConfigCaller
	values  map[string]map[string]any
	pending map[string]any
	setErr  error
	writes  int
}

func (c *portRestoreCaller) Call(ctx context.Context, object, method string, args, out any) error {
	m := args.(map[string]any)
	switch method {
	case "get":
		raw, err := json.Marshal(map[string]any{"values": c.values})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	case "set":
		c.writes++
		if c.setErr != nil {
			return c.setErr
		}
		c.pending = m["values"].(map[string]any)
		return nil
	case "commit":
		if err := c.faultConfigCaller.Call(ctx, object, method, args, out); err != nil {
			return err
		}
		for key, value := range c.pending {
			c.values["vlan1"][key] = value
		}
		c.pending = nil
		return nil
	case "revert":
		c.pending = nil
	}
	return c.faultConfigCaller.Call(ctx, object, method, args, out)
}

func portRestoreFixture() (*portRestoreCaller, []Section) {
	owned := []Section{{Config: "network", Section: "oowrt_bv50"}}
	return &portRestoreCaller{
		faultConfigCaller: newFaultConfigCaller(owned...),
		values: map[string]map[string]any{
			"vlan1":      {".type": "bridge-vlan", "device": "br-lan", "vlan": "1", "ports": []any{"lan1:u*", "lan2:t"}},
			"oowrt_bv50": {".type": "bridge-vlan", "device": "br-lan", "vlan": "50", render.OwnershipTag: "1", "ports": []any{"lan4:u*"}, render.VLAN1PortsTag: []any{"lan4:t"}},
		},
	}, owned
}

func TestUnadoptRestoresRecordedVLAN1Tokens(t *testing.T) {
	for _, token := range []string{"lan4:u*", "lan4:t", "lan4"} {
		t.Run(token, func(t *testing.T) {
			c, owned := portRestoreFixture()
			c.values["oowrt_bv50"][render.VLAN1PortsTag] = []any{token}
			rep, err := (&Adopter{}).Unadopt(context.Background(), c, armedBoot(), owned)
			if err != nil || len(rep.Residue()) != 0 {
				t.Fatalf("unadopt: %v residue=%v", err, rep.Residue())
			}
			if got := c.values["vlan1"]["ports"]; !reflect.DeepEqual(got, []any{"lan1:u*", "lan2:t", token}) {
				t.Fatalf("ports=%v", got)
			}
			if c.sections["network"]["oowrt_bv50"] {
				t.Fatal("owned section remains")
			}
		})
	}
}

func TestUnadoptReportsPortsItCannotRestore(t *testing.T) {
	for _, shape := range []string{"zero", "two", "option"} {
		t.Run(shape, func(t *testing.T) {
			c, owned := portRestoreFixture()
			switch shape {
			case "zero":
				delete(c.values, "vlan1")
			case "two":
				c.values["other1"] = map[string]any{".type": "bridge-vlan", "device": "br-lan", "vlan": "1", "ports": []any{"lan3"}}
			case "option":
				c.values["vlan1"]["ports"] = "lan1:u* lan2:t lan4"
			}
			rep, err := (&Adopter{}).Unadopt(context.Background(), c, armedBoot(), owned)
			if err != nil || !rep.ConfigRevertComplete || rep.FootprintRemains {
				t.Fatalf("unadopt: %v report=%+v", err, rep)
			}
			if got := rep.Residue(); len(got) != 1 || !strings.Contains(got[0], "lan4") || !strings.Contains(got[0], "put it back by hand") {
				t.Fatalf("residue=%v", got)
			}
			if c.writes != 0 {
				t.Fatal("uneditable VLAN 1 was written")
			}
		})
	}
}

func TestUnadoptRestoreFailureDiscardsDeletes(t *testing.T) {
	c, owned := portRestoreFixture()
	c.setErr = errors.New("restore refused")
	boot := armedBoot()
	rep, err := (&Adopter{}).Unadopt(context.Background(), c, boot, owned)
	if err == nil || rep.ConfigRevertComplete || !rep.FootprintRemains || !c.sections["network"]["oowrt_bv50"] || len(c.staged) != 0 {
		t.Fatalf("err=%v report=%+v staged=%v", err, rep, c.staged)
	}
	if got := c.values["vlan1"]["ports"]; !reflect.DeepEqual(got, []any{"lan1:u*", "lan2:t"}) {
		t.Fatalf("ports=%v", got)
	}
}

func TestUnadoptDoesNotWriteWithoutMissingRecords(t *testing.T) {
	for _, existing := range []bool{false, true} {
		c, owned := portRestoreFixture()
		if existing {
			c.values["vlan1"]["ports"] = []any{"lan1", "lan4"}
		} else {
			delete(c.values["oowrt_bv50"], render.VLAN1PortsTag)
		}
		rep, err := (&Adopter{}).Unadopt(context.Background(), c, armedBoot(), owned)
		if err != nil || len(rep.UnrestoredPorts) != 0 || c.writes != 0 {
			t.Fatalf("err=%v report=%+v writes=%d", err, rep, c.writes)
		}
	}
}
