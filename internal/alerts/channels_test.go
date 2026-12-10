package alerts

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const fixtureBotToken = "123456789:AAHfakeTokenForLocalFakeOnly_0123456789"

func strp(s string) *string { return &s }

func addChannel(t *testing.T, m *Manager, request ChannelRequest) ChannelView {
	t.Helper()
	view, err := m.SaveChannel(context.Background(), 0, request)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func ntfyChannel(name, server string) ChannelRequest {
	return ChannelRequest{Kind: ChannelNtfy, Name: name, Enabled: true, ServerURL: strp(server), Topic: strp("alerts")}
}

func telegramChannel(name string) ChannelRequest {
	return ChannelRequest{Kind: ChannelTelegram, Name: name, Enabled: true, Token: strp(fixtureBotToken), ChatID: strp("-1001234567890")}
}

// fireOfflineRule saves the fixture rule and ticks it pending; the caller's
// next tick, a minute later, fires it.
func fireOfflineRule(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := m.SaveRule(context.Background(), 0, ruleConfig(), identityOf("fixture-identity")); err != nil {
		t.Fatal(err)
	}
	mustTick(t, m)
}

func outcome(incident Incident, channel int64) string { return outcomeOf(incident, channel) }

// A channel whose server never answers holds up only its own notices: the
// webhook and another channel deliver the same event, under the same event
// ID, while it is still stuck, and its failure is recorded on it alone.
func TestADeadChannelNeverHoldsUpTheWebhookOrAnotherChannel(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	dead := addChannel(t, m, ntfyChannel("Dead ntfy", "https://ntfy.example.com"))
	live := addChannel(t, m, telegramChannel("Team chat"))
	fireOfflineRule(t, m)

	var mu sync.Mutex
	events := map[string]string{}
	stuck, release := make(chan struct{}), make(chan struct{})
	m.Send = func(_ context.Context, _, _ string, n Notification) error {
		mu.Lock()
		defer mu.Unlock()
		events["webhook"] = n.EventID
		return nil
	}
	m.SendChannel = func(sendCtx context.Context, target ChannelTarget, n Notification) error {
		if target.Kind == ChannelNtfy {
			close(stuck)
			select {
			case <-release:
			case <-sendCtx.Done():
			}
			return DeliveryError("The ntfy server answered HTTP 503.")
		}
		mu.Lock()
		defer mu.Unlock()
		events["telegram"] = n.EventID
		return nil
	}
	*now += 60
	e.ObservedAt = *now
	ticked := make(chan error, 1)
	go func() { ticked <- m.Tick(ctx) }()
	<-stuck
	deadline := time.Now().Add(2 * time.Second)
	for {
		list, err := m.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Incidents) == 1 && list.Incidents[0].DeliveryState == "sent" && outcome(list.Incidents[0], live.ID) == "sent" {
			if got := outcome(list.Incidents[0], dead.ID); got != "pending" {
				t.Fatalf("the stuck channel's state while stuck = %q", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the webhook and the live channel waited for the dead one: %+v", list.Incidents)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	if err := <-ticked; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if events["webhook"] != "oonfeewrt-alert-1-firing" || events["telegram"] != events["webhook"] {
		t.Fatalf("event IDs across outboxes: %v", events)
	}
	mu.Unlock()
	list, _ := m.List(ctx)
	if got := outcome(list.Incidents[0], dead.ID); got != "failed" {
		t.Fatalf("dead channel outcome = %q", got)
	}
	for _, c := range list.Channels {
		switch c.ID {
		case dead.ID:
			if c.LastError != "The ntfy server answered HTTP 503." || c.Queued != 1 {
				t.Fatalf("dead channel after its attempt: %+v", c)
			}
		case live.ID:
			if c.LastError != "" || c.Queued != 0 || c.LastSuccessAt == nil {
				t.Fatalf("live channel: %+v", c)
			}
		}
	}
	if list.Delivery.LastError != "" || list.Delivery.LastSuccessAt == nil {
		t.Fatalf("webhook status: %+v", list.Delivery)
	}
}

type webhookSend struct {
	At      int64
	EventID string
	Event   string
}

// webhookTrace runs one delivery scenario and returns every webhook send,
// with the webhook's final status and the incident's webhook state.
func webhookTrace(t *testing.T, withChannels bool, scenario func(m *Manager, e *Evidence, now *int64)) ([]webhookSend, string, string) {
	t.Helper()
	m, _, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	if withChannels {
		addChannel(t, m, ntfyChannel("Failing ntfy", "https://ntfy.example.com"))
		addChannel(t, m, telegramChannel("Failing chat"))
	}
	var sends []webhookSend
	m.Send = func(_ context.Context, _, _ string, n Notification) error {
		sends = append(sends, webhookSend{At: *now, EventID: n.EventID, Event: n.Event})
		return errors.New("HTTP 503")
	}
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		return DeliveryError("The ntfy server answered HTTP 503.")
	}
	fireOfflineRule(t, m)
	scenario(m, e, now)
	list, _ := m.List(ctx)
	return sends, list.Delivery.LastError, list.Incidents[0].DeliveryState
}

// The webhook's event ID, retry and expiry behaviour is the same with failing
// channels beside it as without them: the same sends at the same times, then
// the same final state.
func TestWebhookEventIDRetryAndExpiryAreUnchangedByChannels(t *testing.T) {
	scenarios := map[string]func(m *Manager, e *Evidence, now *int64){
		// A minute tick for 40 minutes: three attempts five minutes apart (the
		// claim lease), then the notice is dropped.
		"retry": func(m *Manager, e *Evidence, now *int64) {
			for range 40 {
				*now += 60
				e.ObservedAt = *now
				mustTick(t, m)
			}
		},
		// One failed attempt, then a controller gap longer than 30 minutes:
		// the notice expires unsent.
		"expiry": func(m *Manager, e *Evidence, now *int64) {
			*now += 60
			e.ObservedAt = *now
			mustTick(t, m)
			*now += 1801
			e.ObservedAt = *now
			mustTick(t, m)
		},
	}
	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			alone, aloneError, aloneState := webhookTrace(t, false, scenario)
			beside, besideError, besideState := webhookTrace(t, true, scenario)
			if !reflect.DeepEqual(alone, beside) || aloneError != besideError || aloneState != besideState {
				t.Fatalf("webhook alone %v %q %q; beside channels %v %q %q", alone, aloneError, aloneState, beside, besideError, besideState)
			}
			if aloneState != "failed" || aloneError != webhookFailure {
				t.Fatalf("final webhook state %q, error %q", aloneState, aloneError)
			}
			for _, send := range alone {
				if send.EventID != "oonfeewrt-alert-1-firing" || send.Event != "firing" {
					t.Fatalf("send %+v", send)
				}
			}
			start := int64(10060)
			want := map[string][]int64{"retry": {start, start + 300, start + 600}, "expiry": {start}}[name]
			var at []int64
			for _, send := range alone {
				at = append(at, send.At)
			}
			if !reflect.DeepEqual(at, want) {
				t.Fatalf("webhook send times %v, want %v", at, want)
			}
		})
	}
}

// Saving, renaming, disabling or deleting a channel and changing the
// private-ntfy setting send nothing. A save drops that channel's waiting
// notices only; the webhook's and the other channel's stay queued. A changed
// destination starts its status afresh and gets a new revision; a save that
// keeps it keeps its error and its revision.
func TestChannelWritesSendNothingAndTouchOnlyTheirOwnQueue(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	ntfy := addChannel(t, m, ntfyChannel("Phone", "https://ntfy.example.com"))
	chat := addChannel(t, m, telegramChannel("Team chat"))
	fireOfflineRule(t, m)
	m.Send = func(context.Context, string, string, Notification) error { return errors.New("HTTP 503") }
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error { return DeliveryError("down") }
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)

	m.Send = func(context.Context, string, string, Notification) error {
		t.Error("a channel write reached the webhook")
		return nil
	}
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		t.Error("a channel write sent a notification")
		return nil
	}
	renamed, err := m.SaveChannel(ctx, ntfy.ID, ChannelRequest{Name: "Phone (renamed)", Enabled: true, Topic: strp("other")})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Revision == ntfy.Revision {
		t.Fatal("a changed topic kept the channel's revision")
	}
	if same, err := m.SaveChannel(ctx, ntfy.ID, ChannelRequest{Name: "Phone", Enabled: true, Topic: strp("other")}); err != nil || same.Revision != renamed.Revision {
		t.Fatalf("a save to the same destination changed the revision: %v", err)
	}
	state, _ := repository.LoadAlertState(ctx)
	if len(state.Queue) != 1 || len(state.channel(chat.ID).Queue) != 1 || len(state.channel(ntfy.ID).Queue) != 0 {
		t.Fatalf("queues after saving one channel: webhook %d, chat %d, ntfy %d",
			len(state.Queue), len(state.channel(chat.ID).Queue), len(state.channel(ntfy.ID).Queue))
	}
	if got := outcome(state.Incidents[0], ntfy.ID); got != "cancelled" {
		t.Fatalf("saved channel's outcome = %q", got)
	}
	if st := state.channel(ntfy.ID).Status; st.LastAttemptAt != nil || st.LastError != "" {
		t.Fatalf("a new destination kept the old one's status: %+v", st)
	}
	if _, err := m.SaveChannel(ctx, chat.ID, ChannelRequest{Name: "Team chat", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if state, _ := repository.LoadAlertState(ctx); state.channel(chat.ID).Status.LastError == "" || state.channel(chat.ID).Status.LastAttemptAt == nil {
		t.Fatalf("turning a channel off cleared its status: %+v", state.channel(chat.ID).Status)
	}
	if _, _, err := m.SetPrivateNtfy(ctx, true, 1, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeleteChannel(ctx, ntfy.ID); err != nil {
		t.Fatal(err)
	}
	state, _ = repository.LoadAlertState(ctx)
	if len(state.Queue) != 1 || len(state.Channels) != 1 || len(state.Incidents[0].Channels) != 1 {
		t.Fatalf("after disable, setting and delete: %+v", state)
	}
}

// A below-plan notice refreshed in place onto a newer test keeps its old
// time but gets the new test's event ID. Refused for space in the same
// evaluation, it gives back the marker the refresh set, so the channel acts
// on that test once space returns; a notice the evaluation found keeps the
// rule's record as it is.
func TestARefreshedNoticeShedForSpaceGivesBackItsMarker(t *testing.T) {
	found := map[noticeKey]bool{{1, speedEventID(5, 1)}: true, {1, "oonfeewrt-alert-4-resolved"}: true}
	before := map[int64][]RuleChannel{7: {{Channel: 1, LastNotification: 9000, NotifiedSource: "job-1"}}}
	for _, tc := range []struct {
		eventID string
		want    string
	}{{speedEventID(5, 2), "job-1"}, {"oonfeewrt-alert-4-resolved", "job-2"}} {
		s := PersistentState{
			Rules: []RuleRecord{{Rule: Rule{ID: 7}, Channels: []RuleChannel{{Channel: 1, LastNotification: 9000, NotifiedSource: "job-2"}}}},
			Channels: []Channel{{ID: 1, Kind: ChannelNtfy, Queue: []QueuedDelivery{{Notification: Notification{EventID: tc.eventID,
				Event: "firing", At: 9000, Incident: Incident{ID: 5, RuleID: 7}}}}}},
		}
		if !(&Manager{}).shedChannelBytes(&s, before, found, 1) || len(s.Channels[0].Queue) != 0 {
			t.Fatalf("%s: nothing shed", tc.eventID)
		}
		if got := s.Rules[0].Channels[0].NotifiedSource; got != tc.want {
			t.Fatalf("%s: marker %q after the shed, want %q", tc.eventID, got, tc.want)
		}
	}
}

// A notice refused for space while it is being sent stops that send: it is
// recorded as failed, so it must not then be delivered. Sends of other
// notices go on.
func TestANoticeShedForSpaceStopsItsSendInProgress(t *testing.T) {
	shedCancelled, otherCancelled := false, false
	m := &Manager{inflight: map[string]*inflightSend{
		"shed":  {channel: 1, cancel: func() { shedCancelled = true }},
		"other": {channel: 2, cancel: func() { otherCancelled = true }},
	}}
	notice := func(claim string) QueuedDelivery {
		return QueuedDelivery{Claim: claim, ClaimedAt: 9000, Notification: Notification{EventID: "oonfeewrt-alert-1-firing", Event: "firing", At: 9000,
			Incident: Incident{ID: 1, RuleID: 1}}}
	}
	s := PersistentState{Channels: []Channel{{ID: 1, Kind: ChannelNtfy, Queue: []QueuedDelivery{notice("shed")}},
		{ID: 2, Kind: ChannelTelegram, Queue: []QueuedDelivery{notice("other")}}}}
	if !m.shedChannelBytes(&s, nil, map[noticeKey]bool{}, 1) || len(s.Channels[0].Queue)+len(s.Channels[1].Queue) != 1 {
		t.Fatalf("shed: %+v", s.Channels)
	}
	shed := "shed"
	if len(s.Channels[0].Queue) == 1 {
		shed = "other"
	}
	if !m.inflight[shed].withdrawn || (shed == "shed") != shedCancelled || (shed == "other") != otherCancelled {
		t.Fatalf("shed %s: withdrawn %v, cancelled %v/%v", shed, m.inflight[shed].withdrawn, shedCancelled, otherCancelled)
	}
	if len(m.withdrawing) != 1 {
		t.Fatalf("%d sends await the write's commit, want 1", len(m.withdrawing))
	}
}

// Refusing notices for space takes them from the longest channel queue
// first: a dead channel's backlog goes before a healthy channel's only
// notice, even one just as new, in either configuration order.
func TestADeadChannelsBacklogIsShedBeforeAHealthyChannelsNotice(t *testing.T) {
	notice := func(incident, at int64) QueuedDelivery {
		return QueuedDelivery{Notification: Notification{EventID: fmt.Sprintf("oonfeewrt-alert-%d-firing", incident), Event: "firing", At: at,
			Incident: Incident{ID: incident, RuleID: incident}}}
	}
	dead := Channel{ID: 1, Kind: ChannelNtfy, Queue: []QueuedDelivery{notice(1, 9000), notice(2, 9060), notice(3, 9120)}}
	healthy := Channel{ID: 2, Kind: ChannelTelegram, Queue: []QueuedDelivery{notice(3, 9120)}}
	for _, order := range [][]Channel{{dead, healthy}, {healthy, dead}} {
		s := PersistentState{Channels: make([]Channel, 0, 2)}
		for _, c := range order {
			c.Queue = append([]QueuedDelivery(nil), c.Queue...)
			s.Channels = append(s.Channels, c)
		}
		(&Manager{}).shedChannelBytes(&s, nil, map[noticeKey]bool{}, 1)
		if got := s.channel(2); len(got.Queue) != 1 || got.Status.LastError != "" {
			t.Fatalf("order %d first: the healthy channel lost its notice: %+v", order[0].ID, got)
		}
		if got := s.channel(1); len(got.Queue) != 2 || got.Status.LastError != channelStateFull {
			t.Fatalf("order %d first: the dead channel kept its backlog: %+v", order[0].ID, got)
		}
	}
}

// Among queues of equal length, a notice is refused from one that is already
// failing: an older failed push notice goes before a healthy channel's fresh
// one, in either configuration order.
func TestAFailingQueueIsShedBeforeAnEquallyLongHealthyOne(t *testing.T) {
	notice := func(incident, at int64, attempts int) QueuedDelivery {
		return QueuedDelivery{Notification: Notification{EventID: fmt.Sprintf("oonfeewrt-alert-%d-firing", incident), Event: "firing", At: at,
			Incident: Incident{ID: incident, RuleID: incident}}, Attempts: attempts}
	}
	dead := Channel{ID: 1, Kind: ChannelPush, Queue: []QueuedDelivery{notice(1, 9000, 1)}}
	healthy := Channel{ID: 2, Kind: ChannelNtfy, Queue: []QueuedDelivery{notice(2, 9300, 0)}}
	for _, order := range [][]Channel{{dead, healthy}, {healthy, dead}} {
		s := PersistentState{Channels: make([]Channel, 0, 2)}
		for _, c := range order {
			c.Queue = append([]QueuedDelivery(nil), c.Queue...)
			s.Channels = append(s.Channels, c)
		}
		(&Manager{}).shedChannelBytes(&s, nil, map[noticeKey]bool{}, 1)
		if got := s.channel(2); len(got.Queue) != 1 {
			t.Fatalf("order %d first: the healthy channel lost its fresh notice", order[0].ID)
		}
		if got := s.channel(1); len(got.Queue) != 0 {
			t.Fatalf("order %d first: the failing push kept its notice", order[0].ID)
		}
	}
}

// A portable restore removes every browser push subscription with its
// outcomes and clocks, so a browser removed after the backup was taken is
// not reachable from the restored controller; other channels stay, off.
func TestARestoreRemovesEveryPushSubscription(t *testing.T) {
	s := PersistentState{
		Channels: []Channel{
			{ID: 1, Kind: ChannelNtfy, Ciphertext: []byte("n"), Status: Delivery{Enabled: true}},
			{ID: 2, Kind: ChannelPush, Ciphertext: []byte("p"), EndpointID: "0123456789abcdef", Status: Delivery{Enabled: true}},
		},
		Incidents:   []Incident{{ID: 7, Channels: []ChannelOutcome{{Channel: 1, State: "sent"}, {Channel: 2, State: "failed"}}}},
		Rules:       []RuleRecord{{Rule: Rule{ID: 3}, Channels: []RuleChannel{{Channel: 1}, {Channel: 2}}}},
		PushRemoved: []PushRemoval{{Name: "Old", Host: "push.example.net", At: 1}},
	}
	PauseForRestore(&s)
	if len(s.Channels) != 1 || s.Channels[0].ID != 1 || s.Channels[0].Status.Enabled {
		t.Fatalf("channels after restore: %+v", s.Channels)
	}
	if len(s.Incidents[0].Channels) != 1 || s.Incidents[0].Channels[0].Channel != 1 || len(s.Rules[0].Channels) != 1 || s.Rules[0].Channels[0].Channel != 1 {
		t.Fatalf("push records kept: %+v %+v", s.Incidents[0].Channels, s.Rules[0].Channels)
	}
	if len(s.PushRemoved) != 0 {
		t.Fatalf("removals kept: %+v", s.PushRemoved)
	}
}

// A channel's configuration is never shed for space, so a new one is
// admitted only while every outbox's claim reserve, the webhook's included,
// stays free beside it. A refusal changes nothing.
func TestANewChannelNeverTakesTheRoomTheWebhooksClaimsNeed(t *testing.T) {
	for _, tc := range []struct {
		spare int
		ok    bool
	}{{100, false}, {3000, true}} {
		m, repository, _, _ := testManager(t)
		ctx := context.Background()
		url := "https://hooks.example.com/alerts"
		if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
			t.Fatal(err)
		}
		s, _ := repository.LoadAlertState(ctx)
		s.Incidents = []Incident{{ID: 1, RuleID: 1, State: "resolved", DeliveryState: "sent"}}
		base, _ := json.Marshal(s)
		target := MaxSavedStateBytes - 2*ClaimReserve - tc.spare
		s.Incidents[0].DeviceName = strings.Repeat("a", target-len(base))
		if err := repository.SaveAlertState(ctx, s); err != nil {
			t.Fatal(err)
		}
		_, err := m.SaveChannel(ctx, 0, ntfyChannel("Phone", "https://ntfy.example.com"))
		after, _ := repository.LoadAlertState(ctx)
		if tc.ok != (err == nil) || !tc.ok && (!errors.Is(err, ErrConflict) || len(after.Channels) != 0 || after.NextChannelID != 0) {
			t.Fatalf("%d bytes spare: %v, channels %+v", tc.spare, err, after.Channels)
		}
	}
}

// The push key pair is configuration too: the first PushKey near the bound
// is refused and stores nothing, rather than taking the webhook's claim room.
func TestThePushKeyNeverTakesTheRoomTheWebhooksClaimsNeed(t *testing.T) {
	for _, tc := range []struct {
		spare int
		ok    bool
	}{{100, false}, {1500, true}} {
		m, repository, _, _ := testManager(t)
		ctx := context.Background()
		url := "https://hooks.example.com/alerts"
		if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
			t.Fatal(err)
		}
		s, _ := repository.LoadAlertState(ctx)
		s.Incidents = []Incident{{ID: 1, RuleID: 1, State: "resolved", DeliveryState: "sent"}}
		base, _ := json.Marshal(s)
		target := MaxSavedStateBytes - ClaimReserve - tc.spare
		s.Incidents[0].DeviceName = strings.Repeat("a", target-len(base))
		if err := repository.SaveAlertState(ctx, s); err != nil {
			t.Fatal(err)
		}
		_, err := m.PushKey(ctx)
		after, _ := repository.LoadAlertState(ctx)
		if tc.ok != (err == nil) || !tc.ok && (!errors.Is(err, ErrConflict) || after.VAPIDPublicKey != "") {
			t.Fatalf("%d bytes spare: %v, key %q", tc.spare, err, after.VAPIDPublicKey)
		}
		if tc.ok {
			if encoded, _ := json.Marshal(after); len(encoded) > MaxSavedStateBytes-ClaimReserve {
				t.Fatalf("%d bytes spare: the key left %d bytes, less than one claim", tc.spare, MaxSavedStateBytes-len(encoded))
			}
		}
	}
}

// A saved channel's secrets live only in its ciphertext, sealed to its own ID
// and kind: the stored state holds no token, topic, chat ID or server path,
// and a ciphertext moved to another channel does not open.
func TestChannelSecretsAreSealedToTheirChannel(t *testing.T) {
	m, repository, _, _ := testManager(t)
	ctx := context.Background()
	a := addChannel(t, m, ChannelRequest{Kind: ChannelNtfy, Name: "A", Enabled: true, ServerURL: strp("https://ntfy.example.com/secret-base"),
		Topic: strp("secret_topic"), Token: strp("tk_secret_token")})
	b := addChannel(t, m, telegramChannel("B"))
	if a.Host != "ntfy.example.com" || b.Host != TelegramHost {
		t.Fatalf("hosts %q %q", a.Host, b.Host)
	}
	raw := string(repository.raw)
	for _, secret := range []string{"secret-base", "secret_topic", "tk_secret_token", fixtureBotToken, "-1001234567890"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("stored state holds %q", secret)
		}
	}
	state, _ := repository.LoadAlertState(ctx)
	moved := *state.channel(b.ID)
	moved.Ciphertext = state.channel(a.ID).Ciphertext
	if _, err := m.channelSecret(moved); err == nil {
		t.Fatal("a ciphertext moved to another channel opened")
	}
}

// D24: a private-address ntfy server needs the owner's setting, which is off
// by default and audited both ways. It never opens loopback, link-local,
// shared or reserved space, and it never changes the webhook's boundary.
func TestPrivateNtfySettingOpensPrivateServersToNtfyAlone(t *testing.T) {
	for _, tc := range []struct {
		url          string
		off, on      bool // accepted with the setting off / on
		offIsPrivate bool // refused off for being private, so the form can name the setting
	}{
		{"https://ntfy.sh", true, true, false},
		{"https://192.168.1.10", false, true, true},
		{"https://10.0.0.5:8443/ntfy", false, true, true},
		{"https://[fd00::5]", false, true, true},
		{"https://nas.local", false, true, true},
		{"https://127.0.0.1", false, false, false},
		{"https://169.254.169.254", false, false, false},
		{"https://100.64.0.1", false, false, false},
		{"https://[fe80::1]", false, false, false},
		{"https://localhost", false, false, false},
		// Forms that would carry a refused address, and the IPv6 metadata
		// address inside fc00::/7: refused under both settings, and never
		// blamed on the setting.
		{"https://[::7f00:1]", false, false, false},
		{"https://[::ffff:0:7f00:1]", false, false, false},
		{"https://[fd00:ec2::254]", false, false, false},
		{"https://[fec0::1]", false, false, false},
		{"https://[3fff::1]", false, false, false},
		// The retired 6bone range sits inside 2000::/3 but is no public space.
		{"https://[3ffe::1]", false, false, false},
		// Reserved space outside every public allocation, and the
		// deprecated 6to4 relay range: never public, never private.
		{"https://[4000::1]", false, false, false},
		{"https://[e000::1]", false, false, false},
		{"https://192.88.99.1", false, false, false},
		{"https://[2606:4700::1111]", true, true, false},
		{"http://ntfy.sh", false, false, false},
	} {
		_, offErr := ValidateNtfyURL(tc.url, false)
		_, onErr := ValidateNtfyURL(tc.url, true)
		if (offErr == nil) != tc.off || (onErr == nil) != tc.on || errors.Is(offErr, ErrPrivateNtfyOff) != tc.offIsPrivate {
			t.Errorf("%s: off %v, on %v", tc.url, offErr, onErr)
		}
	}

	m, repository, _, _ := testManager(t)
	ctx := context.Background()
	if list, _ := m.List(ctx); list.PrivateNtfy.Allowed {
		t.Fatal("private ntfy is on by default")
	}
	if _, err := m.SaveChannel(ctx, 0, ntfyChannel("NAS", "https://192.168.1.10")); !errors.Is(err, ErrPrivateNtfyOff) {
		t.Fatalf("private server with the setting off: %v", err)
	}
	view, changed, err := m.SetPrivateNtfy(ctx, true, 7, "owner")
	if err != nil || !changed || !view.Allowed || view.ChangedBy != "owner" || view.ChangedAt == nil {
		t.Fatalf("enable: %+v %v %v", view, changed, err)
	}
	if _, _, err := m.SetPrivateNtfy(ctx, true, 7, "owner"); err != nil {
		t.Fatal(err)
	}
	nas := addChannel(t, m, ntfyChannel("NAS", "https://192.168.1.10"))
	private := "https://192.168.1.10/hook"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &private}); err == nil {
		t.Fatal("the private-ntfy setting opened the webhook to a private address")
	}
	if _, _, err := m.SetPrivateNtfy(ctx, false, 7, "owner"); err != nil {
		t.Fatal(err)
	}
	if len(repository.audits) != 2 {
		t.Fatalf("audits = %+v, want one per change", repository.audits)
	}
	enable, disable := repository.audits[0], repository.audits[1]
	if enable.Event != "alert_private_ntfy.enable" || enable.Severity != "warning" || enable.Detail["allowed"] != true ||
		enable.Detail["actor_username"] != "owner" || enable.Detail["scope"] != PrivateNtfyScope ||
		disable.Event != "alert_private_ntfy.disable" || disable.Detail["allowed"] != false ||
		!reflect.DeepEqual(disable.Detail["ntfy_hosts"], []string{"192.168.1.10"}) {
		t.Fatalf("audit records: %+v", repository.audits)
	}
	// A stored private server stays stored when the setting goes off; each
	// send applies the setting in force, so the next send is refused.
	var target ChannelTarget
	m.SendChannel = func(_ context.Context, got ChannelTarget, _ Notification) error {
		target = got
		return nil
	}
	if err := m.TestChannel(ctx, nas.ID); err != nil {
		t.Fatal(err)
	}
	if target.AllowPrivate || target.ServerURL != "https://192.168.1.10" {
		t.Fatalf("target after the setting went off: %+v", target)
	}
	err = DefaultChannelTransport().Send(ctx, target, Notification{Event: "test", At: 1})
	if err == nil || !strings.Contains(err.Error(), "private ntfy servers are off") {
		t.Fatalf("send to a private server with the setting off: %v", err)
	}
}

// fakeResolver answers every name with the addresses given for it.
type fakeResolver map[string][]netip.Addr

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if answers, ok := r[host]; ok {
		return answers, nil
	}
	return nil, errors.New("no such host")
}

// fakeServer is a local HTTPS server holding a certificate for host, and a
// transport that resolves host to address and connects to the server
// whatever address the transport dials, recording each one.
type fakeServer struct {
	transport ChannelTransport
	mu        sync.Mutex
	dialed    []string
	requests  []*http.Request
	bodies    [][]byte
}

func newFakeServer(t *testing.T, host string, address string, handler func(http.ResponseWriter, *http.Request, []byte)) *fakeServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		template.DNSNames, template.IPAddresses = nil, []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		handler(w, r, body)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	f.transport = ChannelTransport{
		Resolver: fakeResolver{host: {netip.MustParseAddr(address)}},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			f.mu.Lock()
			f.dialed = append(f.dialed, addr)
			f.mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, network, server.Listener.Addr().String())
		},
		RootCAs: roots,
	}
	return f
}

func incidentNotice(event, urgency string) Notification {
	value := 182.5
	resolved := int64(1_700_000_600)
	incident := Incident{ID: 7, RuleID: 2, RuleName: `WAN <slow> & "lossy"`, DeviceID: 1, DeviceName: "Router <1>",
		Condition: "wan_latency", Category: CategoryInternet, Urgency: urgency, State: "firing", StartedAt: 1_700_000_000, Value: &value}
	if event == "resolved" {
		incident.State, incident.ResolvedAt = "resolved", &resolved
	}
	return Notification{EventID: "oonfeewrt-alert-7-" + event, Event: event, At: 1_700_000_000, Incident: incident}
}

// The ntfy channel speaks ntfy's JSON publishing format: a POST of
// {topic, title, message, priority, tags} to the server root (under any base
// path), the access token as a bearer token, and urgency mapped onto ntfy's
// 1-5 priority scale.
func TestNtfyChannelAgainstAFakeServer(t *testing.T) {
	type publish struct {
		Topic    string   `json:"topic"`
		Title    string   `json:"title"`
		Message  string   `json:"message"`
		Priority int      `json:"priority"`
		Tags     []string `json:"tags"`
	}
	status := http.StatusOK
	fake := newFakeServer(t, "ntfy.example.org", "203.0.114.10", func(w http.ResponseWriter, r *http.Request, body []byte) {
		if status == http.StatusFound {
			http.Redirect(w, r, "https://elsewhere.example/", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, `{"id":"fake1","time":1700000000,"event":"message","topic":"alerts"}`)
	})
	// 203.0.114.10 is ordinary public space; the resolver's answer is what the
	// transport must dial.
	target := ChannelTarget{Kind: ChannelNtfy, ServerURL: "https://ntfy.example.org/base", Topic: "alerts", Token: "tk_local_fake"}
	for _, tc := range []struct {
		notice   Notification
		priority int
		tag      string
	}{
		{incidentNotice("firing", UrgencyCritical), 5, "rotating_light"},
		{incidentNotice("firing", UrgencyWarning), 4, "warning"},
		{incidentNotice("firing", UrgencyInfo), 3, "information_source"},
		{incidentNotice("firing", "future-urgency"), 5, "rotating_light"},
		{incidentNotice("resolved", UrgencyCritical), 2, "white_check_mark"},
		{Notification{EventID: "oonfeewrt-test-x", Event: "test", At: 1_700_000_000}, 3, "test_tube"},
	} {
		if err := fake.transport.Send(context.Background(), target, tc.notice); err != nil {
			t.Fatalf("%s/%s: %v", tc.notice.Event, tc.notice.Incident.Urgency, err)
		}
		r, body := fake.requests[len(fake.requests)-1], fake.bodies[len(fake.bodies)-1]
		var got publish
		decoder := json.NewDecoder(strings.NewReader(string(body)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&got); err != nil {
			t.Fatalf("body %s: %v", body, err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/base/" || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("Authorization") != "Bearer tk_local_fake" || r.Host != "ntfy.example.org" {
			t.Fatalf("request %s %s host %q headers %v", r.Method, r.URL.Path, r.Host, r.Header)
		}
		if got.Topic != "alerts" || got.Priority != tc.priority || !reflect.DeepEqual(got.Tags, []string{tc.tag}) || got.Title == "" || got.Message == "" {
			t.Fatalf("%s/%s published %+v", tc.notice.Event, tc.notice.Incident.Urgency, got)
		}
	}
	last := fake.bodies[0]
	if !strings.Contains(string(last), `WAN \u003cslow\u003e \u0026 \"lossy\"`) || !strings.Contains(string(last), "182 ms") {
		t.Fatalf("critical notice body %s", last)
	}
	for _, addr := range fake.dialed {
		if addr != "203.0.114.10:443" {
			t.Fatalf("dialed %q, not the checked address", addr)
		}
	}
	// No token, no Authorization header.
	if err := fake.transport.Send(context.Background(), ChannelTarget{Kind: ChannelNtfy, ServerURL: "https://ntfy.example.org", Topic: "alerts"}, incidentNotice("firing", UrgencyInfo)); err != nil {
		t.Fatal(err)
	}
	if r := fake.requests[len(fake.requests)-1]; r.Header.Get("Authorization") != "" || r.URL.Path != "/" {
		t.Fatalf("tokenless request %s %v", r.URL.Path, r.Header)
	}
	for code, want := range map[int]string{
		http.StatusForbidden:       "refused the request (HTTP 403)",
		http.StatusTooManyRequests: "rate-limiting",
		http.StatusFound:           "answered HTTP 302",
		http.StatusBadGateway:      "answered HTTP 502",
	} {
		status = code
		before := len(fake.requests)
		err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyCritical))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "tk_local_fake") || strings.Contains(err.Error(), "alerts") {
			t.Fatalf("HTTP %d: %v", code, err)
		}
		if len(fake.requests) != before+1 {
			t.Fatalf("HTTP %d: %d requests, redirects must not be followed", code, len(fake.requests)-before)
		}
	}
}

// telegramHTMLProblem checks text as Telegram's HTML parse mode reads it:
// only the tags we use, and only the four named entities Telegram supports.
func telegramHTMLProblem(text string) string {
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '<':
			end := strings.IndexByte(text[i:], '>')
			if end < 0 {
				return "unclosed <"
			}
			if tag := text[i : i+end+1]; tag != "<b>" && tag != "</b>" {
				return "unsupported tag " + tag
			}
		case '>':
			if i == 0 || !strings.HasSuffix(text[:i+1], "<b>") && !strings.HasSuffix(text[:i+1], "</b>") {
				return "bare >"
			}
		case '&':
			ok := false
			for _, entity := range []string{"&lt;", "&gt;", "&amp;", "&quot;"} {
				ok = ok || strings.HasPrefix(text[i:], entity)
			}
			if !ok {
				return "unsupported entity at " + text[i:]
			}
		}
	}
	return ""
}

// The Telegram channel speaks the Bot API: a POST of sendMessage JSON to
// /bot<token>/sendMessage on api.telegram.org, HTML parse mode with every
// <, > and & of the incident text escaped, a numeric chat ID as a number and
// a @channel as a string, and Telegram's own refusal reason without the token
// or chat ID.
func TestTelegramChannelAgainstAFakeBotAPI(t *testing.T) {
	type sendMessage struct {
		ChatID      json.RawMessage `json:"chat_id"`
		Text        string          `json:"text"`
		ParseMode   string          `json:"parse_mode"`
		LinkPreview struct {
			IsDisabled bool `json:"is_disabled"`
		} `json:"link_preview_options"`
	}
	reply := func(w http.ResponseWriter, _ *http.Request, body []byte) {
		var got sendMessage
		if json.Unmarshal(body, &got) != nil || got.ParseMode != "HTML" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: message text is empty"}`)
			return
		}
		if problem := telegramHTMLProblem(got.Text); problem != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: %s"}`, problem)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-1001234567890},"date":1700000000}}`)
	}
	handler := reply
	fake := newFakeServer(t, TelegramHost, "149.154.167.220", func(w http.ResponseWriter, r *http.Request, body []byte) { handler(w, r, body) })
	target := ChannelTarget{Kind: ChannelTelegram, Token: fixtureBotToken, ChatID: "-1001234567890"}
	if err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyCritical)); err != nil {
		t.Fatal(err)
	}
	r := fake.requests[0]
	if r.Method != http.MethodPost || r.URL.Path != "/bot"+fixtureBotToken+"/sendMessage" || r.Host != TelegramHost ||
		r.Header.Get("Content-Type") != "application/json" || fake.dialed[0] != "149.154.167.220:443" {
		t.Fatalf("request %s %s host %q dialed %v", r.Method, r.URL.Path, r.Host, fake.dialed)
	}
	var got sendMessage
	if err := json.Unmarshal(fake.bodies[0], &got); err != nil {
		t.Fatal(err)
	}
	if string(got.ChatID) != "-1001234567890" || !got.LinkPreview.IsDisabled {
		t.Fatalf("chat_id %s, preview %+v", got.ChatID, got.LinkPreview)
	}
	if !strings.HasPrefix(got.Text, "<b>Critical: WAN &lt;slow&gt; &amp; \"lossy\"</b>\n") ||
		!strings.Contains(html.UnescapeString(got.Text), "High WAN latency on Router <1>: 182 ms") {
		t.Fatalf("text %q", got.Text)
	}
	if err := fake.transport.Send(context.Background(), ChannelTarget{Kind: ChannelTelegram, Token: fixtureBotToken, ChatID: "@alerts_channel"},
		incidentNotice("resolved", UrgencyWarning)); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(fake.bodies[1], &got)
	if string(got.ChatID) != `"@alerts_channel"` || !strings.HasPrefix(got.Text, "<b>Recovered: ") {
		t.Fatalf("channel chat_id %s, text %q", got.ChatID, got.Text)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusForbidden, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, "Telegram said: Forbidden: bot was blocked by the user"},
		{http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: chat -1001234567890 not found"}`, "Telegram said: Bad Request: chat [chat] not found"},
		{http.StatusUnauthorized, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, "rejected the bot token"},
		{http.StatusOK, `{"ok":false}`, "did not confirm"},
	} {
		handler = func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprint(w, tc.body)
		}
		err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyCritical))
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), fixtureBotToken) || strings.Contains(err.Error(), "-1001234567890") {
			t.Fatalf("HTTP %d: %v", tc.status, err)
		}
	}
	// Telegram stays public-only whatever the private-ntfy setting: a private
	// answer for api.telegram.org is refused before any connection.
	private := newFakeServer(t, TelegramHost, "192.168.1.5", reply)
	target.AllowPrivate = true
	if err := private.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyCritical)); err == nil || len(private.dialed) != 0 {
		t.Fatalf("private Telegram answer: %v, dialed %v", err, private.dialed)
	}
}

// At send time an ntfy name that resolves to a private address is refused
// before any connection unless the setting is on, and with it on a mixed
// answer that includes loopback is still refused whole.
func TestNtfySendChecksEveryDNSAnswerAgainstTheSetting(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		_, _ = fmt.Fprint(w, `{"id":"fake2","time":1700000000,"event":"message","topic":"alerts"}`)
	}
	fake := newFakeServer(t, "ntfy.home.example", "192.168.1.20", ok)
	target := ChannelTarget{Kind: ChannelNtfy, ServerURL: "https://ntfy.home.example", Topic: "alerts"}
	err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo))
	if err == nil || !strings.Contains(err.Error(), "private ntfy servers are off") || len(fake.dialed) != 0 {
		t.Fatalf("setting off: %v, dialed %v", err, fake.dialed)
	}
	target.AllowPrivate = true
	if err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo)); err != nil || len(fake.dialed) != 1 {
		t.Fatalf("setting on: %v, dialed %v", err, fake.dialed)
	}
	fake.transport.Resolver = fakeResolver{"ntfy.home.example": {netip.MustParseAddr("192.168.1.20"), netip.MustParseAddr("127.0.0.1")}}
	err = fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo))
	if err == nil || !strings.Contains(err.Error(), "never allowed") || len(fake.dialed) != 1 {
		t.Fatalf("mixed answer: %v, dialed %v", err, fake.dialed)
	}
	// The same reserved forms in DNS answers, under each setting: refused
	// whole, before any connection.
	for _, tc := range []struct {
		allow  bool
		answer string
	}{{false, "::7f00:1"}, {true, "::7f00:1"}, {true, "fd00:ec2::254"}, {false, "fd00:ec2::254"}, {true, "::ffff:0:a00:1"},
		{false, "4000::1"}, {true, "4000::1"}, {false, "192.88.99.1"}, {true, "192.88.99.1"}, {false, "3ffe::1"}, {true, "3ffe::1"}} {
		target.AllowPrivate = tc.allow
		fake.transport.Resolver = fakeResolver{"ntfy.home.example": {netip.MustParseAddr("192.168.1.20"), netip.MustParseAddr(tc.answer)}}
		err = fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo))
		if err == nil || !strings.Contains(err.Error(), "never allowed") || len(fake.dialed) != 1 {
			t.Fatalf("answer %s with the setting %v: %v, dialed %v", tc.answer, tc.allow, err, fake.dialed)
		}
	}
}

// pausingResolver holds its first lookup until release is closed, so a test
// can commit a write between a send's start and its request.
type pausingResolver struct {
	inner   fakeResolver
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *pausingResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.once.Do(func() {
		close(r.entered)
		<-r.release
	})
	return r.inner.LookupNetIP(ctx, network, host)
}

// A test send is in flight like a claimed notice: blocking private ntfy
// servers while it waits to dispatch stops it, and no request reaches the
// server. A .local name needs the setting whatever its answers are, so it is
// stopped even when they are public. Queued sends pass the same gate.
func TestBlockingPrivateNtfyStopsATestSendBeforeItsRequest(t *testing.T) {
	for _, tc := range []struct{ host, answer string }{{"ntfy.home.example", "192.168.1.20"}, {"nas.local", "203.0.114.20"}} {
		t.Run(tc.host, func(t *testing.T) {
			m, _, _, _ := testManager(t)
			ctx := context.Background()
			ack := func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				_, _ = fmt.Fprint(w, `{"id":"fake3","time":1700000000,"event":"message","topic":"alerts"}`)
			}
			fake := newFakeServer(t, tc.host, tc.answer, ack)
			resolver := &pausingResolver{inner: fakeResolver{tc.host: {netip.MustParseAddr(tc.answer)}},
				entered: make(chan struct{}), release: make(chan struct{})}
			fake.transport.Resolver = resolver
			m.SendChannel = fake.transport.Send
			if _, _, err := m.SetPrivateNtfy(ctx, true, 7, "owner"); err != nil {
				t.Fatal(err)
			}
			nas := addChannel(t, m, ntfyChannel("NAS", "https://"+tc.host))
			done := make(chan error, 1)
			go func() { done <- m.TestChannel(ctx, nas.ID) }()
			<-resolver.entered
			if _, _, err := m.SetPrivateNtfy(ctx, false, 7, "owner"); err != nil {
				t.Fatal(err)
			}
			close(resolver.release)
			err := <-done
			if err == nil || !strings.Contains(err.Error(), "turned off before the notice was sent") || len(fake.dialed) != 0 || len(fake.requests) != 0 {
				t.Fatalf("test send after the block: %v, dialed %v, %d requests", err, fake.dialed, len(fake.requests))
			}
		})
	}
}

// Every outbox keeps its own cooldown clock. The webhook's moves only when
// the webhook queues, as in f876ba4; a failing ntfy channel's requeue moves
// neither the webhook's clock nor a healthy Telegram channel's, so the next
// firing still reaches both; and a channel-only installation still cools
// down.
func TestEveryOutboxKeepsItsOwnCooldownClock(t *testing.T) {
	e := Evidence{Known: true, Value: 40, ObservedAt: 1300, Source: "job-2", Sequence: 2, ValidUntilMS: 99_000_000}
	on := Delivery{Enabled: true, Configured: true}
	s := PersistentState{Delivery: on,
		Channels: []Channel{{ID: 1, Kind: ChannelNtfy, Status: on}, {ID: 2, Kind: ChannelTelegram, Status: on}},
		Incidents: []Incident{{ID: 5, RuleID: 1, Condition: SpeedBelowPlan, State: "firing", StartedAt: 1000, DeliveryState: "sent",
			Channels: []ChannelOutcome{{Channel: 1, State: "failed"}, {Channel: 2, State: "sent"}}}}}
	r := RuleRecord{Rule: Rule{Config: Config{Condition: SpeedBelowPlan, CooldownSeconds: 600}, ID: 1},
		IncidentID: 5, LastNotification: 1000, NotifiedSource: "job-1",
		Channels: []RuleChannel{{Channel: 1, LastNotification: 1000, NotifiedSource: "job-1"}, {Channel: 2, LastNotification: 1000, NotifiedSource: "job-1"}}}
	// A newer test confirms the breach: only the failed ntfy channel requeues.
	refreshSpeedNotice(&s, &r, e, 1300)
	if len(s.Channels[0].Queue) != 1 || len(s.Channels[1].Queue) != 0 || len(s.Queue) != 0 ||
		r.lastNotification(0) != 1000 || r.lastNotification(1) != 1300 || r.lastNotification(2) != 1000 {
		t.Fatalf("after the ntfy requeue: clocks %d/%d/%d, queues %d/%d/%d", r.lastNotification(0), r.lastNotification(1),
			r.lastNotification(2), len(s.Queue), len(s.Channels[0].Queue), len(s.Channels[1].Queue))
	}
	s.Channels[0].Queue = nil
	// A new breach after the webhook's and Telegram's cooldowns but inside
	// ntfy's: the webhook and Telegram send, ntfy cools down.
	s.NextIncidentID = 6
	next := Incident{ID: 6, RuleID: 1, Condition: SpeedBelowPlan, State: "firing", StartedAt: 1650, DeliveryState: "not_configured"}
	e.Sequence, e.ObservedAt = 3, 1650
	queueFiring(&s, &r, &next, e, 1650)
	if next.DeliveryState != "pending" || outcomeOf(next, 1) != "cooldown" || outcomeOf(next, 2) != "pending" ||
		len(s.Queue) != 1 || len(s.Channels[0].Queue) != 0 || len(s.Channels[1].Queue) != 1 ||
		r.lastNotification(0) != 1650 || r.lastNotification(1) != 1300 || r.lastNotification(2) != 1650 {
		t.Fatalf("second breach: webhook %q, ntfy %q, Telegram %q, clocks %d/%d/%d", next.DeliveryState, outcomeOf(next, 1),
			outcomeOf(next, 2), r.lastNotification(0), r.lastNotification(1), r.lastNotification(2))
	}
	// With the webhook off, a channel firing starts that channel's clock, and
	// the next firing inside it cools down; the webhook's clock stays unset.
	s = PersistentState{Channels: []Channel{{ID: 1, Kind: ChannelNtfy, Status: on}}}
	device := RuleRecord{Rule: Rule{Config: Config{Condition: "device_offline", CooldownSeconds: 600}, ID: 2}}
	for _, at := range []int64{2000, 2100} {
		incident := Incident{ID: at, RuleID: 2, Condition: "device_offline", State: "firing", StartedAt: at, DeliveryState: "not_configured"}
		queueFiring(&s, &device, &incident, Evidence{}, at)
		want := map[int64]string{2000: "pending", 2100: "cooldown"}[at]
		if outcomeOf(incident, 1) != want || incident.DeliveryState != "not_configured" || device.LastNotification != 0 || device.lastNotification(1) != 2000 {
			t.Fatalf("channel-only firing at %d: %q, clocks %d/%d", at, outcomeOf(incident, 1), device.LastNotification, device.lastNotification(1))
		}
	}
}

// A channel acting on a confirming test never uses up the webhook's turn on
// it: with the webhook's queue full, its requeue is refused while a failed
// channel requeues, and once a webhook slot frees the same test is queued
// for the webhook, as f876ba4 would queue it.
func TestAChannelNeverConsumesTheWebhooksConfirmingTest(t *testing.T) {
	on := Delivery{Enabled: true, Configured: true}
	incident := Incident{ID: 5, RuleID: 1, Condition: SpeedBelowPlan, Category: CategoryInternet, Urgency: UrgencyWarning,
		State: "firing", StartedAt: 1000, DeliveryState: "failed", Channels: []ChannelOutcome{{Channel: 1, State: "failed"}}}
	other := Incident{ID: 4, RuleID: 2, Condition: "device_offline", Category: CategoryDevice, Urgency: UrgencyCritical,
		State: "firing", StartedAt: 900, DeliveryState: "pending"}
	s := PersistentState{Delivery: on, Channels: []Channel{{ID: 1, Kind: ChannelNtfy, Status: on}},
		Incidents: []Incident{other, incident}, NextIncidentID: 5}
	for range 100 {
		s.Queue = append(s.Queue, QueuedDelivery{Notification: Notification{EventID: "oonfeewrt-alert-4-firing", Event: "firing", At: 900, Incident: other},
			NextAttempt: 2000, ExpiresAt: 2700})
	}
	s.Rules = []RuleRecord{{Rule: Rule{Config: Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 60,
		Urgency: UrgencyWarning, Enabled: true}, ID: 1, State: "firing"}, TargetIdentity: ControllerHostIdentity,
		IncidentID: 5, LastNotification: 1000, NotifiedSource: "job-1", LastSequence: 1, LastEvidence: 1000,
		Channels: []RuleChannel{{Channel: 1, LastNotification: 1000, NotifiedSource: "job-1"}}}}
	e := Evidence{Known: true, Value: 40, ObservedAt: 1300, Source: "job-2", Sequence: 2, ValidUntilMS: 99_000_000, MaxAge: SpeedEvidenceMaxAge}
	evaluate(&s, &s.Rules[0], e, 1300)
	if len(s.Queue) != 100 || len(s.Channels[0].Queue) != 1 || s.Rules[0].NotifiedSource != "job-1" {
		t.Fatalf("full webhook queue: %d webhook, %d channel notices, webhook marker %q", len(s.Queue), len(s.Channels[0].Queue), s.Rules[0].NotifiedSource)
	}
	s.Queue = s.Queue[1:]
	evaluate(&s, &s.Rules[0], e, 1310)
	last := s.Queue[len(s.Queue)-1]
	if len(s.Queue) != 100 || last.Notification.EventID != speedEventID(5, 2) || len(s.Channels[0].Queue) != 1 || s.Rules[0].NotifiedSource != "job-2" {
		t.Fatalf("after a slot frees: %d webhook notices, last %q, %d channel notices, marker %q",
			len(s.Queue), last.Notification.EventID, len(s.Channels[0].Queue), s.Rules[0].NotifiedSource)
	}
}

// A sender that ignores cancellation holds only its own outbox: the tick
// stops waiting at its deadline, and the next tick still delivers the
// webhook's notices without starting a second drain of the hung channel.
func TestAHungChannelSenderNeverStopsLaterTicks(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	addChannel(t, m, ntfyChannel("Hung", "https://ntfy.example.com"))
	fireOfflineRule(t, m)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	var mu sync.Mutex
	var webhook []string
	channelSends := 0
	m.Send = func(_ context.Context, _, _ string, n Notification) error {
		mu.Lock()
		defer mu.Unlock()
		webhook = append(webhook, n.EventID)
		return nil
	}
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		mu.Lock()
		channelSends++
		mu.Unlock()
		<-hang
		return nil
	}
	for i, event := range []string{"firing", "resolved"} {
		*now += 60
		e.ObservedAt = *now
		if event == "resolved" {
			e.Value = 0
		}
		tickCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		err := m.Tick(tickCtx)
		cancel()
		if i == 0 && !errors.Is(err, context.DeadlineExceeded) || i == 1 && err != nil {
			t.Fatalf("tick %d: %v", i+1, err)
		}
		mu.Lock()
		if len(webhook) != i+1 || webhook[i] != "oonfeewrt-alert-1-"+event || channelSends != 1 {
			t.Fatalf("after tick %d: webhook %v, channel sends %d", i+1, webhook, channelSends)
		}
		mu.Unlock()
		if i == 0 {
			// The hung notice leaves the head, as a confirming test replaces
			// it, so the resolved notice queued next is at the head: the
			// outbox still claims nothing while its first send runs.
			s, _ := m.Store.LoadAlertState(ctx)
			s.Channels[0].Queue = nil
			if err := m.Store.SaveAlertState(ctx, s); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s, _ := m.Store.LoadAlertState(ctx); len(s.Channels[0].Queue) != 1 || s.Channels[0].Queue[0].Notification.Event != "resolved" || s.Channels[0].Queue[0].Claim != "" {
		t.Fatalf("the replacement was claimed while the first send ran: %+v", s.Channels[0].Queue)
	}
}

// A channel edit that fails to save after withdrawing a send leaves the
// notice queued; the receiver may already have taken it, so it keeps its
// lease rather than being sent again at once, and is not counted.
func TestAFailedEditKeepsTheLeaseOfTheSendItWithdrew(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	phone := addChannel(t, m, ntfyChannel("Phone", "https://ntfy.example.com"))
	fireOfflineRule(t, m)
	var sends atomic.Int32
	entered := make(chan struct{}, 2)
	m.SendChannel = func(sendCtx context.Context, _ ChannelTarget, _ Notification) error {
		sends.Add(1)
		entered <- struct{}{}
		<-sendCtx.Done() // the receiver took it; the answer is lost
		return sendCtx.Err()
	}
	*now += 60
	e.ObservedAt = *now
	claimedAt := *now
	done := make(chan error, 1)
	go func() { done <- m.Tick(ctx) }()
	<-entered
	// One failure, for the edit alone: the withdrawn send's own record, which
	// waits for the edit, saves.
	repository.failNextSaves(1)
	if _, err := m.SaveChannel(ctx, phone.ID, ChannelRequest{Name: "Phone", Enabled: true, Topic: strp("other")}); err == nil {
		t.Fatal("the failing save was reported as saved")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, _ := m.Store.LoadAlertState(ctx)
	queue := s.Channels[0].Queue
	if len(queue) != 1 || queue[0].Claim != "" || queue[0].Attempts != 0 || queue[0].NextAttempt != claimedAt+300 {
		t.Fatalf("after the failed edit: %+v", queue)
	}
	mustTick(t, m)
	if sends.Load() != 1 {
		t.Fatalf("resent within the lease: %d sends", sends.Load())
	}
}

// The webhook keeps f876ba4's rule where a channel keeps its lease: a
// webhook send withdrawn by a destination change that then fails to save is
// due again at once and uncounted, so the same drain sends it again, with no
// channel configured at all.
func TestAFailedWebhookChangeLeavesItsWithdrawnNoticeDueAtOnce(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	fireOfflineRule(t, m)
	var sends atomic.Int32
	entered := make(chan struct{}, 1)
	m.Send = func(sendCtx context.Context, _, _ string, _ Notification) error {
		if sends.Add(1) > 1 {
			return nil
		}
		entered <- struct{}{}
		<-sendCtx.Done()
		return sendCtx.Err()
	}
	*now += 60
	e.ObservedAt = *now
	done := make(chan error, 1)
	go func() { done <- m.Tick(ctx) }()
	<-entered
	other := "https://hooks.example.org/alerts"
	repository.failNextSaves(1)
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &other}); err == nil {
		t.Fatal("the failing change was reported as saved")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, _ := repository.LoadAlertState(ctx)
	if sends.Load() != 2 || len(s.Queue) != 0 || s.Incidents[0].DeliveryState != "sent" {
		t.Fatalf("after the failed change: %d sends, queue %+v, state %q", sends.Load(), s.Queue, s.Incidents[0].DeliveryState)
	}
}

// Notices a claim drops on the way are saved even when the evidence read for
// the next one fails: an expired webhook notice does not come back.
func TestDroppedNoticesAreSavedBeforeAnEvidenceReadError(t *testing.T) {
	m, repository, _, now := testManager(t)
	ctx := context.Background()
	expired := Incident{ID: 1, RuleID: 2, Condition: "device_offline", Category: CategoryDevice, Urgency: UrgencyCritical,
		State: "firing", StartedAt: 100, DeliveryState: "pending"}
	speed := Incident{ID: 2, RuleID: 1, Condition: SpeedBelowPlan, Category: CategoryInternet, Urgency: UrgencyWarning,
		State: "firing", StartedAt: *now, DeliveryState: "pending"}
	s := PersistentState{Delivery: Delivery{Enabled: true, Configured: true}, Incidents: []Incident{expired, speed}, NextIncidentID: 2, NextRuleID: 2,
		Rules: []RuleRecord{{Rule: Rule{Config: Config{Name: "Below plan", Condition: SpeedBelowPlan, Threshold: 80, CooldownSeconds: 60,
			Urgency: UrgencyWarning, Enabled: true}, ID: 1, State: "firing"}, TargetIdentity: ControllerHostIdentity, IncidentID: 2}},
		Queue: []QueuedDelivery{
			{Notification: Notification{EventID: "oonfeewrt-alert-1-firing", Event: "firing", At: 100, Incident: expired}, NextAttempt: 100, ExpiresAt: 1900},
			{Notification: Notification{EventID: speedEventID(2, 1), Event: "firing", At: *now, Incident: speed}, NextAttempt: *now, ExpiresAt: *now + 1800,
				Speed: &SpeedProvenance{JobID: "job-1", Sequence: 1, ValidUntilMS: (*now + 3600) * 1000}},
		}}
	if err := repository.SaveAlertState(ctx, s); err != nil {
		t.Fatal(err)
	}
	m.Source = func(context.Context, []RuleRecord, time.Time) (map[int64]Evidence, error) {
		return nil, errors.New("evidence unavailable")
	}
	if _, _, err := m.claimDelivery(ctx, 0); err == nil {
		t.Fatal("the evidence read error was ignored")
	}
	s, _ = repository.LoadAlertState(ctx)
	if len(s.Queue) != 1 || s.Queue[0].Notification.Incident.ID != 2 || s.Incidents[0].DeliveryState != "failed" {
		t.Fatalf("after the error: queue %+v, expired incident %q", s.Queue, s.Incidents[0].DeliveryState)
	}
}

// Allowing private ntfy servers withdraws nothing. Blocking them stops an
// ntfy send connecting to a private server; that counts as a failed attempt
// and keeps its lease, so a server that may have taken the notice is not
// sent it again at once. A send already connecting to a public server is
// left to finish across a block.
func TestPrivateNtfyChangesWithdrawOnlyPrivateSendsOnBlockAndKeepTheLease(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	addChannel(t, m, ntfyChannel("Phone", "https://ntfy.example.com"))
	fireOfflineRule(t, m)
	var mu sync.Mutex
	sends, private := 0, false
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	m.SendChannel = func(sendCtx context.Context, target ChannelTarget, _ Notification) error {
		mu.Lock()
		sends++
		gate, needs := release, private
		mu.Unlock()
		if !target.Dispatch(needs) {
			return DeliveryError("refused at the gate")
		}
		entered <- struct{}{}
		select {
		case <-gate:
			return nil
		case <-sendCtx.Done():
			return DeliveryError("cancelled")
		}
	}
	tickWith := func(during func()) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- m.Tick(ctx) }()
		<-entered
		during()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	setPrivate := func(allowed bool) {
		t.Helper()
		if _, _, err := m.SetPrivateNtfy(ctx, allowed, 7, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	*now += 60
	e.ObservedAt = *now
	tickWith(func() {
		setPrivate(true)
		close(release)
	})
	if list, _ := m.List(ctx); outcome(list.Incidents[0], 1) != "sent" {
		t.Fatalf("allowing withdrew the send: %+v", list.Incidents[0])
	}
	mu.Lock()
	release, private = make(chan struct{}), true // never closed: only the withdrawal ends the next send
	mu.Unlock()
	*now += 60
	e.ObservedAt, e.Value = *now, 0
	claimedAt := *now
	tickWith(func() { setPrivate(false) })
	s, _ := m.Store.LoadAlertState(ctx)
	queue := s.Channels[0].Queue
	if len(queue) != 1 || queue[0].Attempts != 1 || queue[0].NextAttempt != claimedAt+300 || s.Channels[0].Status.LastError != restrictedFailure {
		t.Fatalf("after the block: queue %+v, last error %q", queue, s.Channels[0].Status.LastError)
	}
	mustTick(t, m)
	mu.Lock()
	if sends != 2 {
		t.Fatalf("resent within the lease: %d sends", sends)
	}
	release, private = make(chan struct{}), false
	public := release
	mu.Unlock()
	// After the lease, the retry connects to a public server; blocking
	// private servers while it runs leaves it to finish.
	setPrivate(true)
	*now += 300
	e.ObservedAt = *now
	tickWith(func() {
		setPrivate(false)
		close(public)
	})
	s, _ = m.Store.LoadAlertState(ctx)
	if len(s.Channels[0].Queue) != 0 || outcomeOf(s.Incidents[0], 1) != "sent" || s.Channels[0].Status.LastError != "" {
		t.Fatalf("public send across a block: queue %+v, outcome %q, last error %q", s.Channels[0].Queue, outcomeOf(s.Incidents[0], 1), s.Channels[0].Status.LastError)
	}
}

// A block whose audited write fails changes nothing: the grant stays on, and
// a private send it stopped is not counted, so a notice on its third attempt
// is not dropped for a block that never happened; it keeps its lease.
func TestAFailedBlockNeverCountsTheSendItStopped(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	if _, _, err := m.SetPrivateNtfy(ctx, true, 7, "owner"); err != nil {
		t.Fatal(err)
	}
	addChannel(t, m, ntfyChannel("NAS", "https://ntfy.example.com"))
	fireOfflineRule(t, m)
	var hang atomic.Bool
	entered := make(chan struct{}, 1)
	m.SendChannel = func(sendCtx context.Context, target ChannelTarget, _ Notification) error {
		if !target.Dispatch(true) {
			return DeliveryError("refused at the gate")
		}
		if !hang.Load() {
			return DeliveryError("The ntfy server answered HTTP 503.")
		}
		entered <- struct{}{}
		<-sendCtx.Done()
		return DeliveryError("cancelled")
	}
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	*now += 300
	e.ObservedAt = *now
	mustTick(t, m)
	hang.Store(true)
	*now += 300
	e.ObservedAt = *now
	claimedAt := *now
	done := make(chan error, 1)
	go func() { done <- m.Tick(ctx) }()
	<-entered
	repository.failNextSaves(1)
	if _, _, err := m.SetPrivateNtfy(ctx, false, 7, "owner"); err == nil {
		t.Fatal("the failing block was reported as saved")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, _ := repository.LoadAlertState(ctx)
	queue := s.Channels[0].Queue
	if !s.PrivateNtfyAllowed || len(queue) != 1 || queue[0].Attempts != 2 || queue[0].Claim != "" || queue[0].NextAttempt != claimedAt+300 {
		t.Fatalf("after the failed block: allowed %v, queue %+v", s.PrivateNtfyAllowed, queue)
	}
}

// ntfy counts as sent only on its publish acknowledgement: a 2xx that is a
// web page, a cut-off answer or another topic's message is a failure.
func TestNtfyOnlyAnAcknowledgedPublishCountsAsSent(t *testing.T) {
	body := ""
	fake := newFakeServer(t, "ntfy.example.org", "203.0.114.10", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		_, _ = fmt.Fprint(w, body)
	})
	target := ChannelTarget{Kind: ChannelNtfy, ServerURL: "https://ntfy.example.org", Topic: "alerts"}
	for _, answer := range []string{
		`<!doctype html><html><body>ntfy web app</body></html>`,
		`{"id":"x1","time":1700000000,"event":"mess`,
		`{"id":"x1","time":1700000000,"event":"message","topic":"other"}`,
		`{"time":1700000000,"event":"message","topic":"alerts"}`,
		`{"id":"x1","time":1700000000,"event":"keepalive","topic":"alerts"}`,
		`{"id":"x1","time":1700000000,"event":"message","topic":"alerts"}<html>`,
		`{"id":"x1","time":1700000000,"event":"message","topic":"alerts"}` + strings.Repeat(" ", responseLimit),
	} {
		body = answer
		if err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo)); err == nil || !strings.Contains(err.Error(), "did not confirm an ntfy message") {
			t.Fatalf("answer %s: %v", answer, err)
		}
	}
	body = `{"id":"x1","time":1700000000,"event":"message","topic":"alerts"}`
	if err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyInfo)); err != nil {
		t.Fatal(err)
	}
}

// Telegram's reason is shown without the token even when unprintable
// characters split it, and however long or multibyte it is, the channel's
// last error stays within what the state may store.
func TestTelegramRefusalTextIsRedactedAndFitsTheState(t *testing.T) {
	description := ""
	fake := newFakeServer(t, TelegramHost, "149.154.167.220", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(http.StatusBadRequest)
		raw, _ := json.Marshal(map[string]any{"ok": false, "error_code": 400, "description": description})
		_, _ = w.Write(raw)
	})
	target := ChannelTarget{Kind: ChannelTelegram, Token: fixtureBotToken, ChatID: "-1001234567890"}
	description = "Bad Request: " + fixtureBotToken[:12] + "\u0007" + fixtureBotToken[12:] + " in -100123\u00074567890 " + strings.Repeat("€", 400)
	err := fake.transport.Send(context.Background(), target, incidentNotice("firing", UrgencyCritical))
	if err == nil || strings.Contains(err.Error(), fixtureBotToken) || strings.Contains(err.Error(), "-1001234567890") || !strings.Contains(err.Error(), "[token]") {
		t.Fatalf("redaction: %v", err)
	}
	stored := channelFailure(ChannelTelegram, err)
	if len(stored) > 512 || !utf8.ValidString(stored) {
		t.Fatalf("last error is %d bytes, valid UTF-8 %v", len(stored), utf8.ValidString(stored))
	}
	s := PersistentState{NextChannelID: 1, Channels: []Channel{{ID: 1, Kind: ChannelTelegram, Name: "Team chat", Ciphertext: []byte{1},
		Status: Delivery{Configured: true, Host: TelegramHost, LastError: stored}}}}
	if err := ValidatePersistentState(s); err != nil {
		t.Fatalf("the state refuses the stored error: %v", err)
	}
}

// A numeric chat ID is accepted only when the Bot API can read it as a JSON
// integer, and is sent as one; the longest notice stays inside Telegram's
// 4,096 characters once its entities are parsed.
func TestTelegramChatIDsAndTheLongestNotice(t *testing.T) {
	m, _, _, _ := testManager(t)
	for _, id := range []string{"-01234567890", "01234", "0", "99999999999999999999", "-9223372036854775809", "@abc"} {
		request := telegramChannel("Chat")
		request.ChatID = strp(id)
		if _, err := m.SaveChannel(context.Background(), 0, request); !errors.As(err, new(InputError)) {
			t.Errorf("chat ID %q: %v", id, err)
		}
	}
	var text string
	var chat json.RawMessage
	fake := newFakeServer(t, TelegramHost, "149.154.167.220", func(w http.ResponseWriter, _ *http.Request, body []byte) {
		var got struct {
			ChatID json.RawMessage `json:"chat_id"`
			Text   string          `json:"text"`
		}
		_ = json.Unmarshal(body, &got)
		chat, text = got.ChatID, got.Text
		parsed := html.UnescapeString(strings.NewReplacer("<b>", "", "</b>", "").Replace(got.Text))
		if len(utf16.Encode([]rune(parsed))) > 4096 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":2}}`)
	})
	longest := incidentNotice("resolved", UrgencyWarning)
	longest.Incident.RuleName = strings.Repeat("<😀", 64)
	longest.Incident.DeviceName = strings.Repeat("&", 1024)
	target := ChannelTarget{Kind: ChannelTelegram, Token: fixtureBotToken, ChatID: "9223372036854775807"}
	if err := fake.transport.Send(context.Background(), target, longest); err != nil {
		t.Fatalf("longest notice: %v (%d bytes of text)", err, len(text))
	}
	if string(chat) != "9223372036854775807" {
		t.Fatalf("chat_id sent as %s", chat)
	}
}
