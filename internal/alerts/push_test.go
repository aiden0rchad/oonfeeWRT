package alerts

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

var b64 = base64.RawURLEncoding

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// decryptWebPush is an independent RFC 8291 receiver: the aes128gcm content
// coding (RFC 8188) of one record, keyed as section 3.4 says, written against
// the standard library alone so it shares no code with webpush-go.
func decryptWebPush(body []byte, ua *ecdh.PrivateKey, authSecret []byte) ([]byte, uint32, error) {
	if len(body) < 21 {
		return nil, 0, errors.New("short header")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if len(body) < 21+idlen {
		return nil, 0, errors.New("short key id")
	}
	asPublic, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		return nil, 0, err
	}
	record := body[21+idlen:]
	if uint32(len(record)) > rs {
		return nil, 0, errors.New("record longer than rs")
	}
	secret, err := ua.ECDH(asPublic)
	if err != nil {
		return nil, 0, err
	}
	info := "WebPush: info\x00" + string(ua.PublicKey().Bytes()) + string(asPublic.Bytes())
	ikm, err := hkdf.Key(sha256.New, secret, authSecret, info, 32)
	if err != nil {
		return nil, 0, err
	}
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, record, nil)
	if err != nil {
		return nil, 0, err
	}
	end := len(plain) - 1
	for end >= 0 && plain[end] == 0 {
		end--
	}
	if end < 0 || plain[end] != 2 {
		return nil, 0, errors.New("missing last-record delimiter")
	}
	return plain[:end], rs, nil
}

// The RFC 8291 section 5 example, keys and message exactly as published.
const (
	rfcUAPrivate = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcMessage   = `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT
		pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN`
	rfcEndpoint = "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV"
)

func rfcReceiver(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	ua, err := ecdh.P256().NewPrivateKey(mustB64(t, rfcUAPrivate))
	if err != nil || b64.EncodeToString(ua.PublicKey().Bytes()) != rfcUAPublic {
		t.Fatalf("RFC receiver key: %v", err)
	}
	return ua
}

func vapidPair(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return b64.EncodeToString(key.PublicKey().Bytes()), b64.EncodeToString(key.Bytes())
}

// verifyVAPID checks an Authorization header as a push service must (RFC
// 8292): "vapid t=<JWT>, k=<key>", an ES256 signature by k, aud the endpoint's
// origin, exp at most 24 hours away, and a contact in sub.
func verifyVAPID(t *testing.T, header, wantKey, wantAud string) {
	t.Helper()
	token, key, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(header, "vapid t=") || key != wantKey {
		t.Fatalf("Authorization header %q", header)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT %q", token)
	}
	var head struct{ Alg, Typ string }
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if json.Unmarshal(mustB64(t, parts[0]), &head) != nil || head.Alg != "ES256" ||
		json.Unmarshal(mustB64(t, parts[1]), &claims) != nil {
		t.Fatalf("JWT header %+v claims %s", head, mustB64(t, parts[1]))
	}
	public, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), mustB64(t, key))
	if err != nil {
		t.Fatal(err)
	}
	sig := mustB64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(public, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("VAPID signature does not verify against k")
	}
	now := time.Now().Unix()
	if claims.Aud != wantAud || claims.Exp <= now || claims.Exp > now+24*3600 || claims.Sub != pushSubscriber {
		t.Fatalf("VAPID claims %+v", claims)
	}
}

// The test receiver decrypts the RFC 8291 example to its published plaintext,
// which shows it is a correct RFC 8291 receiver; it then decrypts what the
// sender posted to a local fake push service with the same receiver keys,
// which shows webpush-go's encryption is RFC 8291's. webpush-go draws its
// salt and sender key at random inside the library, so its output cannot be
// compared byte for byte with the example.
func TestPushEncryptionAgainstTheRFC8291TestVector(t *testing.T) {
	ua, auth := rfcReceiver(t), mustB64(t, rfcAuth)
	plain, rs, err := decryptWebPush(mustB64(t, rfcMessage), ua, auth)
	if err != nil || string(plain) != "When I grow up, I want to be a watermelon" || rs != 4096 {
		t.Fatalf("RFC 8291 example: %q rs=%d err=%v", plain, rs, err)
	}

	vapidPublic, vapidPrivate := vapidPair(t)
	fake := newFakeServer(t, "push.example.net", "203.0.114.20", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(http.StatusCreated)
	})
	target := ChannelTarget{Kind: ChannelPush, Endpoint: rfcEndpoint, P256dh: rfcUAPublic, Auth: rfcAuth,
		VAPIDPublic: vapidPublic, VAPIDPrivate: vapidPrivate}
	for _, n := range []Notification{incidentNotice("firing", UrgencyCritical), incidentNotice("resolved", UrgencyInfo), {Event: "test", At: 1_700_000_000}} {
		if err := fake.transport.Send(context.Background(), target, n); err != nil {
			t.Fatalf("%s: %v", n.Event, err)
		}
	}
	if len(fake.requests) != 3 {
		t.Fatalf("%d requests", len(fake.requests))
	}
	for i, want := range []struct{ event, urgency string }{{"firing", "high"}, {"resolved", "low"}, {"test", "normal"}} {
		r, body := fake.requests[i], fake.bodies[i]
		if r.Method != http.MethodPost || r.URL.Path != "/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV" ||
			r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "1800" || r.Header.Get("Urgency") != want.urgency {
			t.Fatalf("%s request: %s %s %v", want.event, r.Method, r.URL, r.Header)
		}
		// Every message is padded to one 1024-byte body, a size fixed here and
		// not read from the sender, so its length tells the push service
		// nothing about what it says.
		if len(body) != 1024 {
			t.Fatalf("%s body is %d bytes, want 1024", want.event, len(body))
		}
		verifyVAPID(t, r.Header.Get("Authorization"), vapidPublic, "https://push.example.net")
		got, rs, err := decryptWebPush(body, ua, auth)
		if err != nil || rs != 1024 {
			t.Fatalf("%s: decrypt rs=%d err=%v", want.event, rs, err)
		}
		var message pushMessage
		if json.Unmarshal(got, &message) != nil || message.V != 1 || message.Title == "" {
			t.Fatalf("%s: decrypted %q", want.event, got)
		}
	}
	// Each message draws its own salt and sender key (RFC 8291 section 3.4):
	// a reused pair would still decrypt, so every pair is compared directly.
	for i := range fake.bodies {
		for j := i + 1; j < len(fake.bodies); j++ {
			if string(fake.bodies[i][:16]) == string(fake.bodies[j][:16]) || string(fake.bodies[i][21:86]) == string(fake.bodies[j][21:86]) {
				t.Fatalf("messages %d and %d share a salt or a sender key", i, j)
			}
		}
	}
	first, _, _ := decryptWebPush(fake.bodies[0], ua, auth)
	if string(first) != string(PushPayload(incidentNotice("firing", UrgencyCritical))) {
		t.Fatalf("decrypted %s", first)
	}
	// A wrong auth secret must not decrypt: the receiver is not accepting anything.
	if _, _, err := decryptWebPush(fake.bodies[0], ua, make([]byte, 16)); err == nil {
		t.Fatal("decrypted with the wrong auth secret")
	}
}

// What a push carries is the minimum that is still useful: urgency and
// condition, the device, the incident number to open, and when. The rule
// name (which the owner writes), the measured value and the category stay
// on the controller.
func TestPushPayloadCarriesOnlyTheMinimum(t *testing.T) {
	decode := func(n Notification) map[string]any {
		var fields map[string]any
		if err := json.Unmarshal(PushPayload(n), &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	firing := incidentNotice("firing", UrgencyWarning)
	want := map[string]any{"v": 1.0, "title": "Warning: High WAN latency", "body": "Router <1>", "incident": 7.0, "at": 1_700_000_000.0}
	if got := decode(firing); len(got) != len(want) {
		t.Fatalf("firing payload carries %v, want only %v", got, want)
	} else {
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("firing payload %s = %v, want %v", k, got[k], v)
			}
		}
	}
	if got := string(PushPayload(incidentNotice("resolved", UrgencyCritical))); !strings.Contains(got, `"title":"Recovered: High WAN latency"`) {
		t.Fatalf("recovery payload %s", got)
	}
	unknown := incidentNotice("firing", "severe")
	if got := string(PushPayload(unknown)); !strings.Contains(got, `"title":"Critical: High WAN latency"`) {
		t.Fatalf("an unknown urgency is never played down: %s", got)
	}
	speed := firing
	speed.Incident.Condition, speed.Incident.DeviceID, speed.Incident.DeviceName = SpeedBelowPlan, 0, ""
	if got := string(PushPayload(speed)); !strings.Contains(got, `"body":"Measured from the controller host"`) {
		t.Fatalf("below-plan payload %s", got)
	}
	client := firing
	client.Incident.Condition, client.Incident.DeviceID, client.Incident.DeviceName = ClientOffline, 0, "00:11:32:aa:bb:01"
	if got := string(PushPayload(client)); !strings.Contains(got, `Client offline"`) || !strings.Contains(got, `"body":"Unnamed client"`) || strings.Contains(got, "00:11:32") {
		t.Fatalf("unnamed client payload %s", got)
	}
	client.Incident.DeviceName = "Camera 00-11-32-AA-BB-01 garage"
	if got := string(PushPayload(client)); !strings.Contains(got, `"body":"Camera garage"`) || strings.Contains(strings.ToLower(got), "00-11-32") {
		t.Fatalf("a MAC inside a client name: %s", got)
	}
	for _, name := range []string{"cam00-11-32-aa-bb-01", "cam0011.32AA.bb01", "cam001132aabb01"} {
		client.Incident.DeviceName = name
		for _, event := range []string{"firing", "resolved"} {
			client.Event = event
			if got := strings.ToLower(string(PushPayload(client))); !strings.Contains(got, `"body":"cam"`) || strings.Contains(got, "32aa") || strings.Contains(got, "32-aa") {
				t.Fatalf("a MAC run into a hostname, %s: %s", event, got)
			}
		}
	}
	long := firing
	long.Incident.DeviceName = strings.Repeat("é", 100)
	var message pushMessage
	if err := json.Unmarshal(PushPayload(long), &message); err != nil || message.Body != strings.Repeat("é", pushNameLimit-1)+"…" {
		t.Fatalf("long device name: %q %v", message.Body, err)
	}
	// The longest message still fits the one padded record.
	long.Incident.ID, long.At = 1<<62, 1<<62
	if n := len(PushPayload(long)); n > pushRecordSize-86-16-1 {
		t.Fatalf("payload of %d bytes does not fit the record", n)
	}
}

// The push service's answer decides the outcome: 2xx is delivered, 404 and
// 410 mean the subscription is gone, anything else is a failure to retry. No
// redirect is followed, and an endpoint resolving to a non-public address is
// never contacted.
func TestPushSenderAgainstAFakePushService(t *testing.T) {
	vapidPublic, vapidPrivate := vapidPair(t)
	status := http.StatusCreated
	fake := newFakeServer(t, "push.example.net", "203.0.114.20", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if status == http.StatusFound {
			w.Header().Set("Location", "https://127.0.0.1/steal")
		}
		w.WriteHeader(status)
	})
	target := ChannelTarget{Kind: ChannelPush, Endpoint: rfcEndpoint, P256dh: rfcUAPublic, Auth: rfcAuth,
		VAPIDPublic: vapidPublic, VAPIDPrivate: vapidPrivate}
	n := incidentNotice("firing", UrgencyCritical)
	for _, tc := range []struct {
		status int
		want   error
		text   string
	}{
		{http.StatusCreated, nil, ""},
		{http.StatusGone, ErrPushGone, ""},
		{http.StatusNotFound, ErrPushGone, ""},
		{http.StatusForbidden, nil, "refused the controller's signature (HTTP 403)"},
		{http.StatusTooManyRequests, nil, "rate-limiting"},
		{http.StatusFound, nil, "HTTP 302"},
	} {
		status = tc.status
		err := fake.transport.Send(context.Background(), target, n)
		switch {
		case tc.want != nil && !errors.Is(err, tc.want), tc.want == nil && tc.text == "" && err != nil,
			tc.text != "" && (err == nil || !strings.Contains(err.Error(), tc.text)):
			t.Fatalf("HTTP %d: %v", tc.status, err)
		}
	}
	if len(fake.requests) != 6 {
		t.Fatalf("a redirect was followed: %d requests", len(fake.requests))
	}
	// An endpoint answering with any non-public address, by ntfy's stricter
	// rule (site-local, retired 6bone, documentation space included), is
	// never dialled.
	for _, address := range []string{"10.0.0.5", "fec0::5", "3ffe::1", "3fff::1", "::ffff:127.0.0.1"} {
		private := newFakeServer(t, "push.example.net", address, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.WriteHeader(http.StatusCreated)
		})
		if err := private.transport.Send(context.Background(), target, n); err == nil || len(private.requests) != 0 || len(private.dialed) != 0 {
			t.Fatalf("push endpoint at %s: %v, %d requests", address, err, len(private.requests))
		}
	}
	for _, literal := range []string{"https://[fec0::5]/push/x", "https://[3ffe::1]/push/x", "https://[fe80::1%25en0]/push/x", "https://10.1.2.3/push/x"} {
		if _, err := ValidatePushEndpoint(literal); err == nil {
			t.Fatalf("%s accepted", literal)
		}
	}
	// The VAPID audience is the endpoint's HTTPS origin in canonical form: an
	// explicit :443 is dropped, the host is lower-cased, another port is kept
	// in decimal, and the path reaches the push service as the browser gave it.
	status = http.StatusCreated
	for _, tc := range []struct{ endpoint, audience string }{
		{"https://push.example.net:443/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV", "https://push.example.net"},
		{"https://Push.Example.NET/push/MiXeD_Case", "https://push.example.net"},
		{"https://PUSH.example.net:08443/push/Port?x=Y", "https://push.example.net:8443"},
		{"https://Push.Example.NET:443//Push.Example.NET:443/push?to=//Push.Example.NET", "https://push.example.net"},
	} {
		before := len(fake.requests)
		explicit := target
		explicit.Endpoint = tc.endpoint
		if err := fake.transport.Send(context.Background(), explicit, n); err != nil || len(fake.requests) != before+1 {
			t.Fatalf("%s: %v", tc.endpoint, err)
		}
		sent := fake.requests[before]
		verifyVAPID(t, sent.Header.Get("Authorization"), vapidPublic, tc.audience)
		if want := tc.endpoint[strings.Index(tc.endpoint[len("https://"):], "/")+len("https://"):]; sent.URL.RequestURI() != want {
			t.Fatalf("%s reached the push service as %s", tc.endpoint, sent.URL.RequestURI())
		}
	}
	// A public IPv6 literal keeps its brackets in the audience; the explicit
	// :443 is dropped as for a name.
	v6 := newFakeServer(t, "2606:4700::1111", "2606:4700::1111", func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(http.StatusCreated)
	})
	literal := target
	literal.Endpoint = "https://[2606:4700::1111]:443/push/v6?x=//[2606:4700::1111]"
	if err := v6.transport.Send(context.Background(), literal, n); err != nil || len(v6.requests) != 1 {
		t.Fatalf("IPv6 literal: %v", err)
	}
	verifyVAPID(t, v6.requests[0].Header.Get("Authorization"), vapidPublic, "https://[2606:4700::1111]")
	if got := v6.requests[0].URL.RequestURI(); got != "/push/v6?x=//[2606:4700::1111]" {
		t.Fatalf("IPv6 literal reached the push service as %s", got)
	}
}

func pushRequest(t *testing.T, m *Manager, name, endpoint string) PushSubscriptionRequest {
	t.Helper()
	key, err := m.PushKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	request := PushSubscriptionRequest{Name: name, PublicKey: key, Endpoint: endpoint}
	request.Keys.P256dh, request.Keys.Auth = b64.EncodeToString(ua.PublicKey().Bytes()), b64.EncodeToString(auth)
	return request
}

func subscribe(t *testing.T, m *Manager, request PushSubscriptionRequest) ChannelView {
	t.Helper()
	view, _, err := m.SubscribePush(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// A browser subscribing again is the same channel, turned back on; new keys
// replace the stored ones. A subscription made with another controller key,
// or to a non-public or non-HTTPS endpoint, is refused, and the browsers that
// can subscribe are bounded apart from the ntfy and Telegram channels.
func TestPushSubscriptionsAreOnePerEndpointAndBounded(t *testing.T) {
	m, repository, _, _ := testManager(t)
	ctx := context.Background()
	request := pushRequest(t, m, "Laptop", "https://push.example.net/push/one")
	first, created, err := m.SubscribePush(ctx, request)
	if err != nil || !created || first.Kind != ChannelPush || first.Host != "push.example.net" || !first.Enabled ||
		first.EndpointID != pushEndpointID(request.Endpoint) {
		t.Fatalf("subscribe: %+v %v %v", first, created, err)
	}
	if _, err := m.SaveChannel(ctx, first.ID, ChannelRequest{Name: "Laptop", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	again, created, err := m.SubscribePush(ctx, request)
	if err != nil || created || again.ID != first.ID || again.Revision != first.Revision || !again.Enabled {
		t.Fatalf("same subscription again: %+v %v %v", again, created, err)
	}
	rekeyed := pushRequest(t, m, "Laptop", request.Endpoint)
	replaced, created, err := m.SubscribePush(ctx, rekeyed)
	if err != nil || created || replaced.ID != first.ID || replaced.Revision == first.Revision {
		t.Fatalf("new keys: %+v %v %v", replaced, created, err)
	}
	if _, err := m.SaveChannel(ctx, first.ID, ChannelRequest{Name: "Laptop", Enabled: true, ServerURL: strp("https://ntfy.sh")}); !errors.As(err, new(InputError)) {
		t.Fatalf("a push destination changed through the channel form: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*PushSubscriptionRequest)
	}{
		{"other key", func(r *PushSubscriptionRequest) { r.PublicKey = rfcUAPublic }},
		{"http", func(r *PushSubscriptionRequest) { r.Endpoint = "http://push.example.net/x" }},
		{"private", func(r *PushSubscriptionRequest) { r.Endpoint = "https://192.168.1.20/x" }},
		{"local", func(r *PushSubscriptionRequest) { r.Endpoint = "https://phone.local/x" }},
		{"bad p256dh", func(r *PushSubscriptionRequest) { r.Keys.P256dh = b64.EncodeToString(make([]byte, 65)) }},
		{"short auth", func(r *PushSubscriptionRequest) { r.Keys.Auth = b64.EncodeToString(make([]byte, 8)) }},
	} {
		r := pushRequest(t, m, "Bad", "https://push.example.net/push/bad")
		tc.change(&r)
		if _, _, err := m.SubscribePush(ctx, r); !errors.As(err, new(InputError)) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	for i := range MaxChannels {
		addChannel(t, m, ntfyChannel("ntfy "+string(rune('a'+i)), "https://ntfy.example.com"))
	}
	for i := 1; i < MaxPushSubscriptions; i++ {
		subscribe(t, m, pushRequest(t, m, "Browser", "https://push.example.net/push/"+string(rune('a'+i))))
	}
	if _, _, err := m.SubscribePush(ctx, pushRequest(t, m, "One too many", "https://push.example.net/push/z")); !errors.Is(err, ErrConflict) {
		t.Fatalf("subscription beyond the bound: %v", err)
	}
	state, _ := repository.LoadAlertState(ctx)
	if err := ValidatePersistentState(state); err != nil || len(state.Channels) != MaxChannels+MaxPushSubscriptions {
		t.Fatalf("stored state: %v, %d channels", err, len(state.Channels))
	}
}

// A subscription its push service reports gone is removed with its queue and
// never tried again; the removal is kept for the Delivery tab; another
// channel delivers the same event in the same tick.
func TestAGonePushSubscriptionIsDroppedNotRetried(t *testing.T) {
	m, repository, e, now := testManager(t)
	ctx := context.Background()
	push := subscribe(t, m, pushRequest(t, m, "Old phone", "https://push.example.net/push/gone"))
	live := addChannel(t, m, telegramChannel("Team chat"))
	fireOfflineRule(t, m)
	var mu sync.Mutex
	calls := map[string]int{}
	m.SendChannel = func(_ context.Context, target ChannelTarget, _ Notification) error {
		mu.Lock()
		defer mu.Unlock()
		calls[target.Kind]++
		if target.Kind == ChannelPush {
			if target.VAPIDPublic == "" || target.VAPIDPrivate == "" {
				t.Errorf("push target without the controller key: %+v", target)
			}
			return ErrPushGone
		}
		return nil
	}
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	list, err := m.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Channels) != 1 || list.Channels[0].ID != live.ID || list.Channels[0].LastSuccessAt == nil {
		t.Fatalf("channels after a gone push subscription: %+v", list.Channels)
	}
	if len(list.Push.Removed) != 1 || list.Push.Removed[0].Name != "Old phone" || list.Push.Removed[0].Host != "push.example.net" {
		t.Fatalf("removals: %+v", list.Push.Removed)
	}
	if got := outcome(list.Incidents[0], push.ID); got != "" {
		t.Fatalf("the removed subscription still has an outcome: %q", got)
	}
	// The incident recovers: its notice reaches Telegram, and nothing more
	// goes to the push service.
	e.Value = 0
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	mustTick(t, m)
	if calls[ChannelPush] != 1 || calls[ChannelTelegram] != 2 {
		t.Fatalf("sends: %v", calls)
	}
	state, _ := repository.LoadAlertState(ctx)
	if err := ValidatePersistentState(state); err != nil {
		t.Fatal(err)
	}
}

// A test send the push service answers "gone" drops that subscription even
// when the caller has hung up, but not one rekeyed while the test was out.
func TestAGoneAnswerToATestDropsOnlyTheSubscriptionItReached(t *testing.T) {
	m, repository, _, _ := testManager(t)
	ctx := context.Background()
	push := subscribe(t, m, pushRequest(t, m, "Old phone", "https://push.example.net/push/gone"))
	caller, hangUp := context.WithCancel(ctx)
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		hangUp()
		return ErrPushGone
	}
	var drops int
	repository.saved = func(saveCtx context.Context) {
		if _, ok := saveCtx.Deadline(); !ok || saveCtx.Err() != nil {
			t.Errorf("the gone subscription was dropped through a context without a live deadline: %v", saveCtx.Err())
		}
		drops++
	}
	if err := m.TestChannel(caller, push.ID); err == nil {
		t.Fatal("a gone test reported success")
	}
	repository.saved = nil
	if s, _ := repository.LoadAlertState(ctx); drops == 0 || s.channel(push.ID) != nil || len(s.PushRemoved) != 1 {
		t.Fatalf("the gone subscription survived a caller that hung up: %+v", s.Channels)
	}
	rekeyed := subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/rekeyed"))
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
		subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/rekeyed"))
		return ErrPushGone
	}
	if err := m.TestChannel(ctx, rekeyed.ID); err == nil {
		t.Fatal("a gone test reported success")
	}
	if s, _ := repository.LoadAlertState(ctx); s.channel(rekeyed.ID) == nil {
		t.Fatal("a subscription rekeyed during the test was dropped by the old key's answer")
	}
}

// A "gone" answer that arrives after a write withdrew its send still drops
// the subscription when the stored destination is the one the send used (a
// rename withdraws the send but keeps it), and never when the browser
// subscribed again with new keys while the send was out.
func TestALateGoneAnswerDropsOnlyAnUnchangedSubscription(t *testing.T) {
	for _, tc := range []struct {
		name    string
		write   func(*testing.T, *Manager, ChannelView)
		dropped bool
	}{
		{"renamed", func(t *testing.T, m *Manager, push ChannelView) {
			if _, err := m.SaveChannel(context.Background(), push.ID, ChannelRequest{Name: "Renamed phone", Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"rekeyed", func(t *testing.T, m *Manager, _ ChannelView) {
			subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/late"))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repository, e, now := testManager(t)
			ctx := context.Background()
			push := subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/late"))
			fireOfflineRule(t, m)
			stuck, release := make(chan struct{}), make(chan struct{})
			m.SendChannel = func(context.Context, ChannelTarget, Notification) error {
				close(stuck)
				<-release
				return ErrPushGone // the answer had arrived before the withdrawal
			}
			*now += 60
			e.ObservedAt = *now
			ticked := make(chan error, 1)
			go func() { ticked <- m.Tick(ctx) }()
			<-stuck
			tc.write(t, m, push)
			close(release)
			if err := <-ticked; err != nil {
				t.Fatal(err)
			}
			s, _ := repository.LoadAlertState(ctx)
			if got := s.channel(push.ID) == nil; got != tc.dropped {
				t.Fatalf("dropped = %v, want %v", got, tc.dropped)
			}
			if err := ValidatePersistentState(s); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A push endpoint that never answers holds up only its own notices.
func TestADeadPushEndpointNeverHoldsUpAnotherChannel(t *testing.T) {
	m, _, e, now := testManager(t)
	ctx := context.Background()
	dead := subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/slow"))
	live := addChannel(t, m, telegramChannel("Team chat"))
	fireOfflineRule(t, m)
	stuck, release := make(chan struct{}), make(chan struct{})
	m.SendChannel = func(sendCtx context.Context, target ChannelTarget, _ Notification) error {
		if target.Kind == ChannelPush {
			close(stuck)
			select {
			case <-release:
			case <-sendCtx.Done():
			}
			return DeliveryError("Could not connect to the push service push.example.net over HTTPS.")
		}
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
		if len(list.Incidents) == 1 && outcome(list.Incidents[0], live.ID) == "sent" {
			if got := outcome(list.Incidents[0], dead.ID); got != "pending" {
				t.Fatalf("the stuck push channel's state while stuck = %q", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the live channel waited for the dead push endpoint")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	if err := <-ticked; err != nil {
		t.Fatal(err)
	}
	list, _ := m.List(ctx)
	if got := outcome(list.Incidents[0], dead.ID); got != "failed" {
		t.Fatalf("dead push outcome = %q", got)
	}
}

// Unsubscribing deletes the stored subscription: the channel, its sealed
// endpoint and keys, and its queue.
func TestDeletingAPushSubscriptionRemovesItsStoredEndpoint(t *testing.T) {
	m, repository, _, _ := testManager(t)
	ctx := context.Background()
	push := subscribe(t, m, pushRequest(t, m, "Phone", "https://push.example.net/push/bye"))
	fireOfflineRule(t, m)
	if _, err := m.DeleteChannel(ctx, push.ID); err != nil {
		t.Fatal(err)
	}
	state, _ := repository.LoadAlertState(ctx)
	raw, _ := json.Marshal(state)
	if len(state.Channels) != 0 || strings.Contains(string(raw), push.EndpointID) {
		t.Fatalf("the subscription is still stored: %s", raw)
	}
}

// validatingRepository refuses, as the SQLite store does, to save a state
// that fails ValidatePersistentState or its size limit.
type validatingRepository struct{ *memoryRepository }

func (r validatingRepository) SaveAlertState(ctx context.Context, state PersistentState) error {
	if err := ValidatePersistentState(state); err != nil {
		return err
	}
	if _, err := EncodeState(&state); err != nil {
		return err
	}
	return r.memoryRepository.SaveAlertState(ctx, state)
}

// Four channels and six browsers can each hold 50 notices for a different
// closed incident: 500, the most incidents the state keeps. When one more
// opens, the oldest such incident gives up its channel notices so the
// evaluation still saves and the webhook still delivers.
func TestChannelNoticesHoldingEveryKeptIncidentNeverStopTheWebhook(t *testing.T) {
	m, memory, e, now := testManager(t)
	repository := validatingRepository{memory}
	m.Store = repository
	ctx := context.Background()
	url := "https://hooks.example.com/alerts"
	if _, err := m.SetDelivery(ctx, DeliveryRequest{Enabled: true, URL: &url}); err != nil {
		t.Fatal(err)
	}
	for i := range MaxChannels {
		addChannel(t, m, ntfyChannel(fmt.Sprintf("ntfy %d", i), "https://ntfy.example.com"))
	}
	for i := range 6 {
		subscribe(t, m, pushRequest(t, m, "Browser", fmt.Sprintf("https://push.example.net/push/b%d", i)))
	}
	fireOfflineRule(t, m)
	s, err := repository.LoadAlertState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Channels) != 10 || len(s.Incidents) != 0 {
		t.Fatalf("fixture: %d channels, %d incidents", len(s.Channels), len(s.Incidents))
	}
	for id := int64(1); id <= MaxIncidents; id++ {
		resolved := id + 1
		incident := Incident{ID: id, RuleID: 1, RuleName: "Gateway offline", DeviceID: 1, Condition: "device_offline",
			Category: CategoryDevice, Urgency: UrgencyCritical, State: "resolved", StartedAt: id, ResolvedAt: &resolved, DeliveryState: "sent"}
		s.Incidents = append(s.Incidents, incident)
		c := &s.Channels[(id-1)/ChannelQueueLimit]
		c.Queue = append(c.Queue, QueuedDelivery{Notification: Notification{EventID: fmt.Sprintf("oonfeewrt-alert-%d-resolved", id),
			Event: "resolved", At: *now, Incident: incident}, NextAttempt: *now + 3600, ExpiresAt: *now + 3600})
	}
	s.NextIncidentID = MaxIncidents
	if err := repository.SaveAlertState(ctx, s); err != nil {
		t.Fatalf("fixture state refused: %v", err)
	}
	var webhook []Notification
	m.Send = func(_ context.Context, _, _ string, n Notification) error { webhook = append(webhook, n); return nil }
	m.SendChannel = func(context.Context, ChannelTarget, Notification) error { return nil }
	*now += 60
	e.ObservedAt = *now
	mustTick(t, m)
	if len(webhook) != 1 || webhook[0].Incident.ID != MaxIncidents+1 || webhook[0].Event != "firing" {
		t.Fatalf("webhook deliveries: %+v", webhook)
	}
	s, _ = repository.LoadAlertState(ctx)
	if len(s.Incidents) != MaxIncidents || s.Incidents[0].ID != 2 || s.Incidents[len(s.Incidents)-1].ID != MaxIncidents+1 {
		t.Fatalf("kept incidents: %d, first %d", len(s.Incidents), s.Incidents[0].ID)
	}
	first := s.Channels[0]
	if len(first.Queue) == 0 || first.Queue[0].Notification.Incident.ID != 2 || first.Status.LastError != channelIncidentsFull {
		t.Fatalf("the oldest incident's channel: %d queued, error %q", len(first.Queue), first.Status.LastError)
	}
	for _, c := range s.Channels[1:] {
		if c.Status.LastError == channelIncidentsFull {
			t.Fatalf("%s lost notices it did not need to", c.Name)
		}
	}
}
