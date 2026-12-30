// Package clienttype guesses what kind of device a client is, from the
// hostname it reported and the vendor its MAC prefix is registered to.
//
// Every answer is a guess and is labelled as one. A device can be given any
// name, and a vendor that mostly makes printers also makes other things, so
// nothing here is identity: it is a hint shown with the evidence behind it,
// and "unknown" is a first-class answer rather than a gap to be filled.
//
// Two sources, read in a fixed way:
//
//   - Hostname rules (hostnameRules) on the reported name. Rules naming a
//     product, a model or a vendor's default name are specific; rules on a
//     plain word ("phone", "tv", "pc") are generic. A specific match outranks
//     a generic one, so "PC-LaserJet" is a printer. A name whose rules of the
//     same strength disagree ("pc-printer"), or that names an accessory
//     ("iPad-Charger", "TV-Backlight"), is not used, and says why. A rule
//     says what it matched, so the evidence can be shown word for word.
//   - The OUI vendor, from the curated table in oui.txt, but only for a
//     globally unique MAC. A locally administered address (the bit every
//     randomised "private" Wi-Fi address sets) is never looked up: its first
//     three bytes were chosen by the device, not assigned to a vendor.
//
// A hostname rule outranks the vendor, because a name says more about the
// device than its chip maker does. When both answer and they disagree, there
// is no guess at all: a "Kitchen-TV" whose MAC is registered to a smart-plug
// chip maker is shown as unknown with both pieces of evidence, never as a TV.
// With neither, the answer is unknown, with the reason.
package clienttype

import (
	_ "embed"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Kind is the inferred type. Unknown is a real value, never an absent one.
type Kind string

const (
	Phone     Kind = "phone"
	Tablet    Kind = "tablet"
	Computer  Kind = "computer"
	TV        Kind = "tv"
	Speaker   Kind = "speaker"
	Printer   Kind = "printer"
	Camera    Kind = "camera"
	Console   Kind = "console"
	SmartHome Kind = "smart_home"
	Unknown   Kind = "unknown"
)

// Kinds is every value Kind can take, Unknown included, in display order.
var Kinds = []Kind{Phone, Tablet, Computer, TV, Speaker, Printer, Camera, Console, SmartHome, Unknown}

// Evidence is where a guess came from.
type Evidence string

const (
	HostnameRule Evidence = "hostname_rule"
	OUIVendor    Evidence = "oui_vendor"
	NoEvidence   Evidence = "none"
)

// Why a client is Unknown.
const (
	// UnknownLocallyAdministered: no hostname rule answered, and the MAC is
	// locally administered (usually randomised), so its vendor is not looked
	// up.
	UnknownLocallyAdministered = "locally_administered"
	// UnknownNoMatch: no hostname rule answered, and the MAC's prefix is not
	// in the curated vendor table.
	UnknownNoMatch = "no_match"
	// UnknownUnreadableMAC: no hostname rule answered, and the address is not
	// a 48-bit unicast MAC that names a vendor (malformed, a group address,
	// or all zeros), so there is no vendor to look up.
	UnknownUnreadableMAC = "unreadable_mac"
	// UnknownConflict: a hostname rule and the OUI vendor both answered, with
	// different kinds (RuleKind and VendorKind).
	UnknownConflict = "conflict"
)

// Guess is one classification and the evidence for it.
type Guess struct {
	Kind     Kind     `json:"kind"`
	Evidence Evidence `json:"evidence"`
	// Rule describes the hostname rule that matched, for example
	// `name contains "iphone"`: set for Evidence HostnameRule and for a
	// conflict.
	Rule string `json:"rule,omitempty"`
	// NameIgnored says why the reported name was not used although rules
	// matched it, for example `name has the accessory word "charger"`. The
	// guess, or the unknown, then rests on the MAC alone.
	NameIgnored string `json:"name_ignored,omitempty"`
	// OUI, Vendor and VendorNote describe the vendor match: the MAC prefix as
	// "AA:BB:CC", the organisation it is registered to as the IEEE listing
	// spells it, and why that vendor suggests its kind. Set for Evidence
	// OUIVendor, for a hostname guess the vendor agrees with, and for a
	// conflict.
	OUI        string `json:"oui,omitempty"`
	Vendor     string `json:"vendor,omitempty"`
	VendorNote string `json:"vendor_note,omitempty"`
	// UnknownReason is set when Kind is Unknown.
	UnknownReason string `json:"unknown_reason,omitempty"`
	// RuleKind and VendorKind are what each source suggested, set only for
	// UnknownConflict.
	RuleKind   Kind `json:"rule_kind,omitempty"`
	VendorKind Kind `json:"vendor_kind,omitempty"`
}

type hostnameRule struct {
	kind     Kind
	re       *regexp.Regexp
	says     string
	specific bool
}

// word matches x as a whole token: bounded by the ends of the name or by
// anything that is not a letter or digit ("Robins-Phone", not "Phonetic").
func word(x string) string { return `(?:^|[^a-z0-9])(?:` + x + `)(?:[^a-z0-9]|$)` }

// specific is a rule on a product, model or default name; generic on a plain word.
func specific(kind Kind, pattern, says string) hostnameRule {
	return hostnameRule{kind: kind, re: regexp.MustCompile(pattern), says: says, specific: true}
}

func generic(kind Kind, pattern, says string) hostnameRule {
	return hostnameRule{kind: kind, re: regexp.MustCompile(pattern), says: says}
}

// hostnameRules are matched against the lower-cased first label of the
// reported name. Within one strength the first match says what is shown; a
// specific rule is chosen over any generic one. Order specific rules from the
// narrower to the wider: a "Galaxy Tab" is a tablet before "galaxy" could
// suggest a phone, and a "Pixelbook" is never caught by the Pixel phone rule.
//
// Deliberately absent: Android's old default "android-<hex>" (phones, tablets
// and TV boxes all used it), a bare "switch" (network switches as well as
// Nintendo's), "cam" (a person's name as often as a camera), "watch", and a
// "tv" at the end of a word ("CCTV" is a camera).
var hostnameRules = []hostnameRule{
	specific(Tablet, `ipad`, `name contains "ipad"`),
	specific(Tablet, `galaxy-?tab`, `name contains "galaxy tab"`),
	specific(Tablet, `pixel-?tablet`, `name contains "pixel tablet"`),
	specific(Tablet, word(`kindle`), `name has the word "kindle"`),
	specific(Phone, `iphone`, `name contains "iphone"`),
	specific(Phone, word(`galaxy-?(?:s|a|m|note|z-?fold|z-?flip)-?\d{1,2}[a-z]*`), `name is a Galaxy phone model (S, A, M, Note, Z Fold, Z Flip)`),
	specific(Phone, word(`pixel-?\d{1,2}[a-z]*`), `name is a Pixel phone model`),
	specific(Phone, `oneplus`, `name contains "oneplus"`),
	specific(Computer, `^desktop-[a-z0-9]{7}$`, `name is a Windows default "DESKTOP-" name`),
	specific(Computer, `^laptop-[a-z0-9]{8}$`, `name is a Windows default "LAPTOP-" name`),
	specific(Computer, `macbook`, `name contains "macbook"`),
	specific(Computer, word(`imac|mac-?mini|mac-?studio|mac-?pro`), `name is a Mac model (iMac, Mac mini, Mac Studio, Mac Pro)`),
	specific(Computer, `chromebook|pixelbook|thinkpad`, `name contains "chromebook", "pixelbook" or "thinkpad"`),
	specific(Computer, `^raspberrypi$`, `name is Raspberry Pi OS's default "raspberrypi"`),
	specific(TV, `apple-?tv|chromecast|fire-?tv|fire-?stick|google-?tv|android-?tv|bravia|webos`, `name contains a TV or streamer name (Apple TV, Chromecast, Fire TV, Google TV, Android TV, Bravia, webOS)`),
	specific(TV, word(`roku`), `name has the word "roku"`),
	specific(Speaker, `homepod|sonos|google-?home|nest-?(?:mini|audio)|echo-?(?:dot|pop|studio|show)`, `name contains a speaker name (HomePod, Sonos, Google Home, Nest Mini or Audio, Echo)`),
	specific(Printer, `^br[nw][0-9a-f]{12}$`, `name is a Brother default "BRN"/"BRW" name`),
	specific(Printer, `^npi[0-9a-f]{6}$|^hp[0-9a-f]{6}$`, `name is an HP printer default "NPI"/"HP" name`),
	specific(Printer, `^epson[0-9a-f]{6}$`, `name is an Epson default "EPSON" name`),
	specific(Printer, `officejet|deskjet|laserjet|pixma`, `name contains a printer model line (OfficeJet, DeskJet, LaserJet, PIXMA)`),
	specific(Console, `xbox|playstation|nintendo|steam-?deck`, `name contains a console name (Xbox, PlayStation, Nintendo, Steam Deck)`),
	specific(Console, word(`ps[345]`), `name has the word "ps3", "ps4" or "ps5"`),
	specific(Camera, `ipcam|webcam|doorbell`, `name contains "ipcam", "webcam" or "doorbell"`),
	specific(SmartHome, `^esp(?:32|8266)?[-_][0-9a-f]{4,12}$|^espressif$`, `name is an Espressif default "ESP-" name`),
	specific(SmartHome, `tasmota|^shelly|^wled|philips-?hue|hue-?bridge|ecobee`, `name contains a smart-home firmware or product name (Tasmota, Shelly, WLED, Hue, ecobee)`),

	generic(Tablet, word(`tablet`), `name has the word "tablet"`),
	generic(Phone, word(`(?:smart)?phone`), `name has the word "phone"`),
	generic(Computer, word(`laptop|desktop|notebook|workstation|pc`), `name has the word "laptop", "desktop", "notebook", "workstation" or "pc"`),
	generic(TV, word(`(?:smart-?)?tv`), `name has the word "tv"`),
	generic(Speaker, word(`speaker`), `name has the word "speaker"`),
	generic(Printer, word(`printer`), `name has the word "printer"`),
	generic(Camera, word(`camera|cctv`), `name has the word "camera" or "cctv"`),
	generic(SmartHome, word(`thermostat`), `name has the word "thermostat"`),
}

// accessoryWords name something that goes with a device rather than the
// device: "iPad-Charger" is not an iPad, "TV-Backlight" is not a TV. Names put
// the thing itself last, so only a device word before the last accessory word
// is set aside: "Wall-Mount-IPCam" is still a camera, and so is
// "IPCam-Mount-IPCam". Such a name is not used for any kind but a smart-home
// device, which a plug, a bulb or a light strip on the network usually is
// ("shelly-plug"). A model name that carries one ("IPCam-Light-Pro") is set
// aside too: unknown is the safe side of a guess.
var accessoryWords = map[string]bool{
	"charger": true, "backlight": true, "light": true, "lights": true, "lamp": true, "bulb": true,
	"plug": true, "socket": true, "outlet": true, "strip": true, "dock": true, "stand": true,
	"mount": true, "remote": true, "keyboard": true, "mouse": true, "case": true,
}

// lastAccessory returns the last accessory word of a first label and where it
// starts, or -1. Words are the runs of letters and digits.
func lastAccessory(name string) (string, int) {
	word, at := "", -1
	for i := 0; i < len(name); {
		if !isAlnum(name[i]) {
			i++
			continue
		}
		j := i
		for j < len(name) && isAlnum(name[j]) {
			j++
		}
		if accessoryWords[name[i:j]] {
			word, at = name[i:j], i
		}
		i = j
	}
	return word, at
}

func isAlnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

// afterAccessory reports whether rule re names a device word that ends after
// the accessory word starting at at. The tail from that word on is matched
// again because a whole-word match takes the separator after it, which a
// later match needs as its start ("TV-Light-TV" finds only the first "tv").
func afterAccessory(re *regexp.Regexp, name string, at int) bool {
	for _, m := range re.FindAllStringIndex(name, -1) {
		if m[1] > at {
			return true
		}
	}
	return re.MatchString(name[at:])
}

// byName applies the hostname rules to a first label. It returns the rule
// that answered, or nil with ignored set when rules matched and the name is
// still not used.
func byName(name string) (rule *hostnameRule, ignored string) {
	accWord, accStart := lastAccessory(name)
	var pick *hostnameRule
	kinds := map[Kind]bool{}
	skipped := false
	for _, specificPass := range []bool{true, false} {
		for i := range hostnameRules {
			r := &hostnameRules[i]
			if r.specific != specificPass {
				continue
			}
			if !r.re.MatchString(name) {
				continue
			}
			if accStart >= 0 && r.kind != SmartHome && !afterAccessory(r.re, name, accStart) {
				skipped = true
				continue
			}
			if pick == nil {
				pick = r
			}
			kinds[r.kind] = true
		}
		if pick != nil {
			break
		}
	}
	switch {
	case len(kinds) > 1:
		names := make([]string, 0, len(kinds))
		for _, k := range Kinds {
			if kinds[k] {
				names = append(names, string(k))
			}
		}
		return nil, "name matches rules for more than one kind (" + strings.Join(names, ", ") + ")"
	case pick != nil:
		return pick, ""
	case skipped:
		return nil, `name has the accessory word "` + accWord + `"`
	}
	return nil, ""
}

// Classify guesses the kind of client from its reported hostname and MAC.
func Classify(hostname, mac string) Guess {
	rule, ignored := byName(firstLabel(hostname))
	prefix, readable := parseMAC(mac)
	globallyUnique := readable && prefix>>16&0x02 == 0
	var byVendor *vendorEntry
	if globallyUnique {
		byVendor = table()[prefix]
	}

	var g Guess
	switch {
	case rule != nil:
		g = Guess{Kind: rule.kind, Evidence: HostnameRule, Rule: rule.says}
	case byVendor != nil:
		g = Guess{Kind: byVendor.kind, Evidence: OUIVendor}
	case !readable:
		g = unknown(UnknownUnreadableMAC)
	case !globallyUnique:
		g = unknown(UnknownLocallyAdministered)
	default:
		g = unknown(UnknownNoMatch)
	}
	g.NameIgnored = ignored
	if byVendor != nil {
		g.OUI = fmt.Sprintf("%02X:%02X:%02X", byte(prefix>>16), byte(prefix>>8), byte(prefix))
		g.Vendor, g.VendorNote = byVendor.org, byVendor.note
		if rule != nil && rule.kind != byVendor.kind {
			g.Kind, g.Evidence, g.UnknownReason = Unknown, NoEvidence, UnknownConflict
			g.RuleKind, g.VendorKind = rule.kind, byVendor.kind
		}
	}
	return g
}

func unknown(reason string) Guess {
	return Guess{Kind: Unknown, Evidence: NoEvidence, UnknownReason: reason}
}

// firstLabel lower-cases the name, keeps its first DNS label and writes
// spaces and underscores as hyphens, so "Robins-iPhone.lan",
// "robins_iphone" and "Robins iPhone" all read "robins-iphone".
func firstLabel(hostname string) string {
	name := strings.ToLower(strings.TrimSpace(hostname))
	if i := strings.IndexByte(name, '.'); i >= 0 {
		name = name[:i]
	}
	return labelSeparators.Replace(name)
}

var labelSeparators = strings.NewReplacer(" ", "-", "_", "-")

// parseMAC returns the first three bytes of a 48-bit unicast MAC in any
// notation net.ParseMAC reads (colons, hyphens, Cisco dots), with surrounding
// space trimmed. A group (multicast) address and the all-zero address have no
// vendor device behind them and are refused, as is a 64-bit EUI.
func parseMAC(mac string) (uint32, bool) {
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 || hw[0]&0x01 != 0 {
		return 0, false
	}
	if string(hw) == "\x00\x00\x00\x00\x00\x00" {
		return 0, false
	}
	return uint32(hw[0])<<16 | uint32(hw[1])<<8 | uint32(hw[2]), true
}

//go:embed oui.txt
var ouiTable string

type vendorEntry struct {
	kind      Kind
	org, note string
}

// table parses oui.txt once. The file is generated and embedded at build time
// and a test parses it, so a malformed table is a build defect, not an input.
var table = sync.OnceValue(func() map[uint32]*vendorEntry {
	t, err := parseTable(ouiTable)
	if err != nil {
		panic("clienttype: embedded oui.txt: " + err.Error())
	}
	return t
})

func parseTable(text string) (map[uint32]*vendorEntry, error) {
	known := map[Kind]bool{}
	for _, k := range Kinds {
		known[k] = k != Unknown
	}
	out := map[uint32]*vendorEntry{}
	for n, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || !known[Kind(cols[0])] {
			return nil, fmt.Errorf("line %d: want kind, organisation, note, assignments", n+1)
		}
		v := &vendorEntry{kind: Kind(cols[0]), org: cols[1], note: cols[2]}
		for _, a := range strings.Split(cols[3], ",") {
			p, err := strconv.ParseUint(a, 16, 32)
			if len(a) != 6 || err != nil || p>>16&0x03 != 0 {
				return nil, fmt.Errorf("line %d: bad assignment %q", n+1, a)
			}
			if _, dup := out[uint32(p)]; dup {
				return nil, fmt.Errorf("line %d: assignment %s listed twice", n+1, a)
			}
			out[uint32(p)] = v
		}
	}
	return out, nil
}
