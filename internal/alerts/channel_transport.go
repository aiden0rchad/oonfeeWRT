package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DeliveryError is a channel send failure whose text holds no secret: no
// URL, topic, token or chat ID. It is what a channel's last error shows.
type DeliveryError string

func (e DeliveryError) Error() string { return string(e) }

// ChannelTransport sends to ntfy and Telegram through the same pinned path as
// the webhook: every DNS answer is checked against the destination's address
// rule, the connection goes only to a checked address, no proxy is used,
// redirects are not followed and TLS is verified. The zero RootCAs uses the
// system roots.
type ChannelTransport struct {
	Resolver interface {
		LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
	}
	Dial    func(context.Context, string, string) (net.Conn, error)
	RootCAs *x509.CertPool
}

// DefaultChannelTransport resolves with the system resolver and dials
// directly.
func DefaultChannelTransport() ChannelTransport {
	dialer := net.Dialer{Timeout: 4 * time.Second}
	return ChannelTransport{Resolver: net.DefaultResolver, Dial: dialer.DialContext}
}

// Send delivers n to target. Every error it returns is a DeliveryError.
func (t ChannelTransport) Send(ctx context.Context, target ChannelTarget, n Notification) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch target.Kind {
	case ChannelNtfy:
		return t.sendNtfy(ctx, target, n)
	case ChannelTelegram:
		return t.sendTelegram(ctx, target, n)
	case ChannelPush:
		return t.sendPush(ctx, target, n)
	}
	return DeliveryError("Unknown channel kind.")
}

const responseLimit = 64 * 1024

// resolve returns host's addresses when every one passes allow. A name with
// any answer outside allow is refused whole, as the webhook does.
func (t ChannelTransport) resolve(ctx context.Context, host string, allow func(netip.Addr) bool) ([]netip.Addr, []netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !allow(ip) {
			return nil, []netip.Addr{ip}, nil
		}
		return []netip.Addr{ip}, nil, nil
	}
	answers, err := t.Resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(answers) == 0 || len(answers) > 64 {
		return nil, nil, errors.New("resolution failed")
	}
	var refused []netip.Addr
	for _, ip := range answers {
		if !allow(ip) {
			refused = append(refused, ip.Unmap())
		}
	}
	if len(refused) > 0 {
		return nil, refused, nil
	}
	return answers, nil, nil
}

// pinnedClient is the webhook's transport for one request: connections go
// only to ips, TLS verifies host, no proxy, no keep-alive, no redirect.
func pinnedClient(host, port string, ips []netip.Addr, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool) *http.Client {
	transport := &http.Transport{
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: roots},
		TLSHandshakeTimeout:    4 * time.Second,
		ResponseHeaderTimeout:  4 * time.Second,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 * 1024,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialValidated(ctx, ips, port, dial)
		},
	}
	return &http.Client{Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (t ChannelTransport) post(ctx context.Context, host, port, rawURL string, ips []netip.Addr, header http.Header, body []byte) (*http.Response, error) {
	client := pinnedClient(host, port, ips, t.Dial, t.RootCAs)
	defer client.Transport.(*http.Transport).CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header = header
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "oonfeeWRT-alerts/1")
	return client.Do(request)
}

func (t ChannelTransport) sendNtfy(ctx context.Context, target ChannelTarget, n Notification) error {
	u, err := ValidateNtfyURL(target.ServerURL, target.AllowPrivate)
	if errors.Is(err, ErrPrivateNtfyOff) {
		return DeliveryError("The ntfy server is at a private address, and private ntfy servers are off (Alerts → Delivery).")
	}
	if err != nil {
		return DeliveryError("The stored ntfy server URL is not allowed.")
	}
	ips, refused, err := t.resolve(ctx, u.Hostname(), ntfyAddress(target.AllowPrivate))
	if err != nil {
		return DeliveryError("The ntfy server's name could not be resolved.")
	}
	if len(refused) > 0 {
		for _, ip := range refused {
			if target.AllowPrivate || !ntfyPrivateOnly(ip) {
				return DeliveryError("The ntfy server resolves to a loopback, link-local, shared or reserved address, which is never allowed.")
			}
		}
		return DeliveryError("The ntfy server resolves to a private address, and private ntfy servers are off (Alerts → Delivery).")
	}
	// Only now is it known whether the server needs the private-ntfy
	// setting; the manager may have turned it off since the claim. A .local
	// name needs it whatever its answers are, as at save time.
	private := strings.HasSuffix(ntfyHost(u), ".local")
	for _, ip := range ips {
		if !ntfyAddress(false)(ip) {
			private = true
		}
	}
	if target.Dispatch != nil && !target.Dispatch(private) {
		return DeliveryError("The ntfy server is at a private address, and private ntfy servers were turned off before the notice was sent, so nothing was sent.")
	}
	title, lines := noticeText(n)
	body, err := json.Marshal(struct {
		Topic    string   `json:"topic"`
		Title    string   `json:"title"`
		Message  string   `json:"message"`
		Priority int      `json:"priority"`
		Tags     []string `json:"tags"`
	}{target.Topic, title, strings.Join(lines, "\n"), NtfyPriority(n), []string{ntfyTag(n)}})
	if err != nil {
		return DeliveryError("The notification could not be encoded.")
	}
	// JSON is published to the server's root, below any base path.
	publish := *u
	publish.Path = strings.TrimSuffix(u.Path, "/") + "/"
	publish.RawPath = ""
	port := u.Port()
	if port == "" {
		port = "443"
	}
	header := http.Header{}
	if target.Token != "" {
		header.Set("Authorization", "Bearer "+target.Token)
	}
	response, err := t.post(ctx, u.Hostname(), port, publish.String(), ips, header, body)
	if err != nil {
		return DeliveryError("Could not connect to the ntfy server over HTTPS. Check the address, the port and its TLS certificate.")
	}
	defer response.Body.Close()
	switch code := response.StatusCode; {
	case code >= 200 && code < 300:
		// Only ntfy's own publish acknowledgement counts: one JSON object,
		// complete and alone in the body, with a message ID, the "message"
		// event and the topic published to. Any other 2xx (a landing page
		// under a wrong base path, a cut-off or oversized answer, trailing
		// data) is not a delivery.
		var answer struct {
			ID    string `json:"id"`
			Event string `json:"event"`
			Topic string `json:"topic"`
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
		if readErr != nil || len(raw) > responseLimit || json.Unmarshal(raw, &answer) != nil ||
			answer.ID == "" || answer.Event != "message" || answer.Topic != target.Topic {
			return DeliveryError(fmt.Sprintf("The server answered HTTP %d but did not confirm an ntfy message. Check the server URL and any base path.", code))
		}
		return nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return DeliveryError(fmt.Sprintf("The ntfy server refused the request (HTTP %d). Check the access token and the topic's permissions.", code))
	case code == http.StatusTooManyRequests:
		return DeliveryError("The ntfy server is rate-limiting the controller (HTTP 429).")
	default:
		return DeliveryError(fmt.Sprintf("The ntfy server answered HTTP %d.", code))
	}
}

func (t ChannelTransport) sendTelegram(ctx context.Context, target ChannelTarget, n Notification) error {
	chat, ok := telegramChat(target.ChatID)
	if !telegramTokenPattern.MatchString(target.Token) || !ok {
		return DeliveryError("The stored Telegram bot token or chat ID is not valid.")
	}
	ips, refused, err := t.resolve(ctx, TelegramHost, publicAddress)
	if err != nil {
		return DeliveryError("api.telegram.org could not be resolved.")
	}
	if len(refused) > 0 {
		return DeliveryError("api.telegram.org resolved to a non-public address, so nothing was sent.")
	}
	type linkPreview struct {
		IsDisabled bool `json:"is_disabled"`
	}
	body, err := json.Marshal(struct {
		ChatID      json.RawMessage `json:"chat_id"`
		Text        string          `json:"text"`
		ParseMode   string          `json:"parse_mode"`
		LinkPreview linkPreview     `json:"link_preview_options"`
	}{chat, TelegramHTML(n), "HTML", linkPreview{true}})
	if err != nil {
		return DeliveryError("The notification could not be encoded.")
	}
	response, err := t.post(ctx, TelegramHost, "443", "https://"+TelegramHost+"/bot"+target.Token+"/sendMessage", ips, http.Header{}, body)
	if err != nil {
		return DeliveryError("Could not connect to api.telegram.org over HTTPS.")
	}
	defer response.Body.Close()
	var answer struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	decodeErr := errors.Join(readErr, json.Unmarshal(raw, &answer))
	if len(raw) > responseLimit {
		decodeErr = errors.New("answer too long")
	}
	code := response.StatusCode
	if code >= 200 && code < 300 && decodeErr == nil && answer.OK {
		return nil
	}
	detail := telegramDescription(answer.Description, target)
	switch code {
	case http.StatusUnauthorized:
		return DeliveryError("Telegram rejected the bot token (HTTP 401).")
	case http.StatusNotFound:
		return DeliveryError("Telegram found no such bot (HTTP 404). Check the bot token.")
	case http.StatusForbidden:
		return DeliveryError("Telegram refused (HTTP 403): the bot was blocked, removed from the chat, or cannot post there." + detail)
	case http.StatusBadRequest:
		return DeliveryError("Telegram refused the message (HTTP 400). Check the chat ID; a bot can write to a person only after they have messaged it." + detail)
	case http.StatusTooManyRequests:
		return DeliveryError("Telegram is rate-limiting this bot (HTTP 429).")
	}
	if code >= 200 && code < 300 {
		return DeliveryError("Telegram did not confirm the message.")
	}
	return DeliveryError(fmt.Sprintf("Telegram answered HTTP %d.", code))
}

// telegramDescription is Telegram's own reason, printable, at most
// descriptionLimit bytes and with the token and chat ID removed, or nothing.
// Unprintable characters go first, so removing them can never rebuild a
// secret the redaction already passed over.
func telegramDescription(description string, target ChannelTarget) string {
	description = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, description)
	description = strings.ReplaceAll(description, target.Token, "[token]")
	description = strings.ReplaceAll(description, target.ChatID, "[chat]")
	if len(description) > descriptionLimit {
		description = truncateUTF8(description, descriptionLimit) + "…"
	}
	if description == "" {
		return ""
	}
	return " Telegram said: " + description
}

// descriptionLimit keeps Telegram's reason, with the sentence around it,
// well inside the 512 bytes a channel's last error may hold.
const descriptionLimit = 200

// truncateUTF8 is s cut to at most n bytes on a character boundary.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// NtfyPriority maps a notice to ntfy's 1–5 scale: a firing critical incident
// is 5 (urgent), warning 4 (high), info 3 (default); a recovery is 2 (low)
// and a test 3. An urgency this build does not know is treated as critical,
// so it is never played down.
func NtfyPriority(n Notification) int {
	switch n.Event {
	case "test":
		return 3
	case "resolved":
		return 2
	}
	switch n.Incident.Urgency {
	case UrgencyWarning:
		return 4
	case UrgencyInfo:
		return 3
	}
	return 5
}

func ntfyTag(n Notification) string {
	switch {
	case n.Event == "test":
		return "test_tube"
	case n.Event == "resolved":
		return "white_check_mark"
	case n.Incident.Urgency == UrgencyWarning:
		return "warning"
	case n.Incident.Urgency == UrgencyInfo:
		return "information_source"
	}
	return "rotating_light"
}

var urgencyWords = map[string]string{UrgencyCritical: "Critical", UrgencyWarning: "Warning", UrgencyInfo: "Info"}

var categoryWords = map[string]string{CategoryDevice: "Device", CategoryInternet: "Internet", CategoryWiFi: "Wi-Fi",
	CategoryClient: "Client", CategoryPort: "Port", CategorySystem: "System"}

// The condition names the Alerts screen uses.
var conditionWords = map[string]string{"device_offline": "Device offline", "wan_latency": "High WAN latency",
	"wan_loss": "WAN packet loss", MemoryUse: "High memory use", CPUUse: "High CPU use", TemperatureHigh: "High temperature", RoamRate: "Frequent roaming", SpeedBelowPlan: "Speed below plan",
	ClientOffline: "Client offline", PortFlapping: "Port flapping (observed between polls)", PortDegraded: "Degraded port link",
	PortGhost: "Ghost device on a port", WireGuardStale: "WireGuard handshake older than threshold"}

func wordOr(words map[string]string, key string) string {
	if word, ok := words[key]; ok {
		return word
	}
	return key
}

func utcTime(at int64) string {
	return time.Unix(at, 0).UTC().Format("2006-01-02 15:04 UTC")
}

// noticeValue is the measured value as the Alerts screen states it, or "".
func noticeValue(incident Incident) string {
	if incident.Condition == "device_offline" || incident.Condition == ClientOffline {
		return ""
	}
	if incident.Value == nil {
		return "no measurement recorded"
	}
	v := *incident.Value
	switch incident.Condition {
	case "wan_latency":
		if v < 100 {
			return fmt.Sprintf("%.1f ms", v)
		}
		return fmt.Sprintf("%.0f ms", v)
	case "wan_loss", MemoryUse, CPUUse:
		return fmt.Sprintf("%.1f%%", v)
	case TemperatureHigh:
		return fmt.Sprintf("%.0f °C", v)
	case RoamRate:
		if v == 1 {
			return "1 roam in an hour"
		}
		return fmt.Sprintf("%.0f roams in an hour", v)
	case PortFlapping:
		// The count is of changes seen between five-minute reads, a floor.
		if v == 1 {
			return "at least 1 link change seen between polls in an hour"
		}
		return fmt.Sprintf("at least %.0f link changes seen between polls in an hour", v)
	case PortDegraded:
		if v == 1 {
			return "1 port degraded"
		}
		return fmt.Sprintf("%.0f ports degraded", v)
	case PortGhost:
		if v == 1 {
			return "1 ghost MAC"
		}
		return fmt.Sprintf("%.0f ghost MACs", v)
	case WireGuardStale:
		if v == 1 {
			return "1 peer past its handshake threshold (not proof the tunnel is down)"
		}
		return fmt.Sprintf("%.0f peers past their handshake threshold (not proof the tunnels are down)", v)
	case SpeedBelowPlan:
		if v >= 1000 {
			return "1,000% or more of plan, measured from the controller host"
		}
		return fmt.Sprintf("%.0f%% of plan, measured from the controller host", v)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// noticeText is the title and lines an ntfy or Telegram notice carries: the
// same incident facts the webhook payload does, in words.
func noticeText(n Notification) (string, []string) {
	if n.Event == "test" {
		return "oonfeeWRT test notification", []string{
			"This test was sent from Alerts → Delivery. No incident caused it.",
			"Sent " + utcTime(n.At),
		}
	}
	incident := n.Incident
	subject := wordOr(conditionWords, incident.Condition)
	device := incident.DeviceName
	if device == "" {
		device = fmt.Sprintf("device %d", incident.DeviceID)
	}
	if incident.Condition != SpeedBelowPlan {
		subject += " on " + device
	}
	value := noticeValue(incident)
	title := wordOr(urgencyWords, incident.Urgency) + ": " + incident.RuleName
	times := "Started " + utcTime(incident.StartedAt)
	if n.Event == "resolved" {
		title = "Recovered: " + incident.RuleName
		subject += " has recovered"
		if incident.ResolvedAt != nil {
			times += ", recovered " + utcTime(*incident.ResolvedAt)
		}
	}
	// A client is the subject, not a place: "Client offline: Garage camera",
	// then "Client seen again: Garage camera".
	if incident.Condition == ClientOffline {
		subject = "Client offline: " + device
		if n.Event == "resolved" {
			subject = "Client seen again: " + device
		}
	}
	if value != "" {
		subject += ": " + value
	}
	lines := []string{subject}
	if incident.Detail != "" && n.Event != "resolved" {
		lines = append(lines, incident.Detail)
	}
	return title, append(lines,
		wordOr(categoryWords, incident.Category)+" · "+strings.ToLower(wordOr(urgencyWords, incident.Urgency))+" urgency",
		times,
		fmt.Sprintf("Incident %d", incident.ID),
	)
}

// TelegramHTML is n as Telegram HTML text: a bold title, then the lines.
// Every <, > and & of the text itself is escaped, so a rule or device name
// can never open a tag or an entity.
func TelegramHTML(n Notification) string {
	title, lines := noticeText(n)
	return "<b>" + telegramEscape(title) + "</b>\n" + telegramEscape(strings.Join(lines, "\n"))
}

var telegramEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func telegramEscape(text string) string { return telegramEscaper.Replace(text) }
