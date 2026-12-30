package observability

import (
	"strings"
	"testing"
)

func TestParseWirelessLog(t *testing.T) {
	tests := []struct {
		message string
		action  WirelessAction
		iface   string
	}{
		{"phy0-ap1: AP-STA-CONNECTED AA:BB:CC:11:22:33", WirelessConnect, "phy0-ap1"},
		{"phy0-ap1: STA aa:bb:cc:11:22:33 IEEE 802.11: disassociated", WirelessDisconnect, "phy0-ap1"},
		{"phy1-ap1: FT authentication completed for STA aa:bb:cc:11:22:33", WirelessFT, "phy1-ap1"},
		{"hostapd: phy0-ap1: AP-STA-CONNECTED aa:bb:cc:11:22:33 auth_alg=ft", WirelessConnect, "phy0-ap1"},
		{"hostapd: AP-STA-DISCONNECTED aa:bb:cc:11:22:33", WirelessDisconnect, ""},
	}
	for _, tc := range tests {
		got, ok := ParseWirelessLog(tc.message)
		if !ok || got.Action != tc.action || got.Iface != tc.iface || got.MAC != "aa:bb:cc:11:22:33" {
			t.Fatalf("%q => %+v,%v", tc.message, got, ok)
		}
	}
	for _, message := range []string{
		"hostapd: driver initialized",
		// Another producer quoting a station line is not hostapd's evidence.
		"dnsmasq: AP-STA-DISCONNECTED aa:bb:cc:11:22:33",
		"logger: hostapd: phy0-ap1: AP-STA-CONNECTED aa:bb:cc:11:22:33",
		"netifd: phy0-ap1: STA aa:bb:cc:11:22:33 IEEE 802.11: associated",
		"dropbear: left session for aa:bb:cc:11:22:33 after FT",
	} {
		if got, ok := ParseWirelessLog(message); ok {
			t.Fatalf("%q parsed as a station event: %+v", message, got)
		}
	}
}

func TestAssociationCorrelatorConnectDisconnectRoam(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	connect, ok := c.Observe(1, 1_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
	if !ok || connect.Action != WirelessConnect || connect.To == nil {
		t.Fatalf("connect=%+v,%v", connect, ok)
	}
	disconnect, ok := c.Observe(1, 2_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"})
	if !ok || disconnect.Action != WirelessDisconnect || disconnect.From == nil {
		t.Fatalf("disconnect=%+v,%v", disconnect, ok)
	}
	c.Observe(2, 2_500, WirelessLog{Action: WirelessFT, MAC: mac, Iface: "phy1-ap0"})
	roam, ok := c.Observe(2, 3_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	if !ok || roam.Action != WirelessRoam || roam.From == nil || roam.To == nil ||
		roam.From.DeviceID != 1 || roam.To.DeviceID != 2 || !roam.To.FastTransition {
		t.Fatalf("roam=%+v,%v", roam, ok)
	}
}

// Followed live, a client that joins another access point while still
// associated to the first roamed, however long it stayed: the first one's
// departure is logged only later, on inactivity, and is then ignored.
func TestAssociationCorrelatorTakesMakeBeforeBreakAsARoam(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	c.Observe(1, 1_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
	roam, ok := c.Observe(2, 1_000+3_600_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	if !ok || roam.Action != WirelessRoam || roam.From.DeviceID != 1 || roam.To.DeviceID != 2 {
		t.Fatalf("roam=%+v,%v", roam, ok)
	}
	if late, ok := c.Observe(1, 1_000+3_900_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"}); ok || late.IgnoredReason == "" {
		t.Fatalf("late disconnect=%+v,%v", late, ok)
	}
	// Away for longer than the window after a logged disconnect: a new connection.
	c.Observe(2, 1_000+4_000_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy1-ap0"})
	back, _ := c.Observe(1, 1_000+4_000_000+DefaultRoamWindowMS+1, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
	if back.Action != WirelessConnect {
		t.Fatalf("back=%+v", back)
	}
}

// A real 802.11r roam (docs/evidence) logs "associated" and then
// AP-STA-CONNECTED auth_alg=ft: the first line is the roam, the second a
// repeat that says the roam was fast, once. The paired departure lines leave
// one disconnect.
func TestAssociationCorrelatorRepeatsAndLateFastTransition(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	line := func(device int64, at uint64, message string) (AssociationEvent, bool) {
		parsed, ok := ParseWirelessLog(message)
		if !ok {
			t.Fatalf("unparsed %q", message)
		}
		return c.Observe(device, at, parsed)
	}
	line(1, 1_000, "hostapd: phy0-ap0: AP-STA-CONNECTED "+mac)
	roam, _ := line(2, 10_000, "hostapd: phy1-ap0: STA "+mac+" IEEE 802.11: associated (aid 2)")
	if roam.Action != WirelessRoam || roam.Repeat || roam.To.FastTransition {
		t.Fatalf("roam=%+v", roam)
	}
	ft, _ := line(2, 10_050, "hostapd: phy1-ap0: AP-STA-CONNECTED "+mac+" auth_alg=ft")
	if !ft.Repeat || !ft.AmendFast || ft.To.AtMS != 10_050 || ft.To.SinceMS != 10_000 || !ft.To.FastTransition {
		t.Fatalf("ft=%+v", ft)
	}
	again, _ := line(2, 10_100, "hostapd: phy1-ap0: AP-STA-CONNECTED "+mac+" auth_alg=ft")
	if !again.Repeat || again.AmendFast {
		t.Fatalf("again=%+v", again)
	}
	left, _ := line(2, 20_000, "hostapd: phy1-ap0: AP-STA-DISCONNECTED "+mac)
	echo, _ := line(2, 20_001, "hostapd: phy1-ap0: STA "+mac+" IEEE 802.11: disassociated due to inactivity")
	if left.Action != WirelessDisconnect || left.Repeat || !echo.Repeat {
		t.Fatalf("left=%+v echo=%+v", left, echo)
	}
}

func TestAssociationCorrelatorRepeatOrdersABABounce(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	join := WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"}
	c.Observe(1, 1_000, join)
	repeat, ok := c.Observe(1, 201_000, join)
	if !ok || !repeat.Repeat || repeat.To.AtMS != 201_000 || repeat.To.SinceMS != 1_000 {
		t.Fatalf("repeat=%+v, ok=%v", repeat, ok)
	}
	if late, ok := c.Observe(2, 101_000, join); ok || !late.Late {
		t.Fatalf("older B join=%+v, ok=%v", late, ok)
	}
	if departure, ok := c.Observe(2, 401_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: join.Iface}); ok || departure.IgnoredReason == "" {
		t.Fatalf("B departure=%+v, ok=%v", departure, ok)
	}
	if current := c.current[mac]; current.DeviceID != 1 || !current.Connected || current.SinceMS != 1_000 {
		t.Fatalf("current=%+v", current)
	}
}

// An attachment rebuilt after a controller restart is linked to a connect
// elsewhere only within the roam window: the controller may not have run in
// between, so a later join is a fresh connect.
func TestAssociationCorrelatorDoesNotInventARoamAfterLongGap(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	c.Observe(1, 1, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
	c.MarkRestored()
	got, ok := c.Observe(2, c.RoamWindowMS+2, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	if !ok || got.Action != WirelessConnect || got.From != nil {
		t.Fatalf("got=%+v,%v", got, ok)
	}
}

// A join at the same millisecond as a departure from another access point is
// the roam whichever router's page is read first.
func TestAssociationCorrelatorSameMillisecondDepartureAndJoinIsARoam(t *testing.T) {
	mac := "aa:bb:cc:11:22:33"
	for _, joinFirst := range []bool{false, true} {
		c := NewAssociationCorrelator()
		c.Observe(1, 1_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
		leave := func() { c.Observe(1, 5_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"}) }
		join := func() (AssociationEvent, bool) {
			return c.Observe(2, 5_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
		}
		var got AssociationEvent
		var ok bool
		if joinFirst {
			got, ok = join()
			leave()
		} else {
			leave()
			got, ok = join()
		}
		if !ok || got.Action != WirelessRoam || got.From == nil || got.From.DeviceID != 1 {
			t.Fatalf("joinFirst=%v: got=%+v,%v", joinFirst, got, ok)
		}
	}
}

// Pages arrive one router at a time, so the old access point's disconnect
// can be read before the new one's earlier connect. Within the roam window
// that connect is the roam, from its own time; before the old attachment
// began, or on the same router, it stays older evidence and is ignored.
func TestAssociationCorrelatorTakesAnOvertakenConnectAsTheRoam(t *testing.T) {
	mac := "aa:bb:cc:11:22:33"
	setup := func() *AssociationCorrelator {
		c := NewAssociationCorrelator()
		c.Observe(1, 100_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
		if _, ok := c.Observe(1, 130_000, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"}); !ok {
			t.Fatal("disconnect not accepted")
		}
		return c
	}
	c := setup()
	roam, ok := c.Observe(2, 125_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	if !ok || roam.Action != WirelessRoam || roam.From.DeviceID != 1 || roam.To.DeviceID != 2 || roam.To.AtMS != 125_000 {
		t.Fatalf("overtaken connect=%+v,%v", roam, ok)
	}
	if c.current[mac].DeviceID != 2 || !c.current[mac].Connected {
		t.Fatalf("current=%+v", c.current[mac])
	}
	for _, tc := range []struct {
		device int64
		at     uint64
	}{{2, 130_000 - DefaultRoamWindowMS - 1}, {1, 125_000}} {
		c := setup()
		if got, ok := c.Observe(tc.device, tc.at, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"}); ok || got.IgnoredReason == "" {
			t.Fatalf("device %d at %d: %+v,%v", tc.device, tc.at, got, ok)
		}
	}
}

// Make before break: the client joins B at 200 s while still on A, and A
// logs its inactivity departure at 300 s. Whichever router's page is read
// first, the join is the roam from A at 200 s.
func TestAssociationCorrelatorMakeBeforeBreakInEitherPageOrder(t *testing.T) {
	mac := "aa:bb:cc:11:22:33"
	join := WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"}
	leave := WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"}
	for _, departureFirst := range []bool{false, true} {
		c := NewAssociationCorrelator()
		c.Observe(1, 100_000, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
		var roam AssociationEvent
		if departureFirst {
			if got, ok := c.Observe(1, 300_000, leave); !ok || got.Action != WirelessDisconnect {
				t.Fatalf("departure=%+v,%v", got, ok)
			}
			roam, _ = c.Observe(2, 200_000, join)
		} else {
			roam, _ = c.Observe(2, 200_000, join)
			if got, ok := c.Observe(1, 300_000, leave); ok || got.IgnoredReason == "" {
				t.Fatalf("late departure=%+v,%v", got, ok)
			}
		}
		if roam.Action != WirelessRoam || roam.From.DeviceID != 1 || roam.To.DeviceID != 2 || roam.To.AtMS != 200_000 {
			t.Fatalf("departureFirst=%v roam=%+v", departureFirst, roam)
		}
		if got := c.current[mac]; got.DeviceID != 2 || !got.Connected {
			t.Fatalf("departureFirst=%v current=%+v", departureFirst, got)
		}
	}
}

func TestAssociationCorrelatorCloneIsIndependent(t *testing.T) {
	original := NewAssociationCorrelator()
	original.Observe(1, 100, WirelessLog{Action: WirelessConnect, MAC: "aa:bb:cc:11:22:33", Iface: "phy0-ap0"})
	clone := original.Clone()
	clone.Observe(2, 200, WirelessLog{Action: WirelessConnect, MAC: "aa:bb:cc:11:22:33", Iface: "phy1-ap0"})
	if original.current["aa:bb:cc:11:22:33"].DeviceID != 1 {
		t.Fatal("clone mutated original")
	}
}

func TestAssociationCorrelatorIgnoresLateRowsWithoutRewindingState(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	if _, ok := c.Observe(2, 110, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"}); !ok {
		t.Fatal("newest connect was not emitted")
	}
	for _, log := range []WirelessLog{
		{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"},
		{Action: WirelessFT, MAC: mac, Iface: "phy0-ap0"},
		{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"},
	} {
		if event, ok := c.Observe(1, 105, log); ok || event.IgnoredReason == "" {
			t.Fatalf("late row emitted %+v", event)
		}
	}
	got := c.current[mac]
	if got.DeviceID != 2 || got.Iface != "phy1-ap0" || got.AtMS != 110 || !got.Connected {
		t.Fatalf("state rewound to %+v", got)
	}
	if _, ok := c.pendingFT[mac]; ok {
		t.Fatal("late FT marker was retained")
	}
}

func TestAssociationCorrelatorDoesNotBreakEqualTimestampTiesByArrival(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	c.Observe(2, 110_500, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	event, ok := c.Observe(1, 110_500, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy0-ap0"})
	if ok || event.IgnoredReason == "" {
		t.Fatalf("equal-timestamp conflict=%+v,%v", event, ok)
	}
	if got := c.current[mac]; got.DeviceID != 2 || got.Iface != "phy1-ap0" {
		t.Fatalf("tie rewound state to %+v", got)
	}
}

func TestAssociationCorrelatorIgnoresLateOldAPDisconnectAfterRoam(t *testing.T) {
	c := NewAssociationCorrelator()
	mac := "aa:bb:cc:11:22:33"
	c.Observe(2, 110, WirelessLog{Action: WirelessConnect, MAC: mac, Iface: "phy1-ap0"})
	event, ok := c.Observe(1, 120, WirelessLog{Action: WirelessDisconnect, MAC: mac, Iface: "phy0-ap0"})
	if ok || event.IgnoredReason == "" {
		t.Fatalf("old-AP disconnect=%+v,%v", event, ok)
	}
	if got := c.current[mac]; got.DeviceID != 2 || got.Iface != "phy1-ap0" || !got.Connected {
		t.Fatalf("old-AP disconnect rewound state to %+v", got)
	}
}

func TestSanitizeLogMessage(t *testing.T) {
	got := SanitizeLogMessage(`rpc password=hunter2 token:abc Authorization="Bearer secret"`)
	if got != `rpc password=[redacted] token:[redacted] Authorization=[redacted]` {
		t.Fatalf("got %q", got)
	}
	for _, input := range []string{
		`{"password":"sentinel-one","token":"sentinel-two","authorization":"sentinel-three"}`,
		`hostapd: wpa_passphrase=sentinel-four secret='sentinel-five'`,
		"-----BEGIN OPEN" + "SSH PRIVATE KEY-----",
		"-----BEGIN R" + "SA PRIVATE KEY-----",
	} {
		got := SanitizeLogMessage(input)
		if strings.Contains(got, "sentinel") || strings.Contains(got, "PRIVATE KEY") {
			t.Fatalf("sensitive input survived: %q", got)
		}
	}
	plain := "hostapd: key installation failed"
	if got := SanitizeLogMessage(plain); got != plain {
		t.Fatalf("diagnostic changed to %q", got)
	}
	if got := SanitizeLogMessage("-----BEGIN PRIVATE KEY-----"); got != "[redacted sensitive log line]" {
		t.Fatalf("private key line=%q", got)
	}
}
