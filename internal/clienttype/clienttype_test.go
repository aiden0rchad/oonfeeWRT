package clienttype

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// Real MA-L assignments in the embedded table.
const (
	sonosMAC = "94:9f:3e:6a:9b:48" // Sonos, Inc.
	intelMAC = "74:d8:3e:e7:a4:26" // Intel Corporate
	espMAC   = "b4:e6:2d:3e:80:65" // Espressif Inc.
)

func TestUnknownIsDrawnAsUnknownNeverAsAGuess(t *testing.T) {
	for _, tc := range []struct {
		name, hostname, mac, reason string
	}{
		// The Sonos prefix with the locally administered bit set: the same
		// first bytes, but chosen by the device, so never read as Sonos.
		{"randomised MAC whose bytes look like a listed vendor", "", "96:9f:3e:6a:9b:48", UnknownLocallyAdministered},
		{"randomised MAC with an unmatched name", "Living-Room", "d6:18:35:37:13:82", UnknownLocallyAdministered},
		{"Android's old default name", "android-3f9a2c41d07be615", "e2:84:04:a8:97:c5", UnknownLocallyAdministered},
		{"vendor not in the table", "", "70:ea:5a:46:e6:a9", UnknownNoMatch},
		{"a network switch is not a console", "Office-Switch", "00:14:6c:31:66:b7", UnknownNoMatch},
		{"a watch is not offered", "Galaxy-Watch6", "6e:00:8a:9b:0a:6b", UnknownLocallyAdministered},
		{"'phone' inside another word", "Phonetic-Lab", "00:14:6c:31:66:b7", UnknownNoMatch},
		{"'tv' inside another word", "tvheadend-box", "00:14:6c:31:66:b7", UnknownNoMatch},
		{"group address", "", "01:00:5e:00:00:fb", UnknownUnreadableMAC},
		{"not a MAC", "", "not-a-mac", UnknownUnreadableMAC},
		{"short MAC", "", "94:9f:3e:6a:9b", UnknownUnreadableMAC},
		// 00:00:00 is assigned (to Xerox), but an all-zero address is no device's.
		{"all-zero MAC", "", "00:00:00:00:00:00", UnknownUnreadableMAC},
		{"repeated separators", "", "94::9f:3e:6a:9b:48:", UnknownUnreadableMAC},
		{"mixed separators", "", "94:9f-3e:6a:9b:48", UnknownUnreadableMAC},
		{"64-bit EUI", "", "94:9f:3e:ff:fe:6a:9b:48", UnknownUnreadableMAC},
		{"randomised MAC in Cisco dots", "", "969f.3e6a.9b48", UnknownLocallyAdministered},
		{"randomised MAC with spaces around it", "", " 96-9F-3E-6A-9B-48 ", UnknownLocallyAdministered},
		{"name and vendor disagree", "Kitchen-TV", espMAC, UnknownConflict},
		// Plain words of the same strength that disagree: no guess from the name.
		{"two generic words disagree", "pc-printer", "9a:11:22:33:44:02", UnknownLocallyAdministered},
		{"an accessory is not its device", "iPad-Charger", "9a:11:22:33:44:04", UnknownLocallyAdministered},
		{"CCTV is not a TV and not proof of a camera here", "Garage-CCTV-Monitor-TV", "9a:11:22:33:44:03", UnknownLocallyAdministered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := Classify(tc.hostname, tc.mac)
			if g.Kind != Unknown || g.Evidence != NoEvidence || g.UnknownReason != tc.reason {
				t.Fatalf("Classify(%q, %q) = %+v, want unknown because %s", tc.hostname, tc.mac, g, tc.reason)
			}
			if tc.reason != UnknownConflict && (g.Vendor != "" || g.Rule != "") {
				t.Fatalf("unknown answer carries evidence it did not use: %+v", g)
			}
		})
	}
}

func TestAConflictNamesBothSidesAndGuessesNeither(t *testing.T) {
	g := Classify("Kitchen-TV", espMAC)
	if g.RuleKind != TV || g.VendorKind != SmartHome || g.Rule == "" || g.Vendor != "Espressif Inc." || g.OUI != "B4:E6:2D" {
		t.Fatalf("conflict does not show both pieces of evidence: %+v", g)
	}
}

// A name that is set aside says why, and the MAC alone decides: an LED strip
// named after the TV it lights is typed by its chip vendor, never as a TV.
func TestAnIgnoredNameSaysWhyAndLeavesTheMACToDecide(t *testing.T) {
	g := Classify("TV-Backlight", espMAC)
	if g.Kind != SmartHome || g.Evidence != OUIVendor || g.Rule != "" || !strings.Contains(g.NameIgnored, `"backlight"`) {
		t.Fatalf("accessory name on an Espressif MAC = %+v", g)
	}
	g = Classify("pc-printer", "9a:11:22:33:44:02")
	if g.Kind != Unknown || !strings.Contains(g.NameIgnored, "computer, printer") {
		t.Fatalf("disagreeing generic words = %+v", g)
	}
	// A plug is the smart-home device itself.
	if g := Classify("shelly-plug-s-A1B2C3", "9a:11:22:33:44:05"); g.Kind != SmartHome || g.Evidence != HostnameRule || g.NameIgnored != "" {
		t.Fatalf("smart plug name = %+v", g)
	}
	// An accessory word before the device word describes the device: a camera on a wall mount is still a camera,
	// so on a vendor MAC that disagrees it is a conflict, never the vendor's kind.
	if g := Classify("Wall-Mount-IPCam", "9a:11:22:33:44:06"); g.Kind != Camera || g.Evidence != HostnameRule || g.NameIgnored != "" {
		t.Fatalf("mounted camera on a local MAC = %+v", g)
	}
	if g := Classify("Wall-Mount-IPCam", espMAC); g.Kind != Unknown || g.UnknownReason != UnknownConflict || g.RuleKind != Camera || g.VendorKind != SmartHome {
		t.Fatalf("mounted camera on an Espressif MAC = %+v", g)
	}
	// The device word after the last accessory word counts, even when the same word also comes before it.
	if g := Classify("IPCam-Mount-IPCam", espMAC); g.Kind != Unknown || g.UnknownReason != UnknownConflict || g.RuleKind != Camera {
		t.Fatalf("camera named on both sides of the mount = %+v", g)
	}
	if g := Classify("TV-Light-TV", "9a:11:22:33:44:07"); g.Kind != TV || g.Evidence != HostnameRule || g.NameIgnored != "" {
		t.Fatalf("TV named on both sides of the light = %+v", g)
	}
	// Two accessory words sharing a separator: the last one is the one reported.
	if g := Classify("iPad-Charger-Dock", "9a:11:22:33:44:04"); g.Kind != Unknown || g.NameIgnored != `name has the accessory word "dock"` {
		t.Fatalf("charger dock = %+v", g)
	}
	// A model name carrying an accessory word is set aside: unknown, never a guess the name may not support.
	if g := Classify("IPCam-Light-Pro", "9a:11:22:33:44:08"); g.Kind != Unknown || g.UnknownReason != UnknownLocallyAdministered || g.NameIgnored != `name has the accessory word "light"` {
		t.Fatalf("model name with an accessory word = %+v", g)
	}
}

func TestAVendorGuessShowsItsVendorAndPrefix(t *testing.T) {
	g := Classify("", sonosMAC)
	if g.Kind != Speaker || g.Evidence != OUIVendor || g.OUI != "94:9F:3E" || g.Vendor != "Sonos, Inc." || g.VendorNote == "" || g.Rule != "" {
		t.Fatalf("Classify(Sonos MAC) = %+v", g)
	}
	// Separators, notation, case and surrounding space do not change the reading.
	for _, spelling := range []string{strings.ToUpper(strings.ReplaceAll(sonosMAC, ":", "-")), "949f.3e6a.9b48", " " + sonosMAC + "\t"} {
		if g2 := Classify("", spelling); g2 != g {
			t.Fatalf("%q read differently: %+v", spelling, g2)
		}
	}
}

func TestAHostnameRuleOutranksTheVendorAndKeepsAnAgreeingVendor(t *testing.T) {
	g := Classify("DESKTOP-K3J9P2A", intelMAC)
	if g.Kind != Computer || g.Evidence != HostnameRule || g.Rule == "" || g.Vendor != "Intel Corporate" {
		t.Fatalf("agreeing name and vendor = %+v", g)
	}
	// A hostname rule still answers for a randomised MAC; the vendor is never read.
	g = Classify("Robins-iPhone.lan", "e6:ee:e7:61:5e:f3")
	if g.Kind != Phone || g.Evidence != HostnameRule || g.Vendor != "" || g.OUI != "" {
		t.Fatalf("hostname guess on a randomised MAC = %+v", g)
	}
}

func TestHostnameRulesTakeTheMoreSpecificMatchFirst(t *testing.T) {
	for hostname, want := range map[string]Kind{
		"Galaxy-Tab-S9":     Tablet,   // before any Galaxy phone rule
		"Galaxy_S10e":       Phone,    // underscores read as hyphens
		"Pixel-Tablet":      Tablet,   // before the Pixel phone rule
		"Pixelbook-Go":      Computer, // never the Pixel phone rule
		"Camerons-Laptop":   Computer, // "cam" alone is not a camera
		"PC-LaserJet":       Printer,  // a model line outranks the word "pc"
		"Desk-Phone":        Phone,
		"Nintendo-Switch":   Console,
		"Robin's iPhone":    Phone, // spaces read as hyphens
		"BRW1C5A3E7F09B2":   Printer,
		"esp32_4f2a1c":      SmartHome,
		"Kindle-Paperwhite": Tablet,
	} {
		if g := Classify(hostname, "e6:ee:e7:61:5e:f3"); g.Kind != want || g.Evidence != HostnameRule {
			t.Errorf("Classify(%q) = %+v, want %s from a hostname rule", hostname, g, want)
		}
	}
}

func TestEmbeddedTableParses(t *testing.T) {
	entries, err := parseTable(ouiTable)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("embedded OUI table is empty")
	}
}

// TestRealisticClientListFalsePositives pins every answer for a realistic,
// synthetic client list (testdata/realistic_clients.tsv) and measures how
// often a type that is shown is wrong. The known false positives are listed
// in the file: a guess that is shown at all must be right at least nine times
// in ten, and every row the classifier cannot back with evidence stays unknown.
func TestRealisticClientListFalsePositives(t *testing.T) {
	f, err := os.Open("testdata/realistic_clients.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows, shown, wrong, unknown int
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := s.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 5 {
			t.Fatalf("malformed fixture row %q", line)
		}
		mac, hostname, truth, want := cols[0], cols[1], cols[2], cols[3]
		rows++
		g := Classify(hostname, mac)
		got := string(g.Kind) + "/" + string(g.Evidence)
		if g.Kind == Unknown {
			got = "unknown/" + g.UnknownReason
		}
		if got != want {
			t.Errorf("%s %q: got %s, want %s", mac, hostname, got, want)
		}
		if prefix, ok := parseMAC(mac); ok && prefix>>16&0x02 != 0 && (g.Evidence == OUIVendor || g.Vendor != "") {
			t.Errorf("%s %q: a randomised MAC was read by vendor: %+v", mac, hostname, g)
		}
		if g.Kind == Unknown {
			unknown++
			continue
		}
		shown++
		if string(g.Kind) != truth {
			wrong++
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d clients: %d typed, %d of them wrong (%.1f%%), %d unknown", rows, shown, wrong, 100*float64(wrong)/float64(shown), unknown)
	if wrong*10 > shown {
		t.Fatalf("false-positive rate %d/%d is above 10%%", wrong, shown)
	}
}
