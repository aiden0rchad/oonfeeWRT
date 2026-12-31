package observability

import (
	"net"
	"regexp"
	"strings"
)

type WirelessAction string

const (
	WirelessConnect    WirelessAction = "connect"
	WirelessDisconnect WirelessAction = "disconnect"
	WirelessFT         WirelessAction = "fast_transition"
	WirelessRoam       WirelessAction = "roam"
)

type WirelessLog struct {
	Action WirelessAction
	MAC    string
	Iface  string
	// FastTransition is set on a connect hostapd logged with auth_alg=ft,
	// the only fast-transition mark a real 802.11r roam was seen to carry.
	FastTransition bool
}

var (
	macText = `[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2}){5}`
	// A station line is association evidence only when hostapd wrote it:
	// logd keeps the syslog tag in the message ("hostapd: phy0-ap0: ..."),
	// and the interface is the word after it (none on "hostapd: AP-STA-...").
	// An untagged line is accepted only behind an OpenWrt Wi-Fi interface
	// name (phyN-apN, wlanN[-N]). The station text must follow at once, so
	// another producer quoting a hostapd line is not evidence.
	stationPrefix = `^(?:hostapd(?:\[\d+\])?:\s+(?:([A-Za-z0-9_.-]{1,32}):\s+)?|(phy\d+-ap\d+|wlan\d+(?:-\d+)?):\s+)`
	connectLog    = regexp.MustCompile(stationPrefix + `(?:AP-STA-CONNECTED\s+(` + macText + `)|STA\s+(` + macText + `)\s+IEEE 802\.11:\s+associated)`)
	disconnectLog = regexp.MustCompile(stationPrefix + `(?:AP-STA-DISCONNECTED\s+(` + macText + `)|STA\s+(` + macText + `)\s+IEEE 802\.11:\s+disassociated)`)
	ftLog         = regexp.MustCompile(stationPrefix + `(?:(?i:\bFT\b|fast transition).*?(` + macText + `)|(` + macText + `).*?(?i:\bFT\b|fast transition))`)
	keyAddLog     = regexp.MustCompile(`^hostapd(?:\[\d+\])?:\s+([A-Za-z0-9_.-]{1,32}):\s+nl80211: kernel reports: key addition failed$`)
	ftAuth        = regexp.MustCompile(`\bauth_alg=ft\b`)
	secretValue   = regexp.MustCompile(`(?i)(["']?\b(?:password|passwd|passphrase|wpa_passphrase|psk|private_key|secret|token|authorization)\b["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^,\s}\]]+)`)
	bearerValue   = regexp.MustCompile(`(?i)\bbearer\s+\S+`)
	privateHeader = regexp.MustCompile(`(?i)-----BEGIN (?:OPENSSH |RSA |EC )?PRIVATE KEY-----`)
)

func SanitizeLogMessage(message string) string {
	if privateHeader.MatchString(message) {
		return "[redacted sensitive log line]"
	}
	message = secretValue.ReplaceAllString(message, "${1}[redacted]")
	return bearerValue.ReplaceAllString(message, "Bearer [redacted]")
}

func ParseWirelessLog(message string) (WirelessLog, bool) {
	for _, candidate := range []struct {
		action WirelessAction
		re     *regexp.Regexp
	}{
		{WirelessConnect, connectLog},
		{WirelessDisconnect, disconnectLog},
		{WirelessFT, ftLog},
	} {
		match := candidate.re.FindStringSubmatch(message)
		if match == nil {
			continue
		}
		parsed, err := net.ParseMAC(firstNonempty(match[3:]))
		if err != nil || len(parsed) != 6 {
			return WirelessLog{}, false
		}
		return WirelessLog{Action: candidate.action, MAC: strings.ToLower(parsed.String()), Iface: firstNonempty(match[1:3]),
			FastTransition: candidate.action == WirelessConnect && ftAuth.MatchString(message)}, true
	}
	return WirelessLog{}, false
}

// ParseKeyAdditionFailure returns the interface on which hostapd logged that
// the kernel refused an encryption key. The line names no client.
func ParseKeyAdditionFailure(message string) (string, bool) {
	match := keyAddLog.FindStringSubmatch(message)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// missingFTKeyLog is hostapd refusing a fast-transition attempt because it
// holds no key for it. It names neither the client nor the interface.
var missingFTKeyLog = regexp.MustCompile(`^hostapd(?:\[\d+\])?: FT: Unsupported KCK length 0$`)

// MissingFTKey reports whether message is that line.
func MissingFTKey(message string) bool { return missingFTKeyLog.MatchString(message) }

func firstNonempty(values []string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

type Association struct {
	DeviceID       int64
	Iface          string
	AtMS           uint64
	Connected      bool
	FastTransition bool
	// SinceMS is when the client attached here, followed live; it stays set
	// after the departure (AtMS), so a join elsewhere inside the attachment
	// is still a roam however late the departure was read. 0 when unknown.
	SinceMS uint64
	// restored marks state seeded from durable history after a controller
	// restart rather than followed live: only the roam window links it to a
	// connect elsewhere.
	restored bool
}

type AssociationEvent struct {
	Action        WirelessAction
	MAC           string
	From          *Association
	To            *Association
	IgnoredReason string
	// Repeat marks a connect or disconnect that leaves the client where it
	// already was: hostapd logs each association twice ("associated" and
	// AP-STA-CONNECTED) and each departure twice, so only the first changes
	// state.
	Repeat bool
	// AmendFast, on a repeat connect, says the attachment it repeats was a
	// fast transition, which the line that recorded it did not say.
	AmendFast bool
	// Late marks an ignored connect or disconnect (Action) from another
	// access point stamped before the client's current evidence: that
	// router's page was read after the other's. It changes no state here,
	// since the transitions already made cannot be redone, but it is still
	// evidence of where the client was at its time, which the history keeps
	// so a report can take both routers' lines in time order.
	Late bool
}

// AssociationCorrelator turns ordered per-client logs into connect,
// disconnect and roam transitions. Restore can seed it from the newest durable
// event after a controller restart.
type AssociationCorrelator struct {
	current      map[string]Association
	pendingFT    map[string]pendingFastTransition
	RoamWindowMS uint64
}

type pendingFastTransition struct {
	DeviceID int64
	AtMS     uint64
}

// DefaultRoamWindowMS is how soon after leaving one attachment a client must
// join another for the move to be a roam rather than a disconnect and a new
// connection. A client followed live that joins another attachment while
// still associated to the last roamed however long it stayed: hostapd logs
// the old access point's departure only later, on inactivity.
const DefaultRoamWindowMS = 30_000

func NewAssociationCorrelator() *AssociationCorrelator {
	return &AssociationCorrelator{current: map[string]Association{}, pendingFT: map[string]pendingFastTransition{}, RoamWindowMS: DefaultRoamWindowMS}
}

func (c *AssociationCorrelator) Clone() *AssociationCorrelator {
	clone := NewAssociationCorrelator()
	clone.RoamWindowMS = c.RoamWindowMS
	for mac, association := range c.current {
		clone.current[mac] = association
	}
	for mac, at := range c.pendingFT {
		clone.pendingFT[mac] = at
	}
	return clone
}

// MarkRestored marks every attachment as rebuilt from durable history after
// a controller restart rather than followed live: only the roam window links
// one to a connect elsewhere, since time the controller did not run may lie
// between.
func (c *AssociationCorrelator) MarkRestored() {
	for mac, association := range c.current {
		association.restored = true
		c.current[mac] = association
	}
}

// ResetDevice discards only correlation state produced by one router. A log
// gap, producer restart, or backward clock step makes that router's prior
// ordering unusable, but must not erase a client's newer attachment elsewhere.
func (c *AssociationCorrelator) ResetDevice(deviceID int64) {
	for mac, association := range c.current {
		if association.DeviceID == deviceID {
			delete(c.current, mac)
		}
	}
	for mac, pending := range c.pendingFT {
		if pending.DeviceID == deviceID {
			delete(c.pendingFT, mac)
		}
	}
}

func (c *AssociationCorrelator) Observe(deviceID int64, atMS uint64, log WirelessLog) (AssociationEvent, bool) {
	if c.current == nil {
		c.current = map[string]Association{}
	}
	if c.pendingFT == nil {
		c.pendingFT = map[string]pendingFastTransition{}
	}
	mac := strings.ToLower(log.MAC)
	if pending, ok := c.pendingFT[mac]; ok && atMS > pending.AtMS && atMS-pending.AtMS > c.RoamWindowMS {
		delete(c.pendingFT, mac)
	}
	previous, had := c.current[mac]
	// Routers' pages arrive one device at a time, so the old access point's
	// disconnect can be read before an earlier connect on the new one. That
	// connect is the roam the disconnect ended when it came while the client
	// was still attached there (make before break; hostapd logs the old
	// departure only later, on inactivity) or no more than a roam window
	// before the departure: the client is on the new access point from its
	// time, whichever page was read first.
	if had && atMS < previous.AtMS && log.Action == WirelessConnect && !previous.Connected &&
		previous.DeviceID != deviceID &&
		(previous.AtMS-atMS <= c.RoamWindowMS || (previous.SinceMS > 0 && atMS >= previous.SinceMS)) {
		next := Association{DeviceID: deviceID, Iface: log.Iface, AtMS: atMS, Connected: true, SinceMS: atMS}
		if log.FastTransition || c.pendingFastTransition(mac, deviceID, atMS) {
			next.FastTransition = true
		}
		delete(c.pendingFT, mac)
		c.current[mac] = next
		from := previous
		from.Connected = true
		return AssociationEvent{Action: WirelessRoam, MAC: mac, From: &from, To: &next}, true
	}
	if had && atMS < previous.AtMS {
		late := previous.DeviceID != deviceID && (log.Action == WirelessConnect || log.Action == WirelessDisconnect)
		event := AssociationEvent{MAC: mac, IgnoredReason: "older than current association evidence", Late: late}
		if late {
			event.Action = log.Action
		}
		return event, false
	}
	// Two lines at one millisecond from different attachments order nothing,
	// except a join after a departure: whichever page came first, that is
	// the roam.
	if had && atMS == previous.AtMS && !(log.Action == WirelessConnect && !previous.Connected) &&
		(previous.DeviceID != deviceID || (previous.Iface != "" && log.Iface != "" && previous.Iface != log.Iface)) {
		return AssociationEvent{MAC: mac, IgnoredReason: "same-timestamp attachment evidence is ambiguous"}, false
	}
	if had && log.Action == WirelessDisconnect && previous.Connected &&
		(previous.DeviceID != deviceID || (previous.Iface != "" && log.Iface != "" && previous.Iface != log.Iface)) {
		return AssociationEvent{MAC: mac, IgnoredReason: "disconnect came from a non-current attachment"}, false
	}
	switch log.Action {
	case WirelessFT:
		c.pendingFT[mac] = pendingFastTransition{DeviceID: deviceID, AtMS: atMS}
		return AssociationEvent{}, false
	case WirelessDisconnect:
		from := previous
		if !had {
			from = Association{DeviceID: deviceID, Iface: log.Iface, AtMS: atMS, Connected: false}
		}
		previous.AtMS, previous.Connected = atMS, false
		if log.Iface != "" {
			previous.Iface = log.Iface
		}
		if previous.DeviceID == 0 {
			previous.DeviceID = deviceID
		}
		c.current[mac] = previous
		repeat := had && !from.Connected && from.DeviceID == deviceID && (from.Iface == "" || log.Iface == "" || from.Iface == log.Iface)
		return AssociationEvent{Action: WirelessDisconnect, MAC: mac, From: &from, Repeat: repeat}, true
	case WirelessConnect:
		fast := log.FastTransition || c.pendingFastTransition(mac, deviceID, atMS)
		// The same attachment again (hostapd's "associated" then
		// AP-STA-CONNECTED): the client stays where it was, from the first
		// line's time; a later auth_alg=ft says that attachment was fast.
		if had && previous.Connected && previous.DeviceID == deviceID &&
			(previous.Iface == "" || log.Iface == "" || previous.Iface == log.Iface) {
			amend := fast && !previous.FastTransition
			if fast {
				previous.FastTransition = true
				delete(c.pendingFT, mac)
			}
			if previous.Iface == "" {
				previous.Iface = log.Iface
			}
			// A repeat is newer attachment evidence even when it adds no history row.
			previous.AtMS = atMS
			c.current[mac] = previous
			to := previous
			return AssociationEvent{Action: WirelessConnect, MAC: mac, To: &to, Repeat: true, AmendFast: amend}, true
		}
		next := Association{DeviceID: deviceID, Iface: log.Iface, AtMS: atMS, Connected: true, FastTransition: fast, SinceMS: atMS}
		delete(c.pendingFT, mac)
		c.current[mac] = next
		if had && (previous.DeviceID != next.DeviceID || previous.Iface != next.Iface) && atMS >= previous.AtMS &&
			((previous.Connected && !previous.restored) || atMS-previous.AtMS <= c.RoamWindowMS) {
			from := previous
			from.restored = false
			return AssociationEvent{Action: WirelessRoam, MAC: mac, From: &from, To: &next}, true
		}
		return AssociationEvent{Action: WirelessConnect, MAC: mac, To: &next}, true
	}
	return AssociationEvent{}, false
}

// pendingFastTransition reports an FT line from this device for the client
// within the roam window before atMS.
func (c *AssociationCorrelator) pendingFastTransition(mac string, deviceID int64, atMS uint64) bool {
	pending, ok := c.pendingFT[mac]
	return ok && pending.DeviceID == deviceID && atMS >= pending.AtMS && atMS-pending.AtMS <= c.RoamWindowMS
}
