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
	pending map[string]map[string]any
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
		if c.pending == nil {
			c.pending = map[string]map[string]any{}
		}
		c.pending[m["section"].(string)] = m["values"].(map[string]any)
		return nil
	case "commit":
		var deleting []string
		for section := range c.staged[m["config"].(string)] {
			deleting = append(deleting, section)
		}
		if err := c.faultConfigCaller.Call(ctx, object, method, args, out); err != nil {
			return err
		}
		for section, values := range c.pending {
			for key, value := range values {
				c.values[section][key] = value
			}
		}
		for _, section := range deleting {
			delete(c.values, section)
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
			if got := rep.Residue(); len(got) != 1 || !strings.Contains(got[0], "token lan4:t") || !strings.Contains(got[0], "put it back by hand") {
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

func TestUnadoptRetainsUnrestorableRecordUntilFinalCall(t *testing.T) {
	for _, token := range []string{"lan4", "lan4:u*", "lan4:t"} {
		t.Run(token, func(t *testing.T) {
			ctx := context.Background()
			c, owned := portRestoreFixture()
			delete(c.values, "vlan1")
			c.values["oowrt_bv50"][render.VLAN1PortsTag] = []any{token}
			rep, err := (&Adopter{}).Unadopt(ctx, c, nil, owned)
			if !errors.Is(err, ErrOperatorRequired) || rep.ConfigRevertComplete ||
				len(rep.ConfigRemains) != 1 || !c.sections["network"]["oowrt_bv50"] {
				t.Fatalf("first call: %v report=%+v", err, rep)
			}
			if len(rep.UnrestoredPorts) != 0 || len(rep.PendingPorts) != 1 ||
				!strings.Contains(rep.PendingPorts[0], "token "+token) {
				t.Fatalf("premature or incomplete advice: %+v", rep)
			}
			commands := rep.CleanupCommands()
			joined := strings.Join(commands, "\n")
			inspect := "uci -q get network.oowrt_bv50." + render.VLAN1PortsTag
			deleting := "uci -q delete network.oowrt_bv50"
			if strings.Index(joined, inspect) < 0 ||
				strings.Index(joined, inspect) >= strings.Index(joined, deleting) ||
				!strings.Contains(commands[0], "# Add any recorded entries") {
				t.Fatalf("cleanup recipe=%v", commands)
			}

			// A new adopter models a controller restart. Only router state and
			// the surviving ownership section carry the token into this call.
			rep, err = (&Adopter{}).Unadopt(ctx, c, armedBoot(), rep.ConfigRemains)
			if err != nil || !rep.ConfigRevertComplete || rep.FootprintRemains ||
				len(rep.ConfigRemains) != 0 || len(rep.PendingPorts) != 0 {
				t.Fatalf("final call: %v report=%+v", err, rep)
			}
			if len(rep.UnrestoredPorts) != 1 || !strings.Contains(rep.UnrestoredPorts[0], "token "+token) ||
				!strings.Contains(strings.Join(rep.Residue(), "\n"), "token "+token) {
				t.Fatalf("final report lost token: %+v", rep)
			}
			if _, remains := c.values["oowrt_bv50"]; remains {
				t.Fatal("credentialed cleanup left the carrier behind")
			}
		})
	}
}

func TestForcedUnadoptReportsAndRemovesUnrestorableRecord(t *testing.T) {
	c, owned := portRestoreFixture()
	delete(c.values, "vlan1")
	rep, err := (&Adopter{ForceUnadopt: true}).Unadopt(context.Background(), c, nil, owned)
	if !errors.Is(err, ErrOperatorRequired) || !rep.ConfigRevertComplete ||
		len(rep.ConfigRemains) != 0 || len(rep.UnrestoredPorts) != 1 ||
		!strings.Contains(rep.UnrestoredPorts[0], "token lan4:t") {
		t.Fatalf("forced call: %v report=%+v", err, rep)
	}
	if c.sections["network"]["oowrt_bv50"] {
		t.Fatal("force retained the carrier")
	}
}

func TestUnadoptDiscardDoesNotRecommendPortRepair(t *testing.T) {
	for _, failure := range []string{"delete", "commit", "stage"} {
		t.Run(failure, func(t *testing.T) {
			c, owned := portRestoreFixture()
			delete(c.values, "vlan1")
			refused := errors.New("write refused")
			switch failure {
			case "delete":
				c.deleteErr["network.oowrt_bv50"] = refused
			case "commit":
				c.commitErr["network"] = refused
			case "stage":
				c.values["other1"] = map[string]any{
					".type": "bridge-vlan", "device": "br-other", "vlan": "1", "ports": []any{"lan6"},
				}
				c.values["oowrt_bv60"] = map[string]any{
					".type": "bridge-vlan", "device": "br-other", "vlan": "60",
					render.OwnershipTag: "1", render.VLAN1PortsTag: []any{"lan5:u*"},
				}
				c.sections["network"]["oowrt_bv60"] = true
				owned = append(owned, Section{Config: "network", Section: "oowrt_bv60"})
				c.setErr = refused
			}
			rep, err := (&Adopter{}).Unadopt(context.Background(), c, armedBoot(), owned)
			if err == nil || rep.ConfigRevertComplete || len(rep.UnrestoredPorts) != 0 ||
				!strings.Contains(strings.Join(rep.Residue(), "\n"), "token lan4:t") ||
				strings.Contains(strings.Join(rep.Residue(), "\n"), "put it back") {
				t.Fatalf("discarded call: %v report=%+v", err, rep)
			}
			if !c.sections["network"]["oowrt_bv50"] || c.pending != nil || len(c.staged) != 0 {
				t.Fatal("discard did not preserve the access membership")
			}
		})
	}
}

func TestUnadoptLeavesForeignUntaggedPortAlone(t *testing.T) {
	for _, token := range []string{"lan4", "lan4:u*", "lan4:t"} {
		for _, foreign := range []string{"lan4:u*", "lan4:t"} {
			t.Run(token+"/"+foreign, func(t *testing.T) {
				c, owned := portRestoreFixture()
				c.values["oowrt_bv50"][render.VLAN1PortsTag] = []any{token}
				c.values["manual10"] = map[string]any{
					".type": "bridge-vlan", "device": "br-lan", "vlan": "10", "ports": []any{foreign},
				}
				rep, err := (&Adopter{}).Unadopt(context.Background(), c, armedBoot(), owned)
				if err != nil || len(rep.Residue()) != 0 || len(rep.UnrestoredPorts) != 0 {
					t.Fatalf("unadopt: %v report=%+v", err, rep)
				}
				leaveAlone := token != "lan4:t" && foreign != "lan4:t"
				want := []any{"lan1:u*", "lan2:t"}
				if leaveAlone {
					if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "token "+token) ||
						!strings.Contains(rep.Notes[0], "manual10 (VLAN 10)") ||
						!strings.Contains(rep.Notes[0], "VLAN 1 was left alone") {
						t.Fatalf("notes=%v", rep.Notes)
					}
				} else {
					want = append(want, token)
					if len(rep.Notes) != 0 {
						t.Fatalf("unexpected notes=%v", rep.Notes)
					}
				}
				if got := c.values["vlan1"]["ports"]; !reflect.DeepEqual(got, want) {
					t.Fatalf("ports=%v want=%v", got, want)
				}
			})
		}
	}
}
