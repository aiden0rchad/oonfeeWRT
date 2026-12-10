package alerts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The channel kinds beside the webhook. Each channel has its own outbox, so a
// dead or slow one never holds up the webhook or another channel.
const (
	ChannelNtfy     = "ntfy"
	ChannelTelegram = "telegram"
	// MaxChannels bounds the channels beside the webhook.
	MaxChannels = 4
	// ChannelQueueLimit bounds each channel's outbox. Notices leave it within
	// 30 minutes (expiry) or three attempts, so only a burst fills it, and a
	// full outbox refuses that channel's notices alone.
	ChannelQueueLimit = 50
	// TelegramHost is the only host a Telegram channel sends to.
	TelegramHost = "api.telegram.org"
)

// Channel is an ntfy, Telegram or Web Push destination with its own outbox.
// Status carries the same delivery facts the webhook's Delivery does;
// Configured is always true. Ciphertext seals every destination detail
// (channelSecret). EndpointID names a push subscription's endpoint without
// revealing it (pushEndpointID); other kinds have none.
type Channel struct {
	ID         int64            `json:"id"`
	Kind       string           `json:"kind"`
	Name       string           `json:"name"`
	EndpointID string           `json:"endpoint_id,omitempty"`
	Status     Delivery         `json:"status"`
	Ciphertext []byte           `json:"ciphertext"`
	Queue      []QueuedDelivery `json:"queue"`
}

// ChannelOutcome is one channel's delivery state for the latest event an
// incident queued: pending, sent, failed or cancelled. The webhook's is the
// incident's own DeliveryState.
type ChannelOutcome struct {
	Channel int64  `json:"channel"`
	State   string `json:"state"`
}

// ChannelView is a channel as the API returns it: no secret, no ciphertext.
// Revision names the saved destination without revealing it: it changes
// exactly when the destination does, so a test result shown for one
// revision is never shown beside another, whichever session changed it.
type ChannelView struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	Host          string `json:"host"`
	Revision      string `json:"revision"`
	EndpointID    string `json:"endpoint_id,omitempty"`
	Enabled       bool   `json:"enabled"`
	Queued        int    `json:"queued"`
	LastAttemptAt *int64 `json:"last_attempt_at"`
	LastSuccessAt *int64 `json:"last_success_at"`
	LastError     string `json:"last_error"`
}

func channelView(c Channel) ChannelView {
	// The ciphertext is sealed afresh, with a random nonce, only when the
	// destination changes, so its digest is a revision that discloses nothing.
	digest := sha256.Sum256(c.Ciphertext)
	return ChannelView{ID: c.ID, Kind: c.Kind, Name: c.Name, Host: c.Status.Host, Revision: hex.EncodeToString(digest[:8]),
		EndpointID: c.EndpointID, Enabled: c.Status.Enabled, Queued: len(c.Queue), LastAttemptAt: c.Status.LastAttemptAt,
		LastSuccessAt: c.Status.LastSuccessAt, LastError: c.Status.LastError}
}

// PrivateNtfyView is the owner's setting that lets an ntfy channel use a
// private-address server (D24), and who last changed it.
type PrivateNtfyView struct {
	Allowed   bool   `json:"allowed"`
	ChangedAt *int64 `json:"changed_at"`
	ChangedBy string `json:"changed_by"`
}

func privateNtfyView(s PersistentState) PrivateNtfyView {
	view := PrivateNtfyView{Allowed: s.PrivateNtfyAllowed, ChangedBy: s.PrivateNtfyChangedBy}
	if s.PrivateNtfyChangedAt != 0 {
		at := s.PrivateNtfyChangedAt
		view.ChangedAt = &at
	}
	return view
}

// channelSecret is what a channel's ciphertext seals: for ntfy the server URL,
// topic and optional access token; for Telegram the bot token and chat ID;
// for Web Push the browser's endpoint and its two keys.
type channelSecret struct {
	ServerURL string `json:"server_url,omitempty"`
	Topic     string `json:"topic,omitempty"`
	Token     string `json:"token,omitempty"`
	ChatID    string `json:"chat_id,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	P256dh    string `json:"p256dh,omitempty"`
	Auth      string `json:"auth,omitempty"`
}

// ChannelTarget is a channel's destination as a sender needs it.
type ChannelTarget struct {
	Kind      string
	ServerURL string
	Topic     string
	Token     string
	ChatID    string
	// A push subscription, and the controller's VAPID key pair to sign for it.
	Endpoint     string
	P256dh       string
	Auth         string
	VAPIDPublic  string
	VAPIDPrivate string
	// AllowPrivate is the owner's private-ntfy setting when the send was
	// claimed; only an ntfy send reads it.
	AllowPrivate bool
	// Dispatch, when set, is asked after an ntfy server is resolved and
	// before connecting, with whether any of its addresses needs the
	// private-ntfy setting; false means send nothing.
	Dispatch func(private bool) bool
}

// ChannelSender delivers one notification to one channel.
type ChannelSender func(context.Context, ChannelTarget, Notification) error

// ChannelContext is the authenticated context a channel's secret is sealed
// under; it names the channel and its kind, so no ciphertext can be moved to
// another channel or read as another kind.
func ChannelContext(id int64, kind string) string {
	return fmt.Sprintf("oonfeewrt:alert-channel:v1:%d:%s", id, kind)
}

// ChannelRequest creates or changes a channel. A nil secret field keeps the
// stored value on a change; on create, an ntfy channel needs server_url and
// topic, a Telegram channel token and chat_id. An empty token removes an ntfy
// access token.
type ChannelRequest struct {
	Kind      string  `json:"kind"`
	Name      string  `json:"name"`
	Enabled   bool    `json:"enabled"`
	ServerURL *string `json:"server_url"`
	Topic     *string `json:"topic"`
	Token     *string `json:"token"`
	ChatID    *string `json:"chat_id"`
}

var (
	ntfyTopicPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	telegramTokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{30,64}$`)
	telegramUserPattern  = regexp.MustCompile(`^@[A-Za-z][A-Za-z0-9_]{4,31}$`)
)

// telegramChat is a chat ID as the Bot API takes it: a @channel name as a
// JSON string, a numeric ID as a JSON integer. A number must be a canonical
// non-zero signed 64-bit integer, so it is never sent as a JSON number
// Telegram cannot read (a leading zero) or one out of range.
func telegramChat(id string) (json.RawMessage, bool) {
	if telegramUserPattern.MatchString(id) {
		return json.RawMessage(strconv.Quote(id)), true
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n == 0 || strconv.FormatInt(n, 10) != id {
		return nil, false
	}
	return json.RawMessage(id), true
}

// ErrPrivateNtfyOff is returned for an ntfy server at a private address while
// the owner's private-ntfy setting is off.
var ErrPrivateNtfyOff = errors.New("ntfy server URL: this server is at a private address or .local name, and private ntfy servers are off (Alerts → Delivery → Private ntfy servers)")

// InputError is a channel request the controller refuses as written. Its
// text names the field and holds no secret, so it can be shown as is.
type InputError struct{ Err error }

func (e InputError) Error() string { return e.Err.Error() }
func (e InputError) Unwrap() error { return e.Err }

func validChannelName(name string) error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 40 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("channel name must contain 1–40 characters without control characters")
	}
	return nil
}

// privateAddress is an address the private-ntfy setting opens: RFC 1918 IPv4
// and fc00::/7 IPv6 unique local addresses, less ntfyBlockedNetworks.
// Loopback, link-local (the cloud metadata address included), shared CGNAT
// space and every reserved range stay closed.
func privateAddress(ip netip.Addr) bool {
	return ip.Unmap().IsPrivate()
}

// ntfyBlockedNetworks are never an ntfy destination, whatever the setting,
// on top of what publicAddress refuses: the deprecated IPv4-compatible and
// IPv4-translated IPv6 forms (which would carry any IPv4 address, loopback
// included), deprecated site-local space, the retired 6bone test range and
// the newer IPv6 documentation range (both inside 2000::/3), the deprecated
// 6to4 relay anycast range, and the AWS IPv6 metadata address, which sits
// inside fc00::/7.
var ntfyBlockedNetworks = []netip.Prefix{
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("3ffe::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

// globalUnicastV6 is the only IPv6 space IANA allocates for global unicast;
// the rest (4000::/3 and up, below fc00::/7) is reserved.
var globalUnicastV6 = netip.MustParsePrefix("2000::/3")

// ntfyAddress is the address rule an ntfy send uses: public, or private when
// the setting is on, and never a zoned address or one in
// ntfyBlockedNetworks. A public IPv6 address must also be in 2000::/3. The
// webhook and Telegram keep publicAddress.
func ntfyAddress(allowPrivate bool) func(netip.Addr) bool {
	return func(ip netip.Addr) bool {
		ip = ip.Unmap()
		if ip.Zone() != "" {
			return false
		}
		for _, prefix := range ntfyBlockedNetworks {
			if prefix.Contains(ip) {
				return false
			}
		}
		public := publicAddress(ip) && (ip.Is4() || globalUnicastV6.Contains(ip))
		return public || allowPrivate && privateAddress(ip)
	}
}

// ntfyPrivateOnly reports whether ip is refused only because the setting is
// off, so the refusal can name the setting rather than say "never".
func ntfyPrivateOnly(ip netip.Addr) bool {
	return !ntfyAddress(false)(ip) && ntfyAddress(true)(ip)
}

// ValidateNtfyURL checks an ntfy server URL without resolving DNS: HTTPS, no
// user information, query or fragment, an optional base path. A literal
// address must be public, or private when allowPrivate is set. A .local name
// needs the setting too; every name's DNS answers are checked at send time.
func ValidateNtfyURL(raw string, allowPrivate bool) (*url.URL, error) {
	if len(raw) > 512 {
		return nil, errors.New("ntfy server URL is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("ntfy server URL must be an absolute HTTPS URL without user information, query or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("ntfy server port is invalid")
		}
	}
	host := ntfyHost(u)
	if strings.ContainsAny(host, "%\\ \t\r\n") || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, errLocalNtfy
	}
	if !allowPrivate && strings.HasSuffix(host, ".local") {
		return nil, ErrPrivateNtfyOff
	}
	if ip, err := netip.ParseAddr(host); err == nil && !ntfyAddress(allowPrivate)(ip) {
		if !allowPrivate && ntfyPrivateOnly(ip) {
			return nil, ErrPrivateNtfyOff
		}
		return nil, errLocalNtfy
	}
	return u, nil
}

// ntfyHost is the server URL's host as the address rules compare it.
func ntfyHost(u *url.URL) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// errLocalNtfy refuses the addresses no setting opens, and says what to use.
var errLocalNtfy = errors.New("ntfy server URL: localhost, loopback, link-local, shared and reserved addresses are never allowed. " +
	"Use the ntfy server's LAN name or address instead; a private address also needs Private ntfy servers allowed")

// validateSecret checks a channel's complete destination.
func validateSecret(kind string, d channelSecret, allowPrivate bool) error {
	switch kind {
	case ChannelNtfy:
		if _, err := ValidateNtfyURL(d.ServerURL, allowPrivate); err != nil {
			return err
		}
		if !ntfyTopicPattern.MatchString(d.Topic) {
			return errors.New("ntfy topic must be 1–64 letters, digits, '-' or '_'")
		}
		if len(d.Token) > 256 || strings.IndexFunc(d.Token, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
			return errors.New("ntfy access token must be at most 256 printable characters without spaces")
		}
		if d.ChatID != "" || d.Endpoint != "" || d.P256dh != "" || d.Auth != "" {
			return errors.New("an ntfy channel has no chat ID or push subscription")
		}
	case ChannelTelegram:
		if !telegramTokenPattern.MatchString(d.Token) {
			return errors.New("Telegram bot token must look like 123456789:ABC… as BotFather gives it")
		}
		if _, ok := telegramChat(d.ChatID); !ok {
			return errors.New("Telegram chat ID must be a number such as -1001234567890 (no leading zeros), or @channelname")
		}
		if d.ServerURL != "" || d.Topic != "" || d.Endpoint != "" || d.P256dh != "" || d.Auth != "" {
			return errors.New("a Telegram channel has no server URL, topic or push subscription")
		}
	case ChannelPush:
		if _, err := ValidatePushEndpoint(d.Endpoint); err != nil {
			return err
		}
		if err := validPushKeys(d.P256dh, d.Auth); err != nil {
			return err
		}
		if d.ServerURL != "" || d.Topic != "" || d.Token != "" || d.ChatID != "" {
			return errors.New("a push subscription has no server URL, topic, token or chat ID")
		}
	default:
		return errors.New("channel kind must be ntfy or telegram")
	}
	return nil
}

// channelHost is the host a channel's view shows.
func channelHost(kind string, d channelSecret) string {
	raw := d.ServerURL
	switch kind {
	case ChannelTelegram:
		return TelegramHost
	case ChannelPush:
		raw = d.Endpoint
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ValidateChannelSecret authenticates a channel's unsealed contents for
// recovery without returning any secret. The private-ntfy setting is not
// applied: a stored private server stays valid, and each send applies the
// setting in force then.
func ValidateChannelSecret(plain []byte, kind, host, endpointID string) error {
	var d channelSecret
	if json.Unmarshal(plain, &d) != nil || validateSecret(kind, d, true) != nil || channelHost(kind, d) != host ||
		kind == ChannelPush && pushEndpointID(d.Endpoint) != endpointID {
		return errors.New("stored channel destination is invalid")
	}
	return nil
}

func (s *PersistentState) channel(id int64) *Channel {
	if i := channelIndex(*s, id); i >= 0 {
		return &s.Channels[i]
	}
	return nil
}

func channelIndex(s PersistentState, id int64) int {
	for i := range s.Channels {
		if s.Channels[i].ID == id {
			return i
		}
	}
	return -1
}

func (m *Manager) keeper() (Keeper, error) {
	if m.Keys == nil || m.Keys() == nil {
		return nil, errors.New("notification keyring is unavailable")
	}
	return m.Keys(), nil
}

func (m *Manager) channelSecret(c Channel) (channelSecret, error) {
	keys, err := m.keeper()
	if err != nil {
		return channelSecret{}, err
	}
	plain, err := keys.Unseal(c.Ciphertext, []byte(ChannelContext(c.ID, c.Kind)))
	if err != nil {
		return channelSecret{}, errors.New("channel destination could not be decrypted")
	}
	defer clear(plain)
	var d channelSecret
	if json.Unmarshal(plain, &d) != nil {
		return channelSecret{}, errors.New("channel destination is invalid")
	}
	return d, nil
}

func targetOf(kind string, d channelSecret, allowPrivate bool) ChannelTarget {
	return ChannelTarget{Kind: kind, ServerURL: d.ServerURL, Topic: d.Topic, Token: d.Token, ChatID: d.ChatID,
		Endpoint: d.Endpoint, P256dh: d.P256dh, Auth: d.Auth, AllowPrivate: allowPrivate}
}

// withPushKey adds the controller's VAPID key pair to a push target. An error
// is a DeliveryError, so it is what the channel's last error shows.
func (m *Manager) withPushKey(s PersistentState, target *ChannelTarget) error {
	if target.Kind != ChannelPush {
		return nil
	}
	var err error
	if target.VAPIDPublic, target.VAPIDPrivate, err = m.vapid(s); err != nil {
		return DeliveryError("The controller's push key could not be read. Check that the controller keyring is available.")
	}
	return nil
}

// otherChannels counts the ntfy and Telegram channels, which MaxChannels
// bounds; push subscriptions have their own bound.
func otherChannels(s PersistentState) int {
	n := 0
	for _, c := range s.Channels {
		if c.Kind != ChannelPush {
			n++
		}
	}
	return n
}

// admitDestination refuses a new or changed destination for c unless the
// room every outbox's claims and outcomes need (ClaimReserve each, the
// webhook's included) is still free after it: an evaluation can shed channel
// notices, outcomes and errors, but not a channel's configuration, so a
// channel saved into that room could leave the webhook unable to record a
// claim. It is checked before anything is withdrawn, with c's queue gone as
// the save leaves it.
func admitDestination(s *PersistentState, c *Channel) error {
	queue := c.Queue
	c.Queue = nil
	raw, err := json.Marshal(s)
	c.Queue = queue
	if err != nil {
		return err
	}
	if len(raw) > MaxSavedStateBytes-ClaimReserve*(len(s.Channels)+1) {
		return fmt.Errorf("%w: alert storage is nearly full, so this channel would leave too little room "+
			"for the webhook's and the channels' deliveries; remove a channel first", ErrConflict)
	}
	return nil
}

// SaveChannel creates channel id 0 or changes channel id. It sends nothing.
// Like a webhook change, any save cancels that channel's queued notices, so
// no old event is replayed to a changed destination; no other outbox is
// touched.
func (m *Manager) SaveChannel(ctx context.Context, id int64, request ChannelRequest) (ChannelView, error) {
	if err := validChannelName(request.Name); err != nil {
		return ChannelView{}, InputError{err}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return ChannelView{}, err
	}
	var d channelSecret
	c := s.channel(id)
	switch {
	case id == 0:
		if otherChannels(s) >= MaxChannels {
			return ChannelView{}, fmt.Errorf("%w: at most %d ntfy and Telegram channels are supported", ErrConflict, MaxChannels)
		}
		if request.Kind != ChannelNtfy && request.Kind != ChannelTelegram {
			return ChannelView{}, InputError{errors.New("channel kind must be ntfy or telegram")}
		}
		s.NextChannelID++
		s.Channels = append(s.Channels, Channel{ID: s.NextChannelID, Kind: request.Kind})
		c = &s.Channels[len(s.Channels)-1]
	case c == nil:
		return ChannelView{}, ErrNotFound
	default:
		if request.Kind != "" && request.Kind != c.Kind {
			return ChannelView{}, InputError{errors.New("a channel's kind cannot change; add a new channel instead")}
		}
		push := c.Kind == ChannelPush
		if push && (request.ServerURL != nil || request.Topic != nil || request.Token != nil || request.ChatID != nil) {
			return ChannelView{}, InputError{errors.New("a push subscription's destination comes from its browser; only its name and automatic alerts can change")}
		}
		// Turning a channel off or renaming it must work even when its keyring
		// cannot be opened or its stored server is no longer allowed: neither
		// needs the secret. A push subscription's destination never changes
		// here, so renaming or turning it on needs no secret either.
		if push || !request.Enabled && request.ServerURL == nil && request.Topic == nil && request.Token == nil && request.ChatID == nil {
			c.Name, c.Status.Enabled = strings.TrimSpace(request.Name), request.Enabled
			if !request.Enabled {
				m.cancelQueued(&s, id, 0)
			}
			if err := m.save(ctx, s); err != nil {
				return ChannelView{}, err
			}
			return channelView(*s.channel(id)), nil
		}
		if d, err = m.channelSecret(*c); err != nil {
			return ChannelView{}, err
		}
	}
	previous := d
	for _, field := range []struct {
		to   *string
		from *string
	}{{&d.ServerURL, request.ServerURL}, {&d.Topic, request.Topic}, {&d.Token, request.Token}, {&d.ChatID, request.ChatID}} {
		if field.from != nil {
			*field.to = strings.TrimSpace(*field.from)
		}
	}
	if err := validateSecret(c.Kind, d, s.PrivateNtfyAllowed); err != nil {
		return ChannelView{}, InputError{err}
	}
	c.Name = strings.TrimSpace(request.Name)
	c.Status.Configured, c.Status.Enabled, c.Status.Host = true, request.Enabled, channelHost(c.Kind, d)
	// Only a changed destination is sealed again, so the revision stays put
	// across a rename or an enable. The last attempt, success and error were
	// the old destination's; the incidents keep their outcomes, but the card
	// starts again from "Not yet".
	if d != previous || c.Ciphertext == nil {
		keys, err := m.keeper()
		if err != nil {
			return ChannelView{}, err
		}
		plain, _ := json.Marshal(d)
		ciphertext, err := keys.Seal(plain, []byte(ChannelContext(c.ID, c.Kind)))
		clear(plain)
		if err != nil {
			return ChannelView{}, errors.New("channel destination could not be encrypted")
		}
		c.Ciphertext = ciphertext
		c.Status.LastAttemptAt, c.Status.LastSuccessAt, c.Status.LastError = nil, nil, ""
	}
	saved := c.ID
	if id == 0 || d != previous {
		if err := admitDestination(&s, c); err != nil {
			return ChannelView{}, err
		}
	}
	m.cancelQueued(&s, saved, 0)
	if err := m.save(ctx, s); err != nil {
		return ChannelView{}, err
	}
	return channelView(*s.channel(saved)), nil
}

// DeleteChannel removes a channel, its queued notices and its outcomes on
// every incident. Nothing is sent. For a push subscription this deletes the
// stored endpoint and keys: the controller can no longer reach that browser.
func (m *Manager) DeleteChannel(ctx context.Context, id int64) (ChannelView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return ChannelView{}, err
	}
	index := channelIndex(s, id)
	if index < 0 {
		return ChannelView{}, ErrNotFound
	}
	removed := channelView(s.Channels[index])
	m.removeChannel(&s, id)
	return removed, m.save(ctx, s)
}

// removeChannel drops channel id with its queue, withdrawing a send in
// progress, and its outcomes and clocks on every incident and rule.
func (m *Manager) removeChannel(s *PersistentState, id int64) {
	m.cancelQueued(s, id, 0)
	dropChannel(s, id)
}

// dropChannel removes channel id, its outcomes on every incident and its
// clocks on every rule. Its queue goes with it, unsent.
func dropChannel(s *PersistentState, id int64) {
	index := channelIndex(*s, id)
	if index < 0 {
		return
	}
	s.Channels = append(s.Channels[:index], s.Channels[index+1:]...)
	for i := range s.Incidents {
		var outcomes []ChannelOutcome
		for _, o := range s.Incidents[i].Channels {
			if o.Channel != id {
				outcomes = append(outcomes, o)
			}
		}
		s.Incidents[i].Channels = outcomes
	}
	for i := range s.Rules {
		var clocks []RuleChannel
		for _, c := range s.Rules[i].Channels {
			if c.Channel != id {
				clocks = append(clocks, c)
			}
		}
		s.Rules[i].Channels = clocks
	}
}

// TestChannel sends one test notification to a channel, enabled or not,
// outside the lock and outside every outbox: nothing is queued, retried or
// recorded on the channel, and no other channel waits on it. The send is
// registered in flight like a claimed notice, so a write that changes or
// removes the channel, or blocks private ntfy servers, stops it before the
// write commits. Every send failure is a DeliveryError, a destination that
// cannot be read included, so any other error is the controller's own.
func (m *Manager) TestChannel(ctx context.Context, id int64) error {
	token, err := claimToken()
	if err != nil {
		return err
	}
	m.mu.Lock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	c := s.channel(id)
	if c == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	kind, revision := c.Kind, c.Ciphertext
	d, err := m.channelSecret(*c)
	if err != nil {
		m.mu.Unlock()
		return DeliveryError("The test was not sent: the channel's destination could not be read. Check that the controller keyring is available.")
	}
	target := targetOf(kind, d, s.PrivateNtfyAllowed)
	if err := m.withPushKey(s, &target); err != nil {
		m.mu.Unlock()
		return DeliveryError("The test was not sent: " + string(err.(DeliveryError)))
	}
	notice := Notification{EventID: "oonfeewrt-test-" + token, Event: "test", At: m.Now().Unix()}
	sendCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if m.inflight == nil {
		m.inflight = map[string]*inflightSend{}
	}
	send := &inflightSend{channel: id, kind: kind, test: true, cancel: cancel}
	m.inflight[token] = send
	target.Dispatch = m.dispatch(send)
	m.mu.Unlock()
	sendErr := m.SendChannel(sendCtx, target, notice)
	m.mu.Lock()
	defer m.mu.Unlock()
	withdrawn := send.withdrawn
	delete(m.inflight, token)
	switch {
	case sendErr == nil:
		return nil
	case withdrawn:
		return DeliveryError("The test was stopped because this channel or the private ntfy setting changed while it was being sent. Nothing was confirmed; send it again.")
	case errors.Is(sendErr, ErrPushGone):
		// The subscription the test reached is gone: it is dropped now, as a
		// queued notice's would be, unless it changed during the test. The
		// push service has answered, so a caller that hangs up now does not
		// keep the gone subscription.
		dropCtx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		s, err := m.Store.LoadAlertState(dropCtx)
		if err != nil {
			return err
		}
		if c := s.channel(id); c != nil && bytes.Equal(c.Ciphertext, revision) {
			m.dropGonePush(&s, id, m.Now().Unix())
			if err := m.save(dropCtx, s); err != nil {
				return err
			}
		}
	}
	return DeliveryError(channelFailure(kind, sendErr))
}

// Audit is an audit record a repository commits together with the state.
type Audit struct {
	Event    string
	Severity string
	Detail   map[string]any
}

// PrivateNtfyScope is what the private-ntfy setting opens, as the audit
// record and the form state it.
const PrivateNtfyScope = "ntfy channels only: private addresses (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7) and .local names; loopback, link-local, shared and reserved addresses stay blocked; the webhook and Telegram stay public-only"

// SetPrivateNtfy turns the owner's private-ntfy setting on or off (D24) and
// commits its audit record in the same write. Nothing else changes: the
// webhook and Telegram keep the public-only boundary either way. Blocking
// withdraws, before the write commits, every ntfy send in progress, test
// sends included, that is connecting to a private server; a withdrawn notice
// counts as a failed attempt and keeps its lease, so a server that may
// already have accepted it is not sent it again at once. A send already
// connecting to a public server is left to finish. One that has not yet
// resolved its server is refused a private one when it does (dispatch).
// Allowing withdraws nothing. A request that changes nothing writes nothing
// and reports false.
func (m *Manager) SetPrivateNtfy(ctx context.Context, allowed bool, actorID int64, actor string) (PrivateNtfyView, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.Store.LoadAlertState(ctx)
	if err != nil {
		return PrivateNtfyView{}, false, err
	}
	if s.PrivateNtfyAllowed == allowed {
		return privateNtfyView(s), false, nil
	}
	previous := s.PrivateNtfyAllowed
	s.PrivateNtfyAllowed, s.PrivateNtfyChangedAt, s.PrivateNtfyChangedBy = allowed, m.Now().Unix(), actor
	event, severity := "alert_private_ntfy.disable", "info"
	if allowed {
		event, severity = "alert_private_ntfy.enable", "warning"
	}
	hosts := []string{}
	for _, c := range s.Channels {
		if c.Kind == ChannelNtfy {
			hosts = append(hosts, c.Status.Host)
		}
	}
	audit := Audit{Event: event, Severity: severity, Detail: map[string]any{
		"actor_admin_id": actorID, "actor_username": actor, "previous": previous, "allowed": allowed,
		"ntfy_hosts": hosts, "scope": PrivateNtfyScope,
	}}
	var revoked, stopped []*inflightSend
	if !allowed {
		m.withdraw(func(send *inflightSend) bool {
			switch {
			case send.kind != ChannelNtfy:
				return false
			case !send.gated:
				if !send.revoked {
					send.revoked = true
					revoked = append(revoked, send)
				}
				return false
			}
			if send.private {
				send.attempted = true
				stopped = append(stopped, send)
			}
			return send.private
		})
	}
	if err := m.settle(m.Store.SaveAlertStateAudited(ctx, s, audit)); err != nil {
		// The setting stays on, so a send not yet at the gate may still use it,
		// and a send this write stopped is not counted as a refused attempt:
		// it is uncertain (settle), and keeps its lease uncounted.
		for _, send := range revoked {
			send.revoked = false
		}
		for _, send := range stopped {
			send.attempted = false
		}
		return PrivateNtfyView{}, false, err
	}
	return privateNtfyView(s), true, nil
}
