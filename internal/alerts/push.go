package alerts

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// Web Push (RFC 8030) sends through the push service of the browser that
// subscribed: Google's for Chrome, Mozilla's for Firefox, Apple's for Safari.
// Message encryption (RFC 8291) and the VAPID signature (RFC 8292) come from
// github.com/SherClockHolmes/webpush-go (owner decision D25); the connection
// is the webhook's pinned, public-only, no-redirect transport. Each browser's
// subscription is a channel of its own, so a dead push endpoint holds up only
// its own outbox.
const (
	ChannelPush = "webpush"
	// MaxPushSubscriptions bounds the browsers that can receive push alerts.
	// They do not count against MaxChannels.
	MaxPushSubscriptions = 8
	// PushTTL is how long, in seconds, a push service may hold a message for
	// a browser that is offline: the 30 minutes a notice lives in its outbox.
	PushTTL = 1800
	// pushRecordSize pads every message to one 1024-byte body, so the push
	// service learns nothing from its length, well under the 4096 bytes every
	// push service must accept.
	pushRecordSize = 1024
	// pushSubscriber is the VAPID contact (RFC 8292 "sub"). It names the
	// software, not this controller or its owner.
	pushSubscriber = "https://github.com/aiden0rchad/oonfeeWRT"
	// pushNameLimit bounds the device name a message carries, in characters.
	pushNameLimit = 64
	// maxPushRemoved is how many removals by a push service are remembered.
	maxPushRemoved = 4
	// pushKeyBytes bounds what the VAPID key pair adds to the encoded state:
	// an 87-character public key and a sealed 32-byte scalar, with names.
	pushKeyBytes = 512
)

// pushAddress is the address rule for a push service: public, by ntfy's
// stricter rule with private servers blocked (no deprecated, site-local,
// test or reserved IPv6 space, IPv6 only in 2000::/3, no zone).
var pushAddress = ntfyAddress(false)

// VAPIDContext is the authenticated context the VAPID private key is sealed
// under; it names the public key, so a sealed key is never paired with
// another public key.
func VAPIDContext(publicKey string) string { return "oonfeewrt:alert-vapid:v1:" + publicKey }

// PushSubscriptionRequest is a browser's PushSubscription as the Delivery tab
// sends it, with the name the owner gave it and the controller public key it
// was made with.
type PushSubscriptionRequest struct {
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
	Endpoint  string `json:"endpoint"`
	Keys      struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// PushRemoval is a subscription the controller removed because its push
// service reported it gone.
type PushRemoval struct {
	Name string `json:"name"`
	Host string `json:"host"`
	At   int64  `json:"at"`
}

// PushView is what the Alerts collection says about push beside the channel
// cards: the subscriptions a push service reported gone, newest first.
type PushView struct {
	Removed []PushRemoval `json:"removed"`
}

func pushView(s PersistentState) PushView {
	view := PushView{Removed: []PushRemoval{}}
	for i := len(s.PushRemoved) - 1; i >= 0; i-- {
		view.Removed = append(view.Removed, s.PushRemoved[i])
	}
	return view
}

// ErrPushGone is the outcome of a send the push service answered with 404
// or 410: the subscription no longer exists, so it is removed rather than
// retried.
var ErrPushGone = DeliveryError("The push service reports that this browser's subscription no longer exists (HTTP 404 or 410), so the controller removed it. Turn push on again in that browser to get alerts there.")

// decodePushKey reads a key as browsers write it: base64url, padded or not.
func decodePushKey(raw string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(raw); err == nil {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(raw)
}

// ValidatePushEndpoint checks a push endpoint without resolving DNS: an
// absolute HTTPS URL without user information or a fragment, at a host that
// is public by ntfy's stricter rule (pushAddress). A query is allowed: some
// push services put the subscription's token there.
func ValidatePushEndpoint(raw string) (*url.URL, error) {
	invalid := errors.New("push endpoint must be an absolute HTTPS URL at a public push service")
	if len(raw) > 2048 {
		return nil, errors.New("push endpoint is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, invalid
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return nil, invalid
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if strings.ContainsAny(host, "%\\ \t\r\n") || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return nil, invalid
	}
	if ip, err := netip.ParseAddr(host); err == nil && !pushAddress(ip) {
		return nil, invalid
	}
	return u, nil
}

// validPushKeys checks a subscription's keys: p256dh an uncompressed P-256
// public key, auth the 16-byte authentication secret (RFC 8291 section 3).
func validPushKeys(p256dh, auth string) error {
	point, err := decodePushKey(p256dh)
	if err != nil || len(point) != 65 {
		return errors.New("push subscription key p256dh must be a P-256 public key")
	}
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return errors.New("push subscription key p256dh must be a P-256 public key")
	}
	if secret, err := decodePushKey(auth); err != nil || len(secret) != 16 {
		return errors.New("push subscription key auth must be 16 bytes")
	}
	return nil
}

// pushEndpointID names a subscription without revealing its endpoint, so a
// browser can tell which card is its own: the first 16 hex digits of the
// endpoint's SHA-256. The endpoint carries a long random token, so the
// digest cannot be turned back into it.
func pushEndpointID(endpoint string) string {
	digest := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(digest[:8])
}

var pushEndpointIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// vapid returns the controller's VAPID key pair, the private key unsealed and
// checked against the public key.
func (m *Manager) vapid(s PersistentState) (string, string, error) {
	if s.VAPIDPublicKey == "" {
		return "", "", errors.New("no push key yet")
	}
	keys, err := m.keeper()
	if err != nil {
		return "", "", err
	}
	private, err := keys.Unseal(s.VAPIDCiphertext, []byte(VAPIDContext(s.VAPIDPublicKey)))
	if err != nil {
		return "", "", errors.New("push key could not be decrypted")
	}
	defer clear(private)
	if err := ValidateVAPIDKey(private, s.VAPIDPublicKey); err != nil {
		return "", "", err
	}
	return s.VAPIDPublicKey, base64.RawURLEncoding.EncodeToString(private), nil
}

// ValidateVAPIDKey checks that an unsealed VAPID private key belongs to the
// stored public key, without returning either.
func ValidateVAPIDKey(private []byte, publicKey string) error {
	key, err := ecdh.P256().NewPrivateKey(private)
	if err != nil || base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()) != publicKey {
		return errors.New("stored push key is invalid")
	}
	return nil
}

// PushKey returns the controller's VAPID public key, creating the key pair
// on first use. The private key is sealed by the controller keyring. Nothing
// is sent.
func (m *Manager) PushKey(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return "", err
	}
	if s.VAPIDPublicKey != "" {
		return s.VAPIDPublicKey, nil
	}
	// The key pair is configuration an evaluation cannot shed, so like a new
	// channel it must leave every outbox's claim room free.
	if raw, err := json.Marshal(s); err != nil {
		return "", err
	} else if len(raw)+pushKeyBytes > MaxSavedStateBytes-ClaimReserve*(len(s.Channels)+1) {
		return "", fmt.Errorf("%w: alert storage is nearly full, so the push key would leave too little room for the "+
			"webhook's and the channels' deliveries; remove a channel first", ErrConflict)
	}
	keys, err := m.keeper()
	if err != nil {
		return "", err
	}
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", fmt.Errorf("generate push key: %w", err)
	}
	public := base64.RawURLEncoding.EncodeToString(private.PublicKey().Bytes())
	scalar := private.Bytes()
	ciphertext, err := keys.Seal(scalar, []byte(VAPIDContext(public)))
	clear(scalar)
	if err != nil {
		return "", errors.New("push key could not be encrypted")
	}
	s.VAPIDPublicKey, s.VAPIDCiphertext = public, ciphertext
	if err := m.save(ctx, s); err != nil {
		return "", err
	}
	return public, nil
}

// SubscribePush stores a browser's push subscription as a channel of its own,
// on, and reports whether it was new. It sends nothing. The same endpoint
// subscribed again is the same channel, turned on: with the same keys only
// that changes; with new keys they replace the old ones and that channel's
// queue is cancelled, as any destination change cancels it.
func (m *Manager) SubscribePush(ctx context.Context, request PushSubscriptionRequest) (ChannelView, bool, error) {
	if err := validChannelName(request.Name); err != nil {
		return ChannelView{}, false, InputError{err}
	}
	d := channelSecret{Endpoint: strings.TrimSpace(request.Endpoint)}
	for _, key := range []struct {
		to   *string
		from string
	}{{&d.P256dh, request.Keys.P256dh}, {&d.Auth, request.Keys.Auth}} {
		if raw, err := decodePushKey(strings.TrimSpace(key.from)); err == nil {
			*key.to = base64.RawURLEncoding.EncodeToString(raw)
		} else {
			*key.to = key.from
		}
	}
	if err := validateSecret(ChannelPush, d, false); err != nil {
		return ChannelView{}, false, InputError{err}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return ChannelView{}, false, err
	}
	if s.VAPIDPublicKey == "" || request.PublicKey != s.VAPIDPublicKey {
		return ChannelView{}, false, InputError{errors.New("this browser subscribed with a push key the controller no longer uses; reload the page and turn push on again")}
	}
	keys, err := m.keeper()
	if err != nil {
		return ChannelView{}, false, err
	}
	pushes := 0
	var c *Channel
	for i := range s.Channels {
		if s.Channels[i].Kind != ChannelPush {
			continue
		}
		pushes++
		if s.Channels[i].EndpointID != pushEndpointID(d.Endpoint) {
			continue
		}
		stored, err := m.channelSecret(s.Channels[i])
		if err != nil {
			return ChannelView{}, false, err
		}
		if stored.Endpoint == d.Endpoint {
			if stored == d {
				if !s.Channels[i].Status.Enabled {
					s.Channels[i].Status.Enabled = true
					if err := m.save(ctx, s); err != nil {
						return ChannelView{}, false, err
					}
				}
				return channelView(s.Channels[i]), false, nil
			}
			c = &s.Channels[i]
		}
	}
	created := c == nil
	if created {
		if pushes >= MaxPushSubscriptions {
			return ChannelView{}, false, fmt.Errorf("%w: at most %d browsers can receive push alerts; remove one first", ErrConflict, MaxPushSubscriptions)
		}
		s.NextChannelID++
		s.Channels = append(s.Channels, Channel{ID: s.NextChannelID, Kind: ChannelPush, Name: strings.TrimSpace(request.Name),
			EndpointID: pushEndpointID(d.Endpoint), Status: Delivery{Configured: true, Enabled: true, Host: channelHost(ChannelPush, d)}})
		c = &s.Channels[len(s.Channels)-1]
	}
	plain, _ := json.Marshal(d)
	ciphertext, err := keys.Seal(plain, []byte(ChannelContext(c.ID, c.Kind)))
	clear(plain)
	if err != nil {
		return ChannelView{}, false, errors.New("push subscription could not be encrypted")
	}
	c.Ciphertext = ciphertext
	c.Status.Enabled = true
	c.Status.LastAttemptAt, c.Status.LastSuccessAt, c.Status.LastError = nil, nil, ""
	id := c.ID
	if err := admitDestination(&s, c); err != nil {
		return ChannelView{}, false, err
	}
	m.cancelQueued(&s, id, 0)
	if err := m.save(ctx, s); err != nil {
		return ChannelView{}, false, err
	}
	return channelView(*s.channel(id)), created, nil
}

// dropGonePush removes a push subscription its push service reported gone,
// with its queue, and remembers the removal so the Delivery tab can say why
// that browser's card went away.
func (m *Manager) dropGonePush(s *PersistentState, id, now int64) {
	c := s.channel(id)
	if c == nil || c.Kind != ChannelPush {
		return
	}
	s.PushRemoved = append(s.PushRemoved, PushRemoval{Name: c.Name, Host: c.Status.Host, At: now})
	if len(s.PushRemoved) > maxPushRemoved {
		s.PushRemoved = s.PushRemoved[len(s.PushRemoved)-maxPushRemoved:]
	}
	m.removeChannel(s, id)
}

// pushMessage is the whole of what a push carries, encrypted for the
// subscribed browser: the urgency and condition in the title, the device in
// the body, the incident number the worker opens on a click, and when. Rule
// names, measured values, reasons, categories and addresses stay out.
type pushMessage struct {
	V        int    `json:"v"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Incident int64  `json:"incident"`
	At       int64  `json:"at"`
}

// PushPayload is n as the JSON a push carries (pushMessage).
func PushPayload(n Notification) []byte {
	message := pushMessage{V: 1, Title: "oonfeeWRT test notification", Body: "Push alerts reach this browser. No incident caused this test.", At: n.At}
	if n.Event != "test" {
		incident := n.Incident
		device := incident.DeviceName
		if incident.Condition == ClientOffline {
			// An unnamed client is named by its MAC in the app, and a name may
			// hold one; an address stays out of a push.
			device = strings.Join(strings.Fields(macText.ReplaceAllString(device, " ")), " ")
			if device == "" {
				device = "Unnamed client"
			}
		}
		switch {
		case incident.Condition == SpeedBelowPlan:
			device = "Measured from the controller host"
		case device == "":
			device = fmt.Sprintf("Device %d", incident.DeviceID)
		case utf8.RuneCountInString(device) > pushNameLimit:
			device = string([]rune(device)[:pushNameLimit-1]) + "…"
		}
		message.Incident, message.Body = incident.ID, device
		message.Title = wordOr(urgencyWords, incident.Urgency) + ": " + wordOr(conditionWords, incident.Condition)
		if _, known := urgencyWords[incident.Urgency]; !known {
			message.Title = "Critical: " + wordOr(conditionWords, incident.Condition)
		}
		if n.Event == "resolved" {
			message.Title = "Recovered: " + wordOr(conditionWords, incident.Condition)
		}
	}
	payload, _ := json.Marshal(message)
	return payload
}

// macText finds a 48-bit MAC anywhere in a name, also run into a word
// ("cam00-11-32-aa-bb-01"): written with colons or dashes, in dotted groups
// of four ("0011.32aa.bb01"), or as twelve hex digits ("001132aabb01").
var macText = regexp.MustCompile(`(?i)[0-9a-f]{2}(?:[:-][0-9a-f]{2}){5}|[0-9a-f]{4}(?:\.[0-9a-f]{4}){2}|[0-9a-f]{12}`)

// pushUrgency is the RFC 8030 Urgency header: a firing critical incident, or
// one whose urgency this build does not know, is high; warning and a test
// normal; info and a recovery low, which a phone may hold until it is on
// power or Wi-Fi.
func pushUrgency(n Notification) webpush.Urgency {
	switch {
	case n.Event == "test":
		return webpush.UrgencyNormal
	case n.Event == "resolved":
		return webpush.UrgencyLow
	case n.Incident.Urgency == UrgencyWarning:
		return webpush.UrgencyNormal
	case n.Incident.Urgency == UrgencyInfo:
		return webpush.UrgencyLow
	}
	return webpush.UrgencyHigh
}

// pushClient sends the library's one request through the pinned client, only
// to the endpoint's host, and records that it got that far.
type pushClient struct {
	client *http.Client
	host   string
	called *bool
}

func (c pushClient) Do(request *http.Request) (*http.Response, error) {
	*c.called = true
	if request.URL.Host != c.host {
		return nil, errors.New("push request to another host")
	}
	request.Header.Set("User-Agent", "oonfeeWRT-alerts/1")
	return c.client.Do(request)
}

func (t ChannelTransport) sendPush(ctx context.Context, target ChannelTarget, n Notification) error {
	u, err := ValidatePushEndpoint(target.Endpoint)
	if err != nil || validPushKeys(target.P256dh, target.Auth) != nil {
		return DeliveryError("The stored push subscription is not valid.")
	}
	if target.VAPIDPublic == "" || target.VAPIDPrivate == "" {
		return DeliveryError("The controller's push key could not be read. Check that the controller keyring is available.")
	}
	host := strings.ToLower(u.Hostname())
	ips, refused, err := t.resolve(ctx, host, pushAddress)
	if err != nil {
		return DeliveryError(fmt.Sprintf("The push service %s could not be resolved.", host))
	}
	if len(refused) > 0 {
		return DeliveryError(fmt.Sprintf("The push service %s resolves to a non-public address, so nothing was sent.", host))
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	client := pinnedClient(host, port, ips, t.Dial, t.RootCAs)
	defer client.Transport.(*http.Transport).CloseIdleConnections()
	// The library takes the VAPID audience from the endpoint's authority as
	// written, so the endpoint is given the HTTPS origin's form of it: the
	// host in lower case, the port in decimal and omitted when it is 443.
	// The path and query are left exactly as the browser gave them.
	authority := host
	if strings.Contains(authority, ":") {
		authority = "[" + authority + "]"
	}
	if n, err := strconv.Atoi(port); err == nil && n != 443 {
		authority += ":" + strconv.Itoa(n)
	}
	// Only the authority is replaced: everything from the first "/" or "?"
	// after it is copied as the browser wrote it, whatever the host spelling.
	rest := target.Endpoint[strings.Index(target.Endpoint, "//")+2:]
	if end := strings.IndexAny(rest, "/?"); end >= 0 {
		rest = rest[end:]
	} else {
		rest = ""
	}
	endpoint := "https://" + authority + rest
	payload := PushPayload(n)
	called := false
	// The full slice expression leaves no spare capacity: webpush-go v1.4.0
	// appends its padding to the message slice it is given.
	response, err := webpush.SendNotificationWithContext(ctx, payload[:len(payload):len(payload)],
		&webpush.Subscription{Endpoint: endpoint, Keys: webpush.Keys{Auth: target.Auth, P256dh: target.P256dh}},
		&webpush.Options{HTTPClient: pushClient{client: client, host: authority, called: &called}, RecordSize: pushRecordSize,
			Subscriber: pushSubscriber, TTL: PushTTL, Urgency: pushUrgency(n),
			VAPIDPublicKey: target.VAPIDPublic, VAPIDPrivateKey: target.VAPIDPrivate})
	if err != nil {
		if !called {
			return DeliveryError("The notification could not be encrypted for this browser.")
		}
		return DeliveryError(fmt.Sprintf("Could not connect to the push service %s over HTTPS.", host))
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, responseLimit))
	switch code := response.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusNotFound || code == http.StatusGone:
		return ErrPushGone
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return DeliveryError(fmt.Sprintf("The push service refused the controller's signature (HTTP %d). Turn push off and on again in that browser.", code))
	case code == http.StatusRequestEntityTooLarge:
		return DeliveryError("The push service refused the notification as too large (HTTP 413).")
	case code == http.StatusTooManyRequests:
		return DeliveryError("The push service is rate-limiting the controller (HTTP 429).")
	default:
		return DeliveryError(fmt.Sprintf("The push service answered HTTP %d.", code))
	}
}
