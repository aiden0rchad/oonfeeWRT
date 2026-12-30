package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// A v27 database keeps every WLAN, its id, its sealed passphrase and the
// uplink that refers to it, and from then on a new WLAN never takes a deleted
// one's id: neither the table's own highest deleted id, nor one deleted
// before the upgrade whose section the ownership ledger still names.
func TestSchema28StopsWLANIDReuseAndKeepsExistingWLANs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v27.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	dev := &Device{MAC: "02:00:00:00:28:01", Host: "192.0.2.28", Name: "loft", Role: "ap"}
	if err := db.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	network := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Enabled: true}
	if err := db.SaveNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	group := &model.APGroup{Name: "aps", DeviceIDs: []int64{dev.ID}}
	if err := db.SaveGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	save := func(ssid, key string) *model.WLAN {
		t.Helper()
		w := &model.WLAN{SSID: ssid, NetworkID: network.ID, GroupID: group.ID, Enabled: true,
			Bands: []model.Band{model.Band5G}, Security: model.Security{Mode: model.SecPSK2, Key: key}}
		if err := db.SaveWLAN(ctx, w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	home, guest, attic := save("Home", "home-passphrase"), save("Guest", "guest-passphrase"), save("Attic", "attic-passphrase")
	if home.ID != 1 || guest.ID != 2 || attic.ID != 3 {
		t.Fatalf("ids %d %d %d, want 1 2 3", home.ID, guest.ID, attic.ID)
	}
	if err := db.SaveUplink(ctx, &model.Uplink{DeviceID: dev.ID, WLANID: home.ID, Band: model.Band5G, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWLAN(ctx, attic.ID); err != nil {
		t.Fatal(err)
	}
	// WLAN 5 was deleted long ago, but its section is still on the loft. So
	// were 1000000001 and, written with leading zeros, 1000000003: the
	// report's parser reads both, so the sequence must start above them. The
	// last three are no section of this controller's: one would make the next
	// id 2^53, which the browser cannot tell from 2^53+1, and two do not fit
	// an int64 at all. None may move the sequence.
	if err := db.RecordOwned(ctx, []OwnedSection{
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan5_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan1000000001_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan000000000000001000000003_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan9007199254740991_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan9223372036854775808_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlan99999999999999999999_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "wireless", Section: "oowrt_wlanx_radio0", AppliedAt: 1},
		{DeviceID: dev.ID, Config: "network", Section: "oowrt_wlan2000000000_radio0", AppliedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// Back to the v27 table: no AUTOINCREMENT, so no sequence either.
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
PRAGMA defer_foreign_keys = ON;
CREATE TABLE legacy AS SELECT * FROM wlans;
DROP TABLE wlans;
CREATE TABLE wlans (
  id INTEGER PRIMARY KEY, ssid TEXT NOT NULL,
  network_id INTEGER NOT NULL REFERENCES networks(id),
  group_id INTEGER NOT NULL REFERENCES ap_groups(id),
  bands TEXT NOT NULL DEFAULT '2g,5g',
  security_json TEXT NOT NULL,
  security_key_enc BLOB,
  roaming_json TEXT NOT NULL DEFAULT '{}',
  options_json TEXT NOT NULL DEFAULT '{}',
  enabled INTEGER NOT NULL DEFAULT 1
);
INSERT INTO wlans SELECT * FROM legacy;
DROP TABLE legacy;
DELETE FROM sqlite_sequence WHERE name='wlans';
UPDATE schema_version SET version=27 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v27: %v", err)
	}
	defer db.Close()
	if err := verifySchemaV28(ctx, db.SQL()); err != nil {
		t.Fatal(err)
	}
	// The passphrases are sealed to their WLAN's id, so opening them proves
	// the ids were kept.
	wlans, err := db.wlans(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(wlans) != 2 || wlans[0].ID != 1 || wlans[0].SSID != "Home" || wlans[0].Security.Key != "home-passphrase" ||
		wlans[1].ID != 2 || wlans[1].SSID != "Guest" || wlans[1].Security.Key != "guest-passphrase" {
		t.Fatalf("wlans after migration = %+v", wlans)
	}
	var uplinkWLAN int
	if err := db.SQL().QueryRowContext(ctx, `SELECT wlan_id FROM uplinks WHERE device_id=?`, dev.ID).Scan(&uplinkWLAN); err != nil || uplinkWLAN != 1 {
		t.Fatalf("uplink wlan=%d err=%v", uplinkWLAN, err)
	}
	if next := save("New", "new-passphrase"); next.ID != 1000000004 {
		t.Fatalf("new WLAN id = %d, want 1000000004: above the ledger's WLAN 1000000003", next.ID)
	}
	// And later deletes are never reused either.
	if err := db.DeleteWLAN(ctx, 1000000004); err != nil {
		t.Fatal(err)
	}
	if next := save("Newer", "newer-passphrase"); next.ID != 1000000005 {
		t.Fatalf("WLAN id after deleting the newest = %d, want 1000000005", next.ID)
	}
}

// The sequence can stand just below the largest id a browser holds exactly
// (an id the ledger named, a long-lived install): the last safe id is given,
// and the one after it is refused rather than handed to a WLAN the UI would
// confuse with another.
func TestSaveWLANRefusesAnIDTheBrowserCannotHold(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	network := &model.Network{Name: "lan", VLAN: 1, CIDR: "192.168.1.1/24", Enabled: true}
	if err := db.SaveNetwork(ctx, network); err != nil {
		t.Fatal(err)
	}
	group := &model.APGroup{Name: "aps"}
	if err := db.SaveGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	save := func(ssid string) (*model.WLAN, error) {
		w := &model.WLAN{SSID: ssid, NetworkID: network.ID, GroupID: group.ID, Enabled: true,
			Bands: []model.Band{model.Band5G}, Security: model.Security{Mode: model.SecPSK2, Key: ssid + "-passphrase"}}
		return w, db.SaveWLAN(ctx, w)
	}
	if _, err := save("First"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().ExecContext(ctx, `UPDATE sqlite_sequence SET seq=? WHERE name='wlans'`, int64(maxWLANID-1)); err != nil {
		t.Fatal(err)
	}
	if last, err := save("Last"); err != nil || last.ID != maxWLANID {
		t.Fatalf("the last safe id: %+v, %v", last, err)
	}
	if _, err := save("Beyond"); err == nil {
		t.Fatal("a WLAN was created with an id past 2^53-1")
	}
	wlans, err := db.wlans(ctx)
	if err != nil || len(wlans) != 2 {
		t.Fatalf("WLANs after the refusal: %d, %v", len(wlans), err)
	}
}
