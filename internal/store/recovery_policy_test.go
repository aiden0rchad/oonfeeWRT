package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

func recoveryPolicyFixture(t *testing.T) *DB {
	t.Helper()
	db := open(t)
	ctx := context.Background()
	if _, err := db.Site(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateFirstAdmin(ctx, "recovery-owner", "test-password-hash"); err != nil {
		t.Fatal(err)
	}
	return db
}

func inspectRecoveryFixture(db *DB) error {
	_, err := db.InspectRecovery(context.Background(),
		func(string, []byte) error { return nil },
		func(string) error { return nil })
	return err
}

// A restored rack row must be this site's, hold geometry a save would accept
// (a retained slot for a removed device included), and carry a revision the UI
// can hold exactly.
func TestInspectRecoveryChecksTheRackDrawing(t *testing.T) {
	for name, c := range map[string]struct {
		site, layout string
		revision     int64
		want         string
	}{
		"retained slot": {"", `{"name":"R","height_u":12,"slots":[{"node_id":"device:02:00:00:00:39:09","label":"Gone","position_u":2,"height_u":1}]}`, 3, ""},
		"61 U":          {"", `{"name":"R","height_u":61,"slots":[]}`, 1, "rack drawing failed validation"},
		"overlap": {"", `{"name":"R","height_u":12,"slots":[{"node_id":"device:02:00:00:00:39:01","label":"A","position_u":4,"height_u":2},` +
			`{"node_id":"device:02:00:00:00:39:02","label":"B","position_u":5,"height_u":1}]}`, 1, "rack drawing failed validation"},
		"unsafe revision": {"", `{"name":"R","height_u":12,"slots":[]}`, MaxRackRevision + 1, "rack drawing failed validation"},
		"orphan row":      {"00000000-0000-4000-8000-000000000000", `{"name":"R","height_u":61,"slots":[]}`, 1, "belongs to no site"},
	} {
		t.Run(name, func(t *testing.T) {
			db := recoveryPolicyFixture(t)
			site := c.site
			if site == "" {
				if err := db.SQL().QueryRow(`SELECT uuid FROM site`).Scan(&site); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.SQL().Exec(`INSERT INTO rack_layouts (site_uuid,layout_json,revision,changed_at,changed_by) VALUES (?,?,?,1,'owner')`,
				site, c.layout, c.revision); err != nil {
				t.Fatal(err)
			}
			err := inspectRecoveryFixture(db)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("recovery error=%v, want %q", err, c.want)
			}
		})
	}
}

func TestInspectRecoveryRejectsPolicySetMemberMissingFromClientInventory(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`INSERT INTO policy_sets (id,name) VALUES (1,'Recovered clients')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO policy_set_members (set_id,mac) VALUES (1,'02:00:00:00:23:01')`); err != nil {
		t.Fatal(err)
	}

	err := inspectRecoveryFixture(db)
	if err == nil || !strings.Contains(err.Error(), "policy set membership validation failed") {
		t.Fatalf("recovery error=%v, want missing policy-set client rejection", err)
	}
	if strings.Contains(err.Error(), "02:00:00:00:23:01") {
		t.Fatalf("recovery error exposed a client identifier: %v", err)
	}
}

func TestInspectRecoveryMatchesLocalPolicySetMembersCaseInsensitively(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`INSERT INTO clients (mac,scope) VALUES ('02:00:00:00:23:0A','local')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO policy_sets (id,name) VALUES (1,'Recovered clients')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO policy_set_members (set_id,mac) VALUES (1,'02:00:00:00:23:0a')`); err != nil {
		t.Fatal(err)
	}

	if err := inspectRecoveryFixture(db); err != nil {
		t.Fatalf("case-insensitive inventory match was rejected: %v", err)
	}
}

func TestInspectRecoveryAcceptsPolicyIntentPendingFreshGatewayProvenance(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`INSERT INTO clients (mac,scope) VALUES ('02:00:00:00:23:0b','upstream')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO policy_sets (id,name) VALUES (1,'Upstream clients')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`INSERT INTO policy_set_members (set_id,mac) VALUES (1,'02:00:00:00:23:0b')`); err != nil {
		t.Fatal(err)
	}

	if err := inspectRecoveryFixture(db); err != nil {
		t.Fatalf("context-dependent intent was not restorable before the next Gateway poll: %v", err)
	}
	site, err := db.Site(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	problems, err := db.PolicyMACScopeProblems(context.Background(), site,
		"02:00:00:00:23:0b")
	if err != nil || len(problems) == 0 {
		t.Fatalf("unproved restored intent did not remain fail-closed: problems=%v err=%v", problems, err)
	}
}

func TestInspectRecoveryRejectsFutureClientObservationProvenance(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`
INSERT INTO devices (id,mac,host,name,role,functions_json,management_mode,adopted_at)
VALUES (23,'02:00:00:00:23:23','192.0.2.23','future-source','ap','["ap"]','monitor_only',NULL);
INSERT INTO client_observations (device_id,mac,scope,last_seen)
VALUES (23,'02:00:00:00:23:24','local',?)`,
		time.Now().Add(MaxClientObservationFutureSkew+time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}

	err := inspectRecoveryFixture(db)
	if err == nil || !strings.Contains(err.Error(), "client observation provenance validation failed") {
		t.Fatalf("recovery error=%v, want future provenance rejection", err)
	}
	if strings.Contains(err.Error(), "future-source") || strings.Contains(err.Error(), "02:00:00:00:23:24") {
		t.Fatalf("recovery error exposed provenance identifiers: %v", err)
	}
}

func TestInspectRecoveryRejectsDeviceRoleFunctionsMismatch(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`
INSERT INTO devices (mac,host,name,role,functions_json,management_mode,adopted_at)
VALUES ('02:00:00:00:23:02','192.0.2.2','mismatched-router','ap','["gateway"]','managed',1)`); err != nil {
		t.Fatal(err)
	}

	err := inspectRecoveryFixture(db)
	if err == nil || !strings.Contains(err.Error(), "device inventory validation failed") {
		t.Fatalf("recovery error=%v, want role/functions mismatch rejection", err)
	}
	if strings.Contains(err.Error(), "mismatched-router") {
		t.Fatalf("recovery error exposed a device identifier: %v", err)
	}
}

func TestInspectRecoveryRejectsNoncanonicalGatewayMetadata(t *testing.T) {
	db := recoveryPolicyFixture(t)
	if _, err := db.SQL().Exec(`
INSERT INTO devices (mac,host,name,role,functions_json,management_mode,adopted_at)
VALUES ('02:00:00:00:23:03','192.0.2.3','a-noncanonical-router','Gateway','["Gateway"]','managed',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`
INSERT INTO devices (mac,host,name,role,functions_json,management_mode,adopted_at)
VALUES ('02:00:00:00:23:04','192.0.2.4','z-canonical-router','gateway','["gateway"]','managed',1)`); err != nil {
		t.Fatalf("canonical Gateway insert was blocked by a noncanonical row: %v", err)
	}

	device, err := db.DeviceByMAC(context.Background(), "02:00:00:00:23:03")
	if err != nil {
		t.Fatal(err)
	}
	if device.FunctionError == "" || device.Configurable() {
		t.Fatalf("noncanonical Gateway loaded as configurable: %+v", device)
	}
	if err := inspectRecoveryFixture(db); err == nil || !strings.Contains(err.Error(), "device inventory validation failed") {
		t.Fatalf("recovery error=%v, want noncanonical metadata rejection", err)
	}
}

func TestInspectRecoveryRejectsAmplifiedPolicySetExpansion(t *testing.T) {
	db := recoveryPolicyFixture(t)
	tx, err := db.SQL().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(`INSERT INTO policy_sets (id,name) VALUES (1,'Amplified clients')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < model.MaxPolicySetMembers; i++ {
		mac := fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x",
			byte(i>>32), byte(i>>24), byte(i>>16), byte(i>>8), byte(i))
		if _, err := tx.Exec(`INSERT INTO clients (mac) VALUES (?)`, mac); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO policy_set_members (set_id,mac) VALUES (1,?)`, mac); err != nil {
			t.Fatal(err)
		}
	}
	policyCount := model.MaxExpandedPolicySourceMACs/model.MaxPolicySetMembers + 1
	for i := 0; i < policyCount; i++ {
		policy := model.Policy{ID: i + 1, Name: fmt.Sprintf("amplified-%d", i),
			Kind: model.PolicyFirewallRule, Origin: model.PolicyOriginManual, Enabled: i%2 == 0,
			Order: (i + 1) * 100,
			Firewall: &model.FirewallRule{Action: model.FirewallReject, SourceZone: "wan",
				Protocols: []string{"all"}, SourceSetID: 1}}
		raw, err := encodePolicy(policy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO fw_rules (id,sort,rule_json,enabled) VALUES (?,?,?,?)`,
			policy.ID, policy.Order, raw, policy.Enabled); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	err = inspectRecoveryFixture(db)
	if err == nil || !strings.Contains(err.Error(), "stored site validation failed") {
		t.Fatalf("recovery error=%v, want expanded policy-set rejection", err)
	}
}
