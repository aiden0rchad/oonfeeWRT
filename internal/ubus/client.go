package ubus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// nullSession is the all-zero token rpcd accepts for session.login only.
const nullSession = "00000000000000000000000000000000"

// Measured on hardware (docs/IMPLEMENTATION.md §14), and the reason the
// defaults below are what they are:
//
//   - uhttpd drops an idle keep-alive connection at 20s. A 60s baseline poll
//     therefore never reuses a connection, and that is fine — reconnecting is
//     cheap over HTTP (~0.5ms) and ~15.8ms over TLS.
//   - the ubus session idle timer is 300s and ANY call refreshes it, so the
//     token comfortably outlives the socket. Never re-login just because the
//     connection dropped.
//   - a batch of 550 calls / 65KB was accepted with per-call cost flat from
//     ~10 calls up. Chunk on bytes, not on call count.
const (
	KeepAliveIdle           = 20 * time.Second
	SessionIdle             = 300 * time.Second
	maxBatchBytes           = 48 << 10 // conservative against the ~65KB observed ceiling
	maxErrorDiagnosticBytes = 64 << 10
	maxSuccessResponseBytes = 16 << 20
	defaultTimeout          = 15 * time.Second
)

// Invocation is one ubus call inside a batch.
type Invocation struct {
	Object string
	Method string
	Args   any
}

// Result is one outcome from a batch, in request order.
type Result struct {
	Status Status
	Data   json.RawMessage
	Err    error
}

// Client is a connection to one device's /ubus endpoint.
//
// Safe for concurrent use. One Client owns one ubus session; use FreshSession
// when you need an independent one (see its doc — this is not optional in the
// apply path).
type Client struct {
	baseURL string
	http    *http.Client

	// pinnedCert is the SHA-256 of the DER-encoded leaf certificate. Devices
	// serve a self-signed cert (CN=OpenWrt), so chain validation is
	// meaningless; we pin on first use instead.
	pinnedCert string

	mu      sync.Mutex
	session string
	user    string
	pass    string

	// confirmWindow suppresses BOTH the session refresh and the transport
	// retry. uci.confirm is bound to the session that applied, so a re-login
	// inside the window guarantees the change reverts — a "retry" there is
	// worse than the error it is papering over.
	confirmWindow bool

	// shared is set when rpcd handed this client its parent's token, which it
	// does while a rollback is armed. Destroy refuses to act on it.
	shared bool

	nextID int

	// requests and bytesOut are the device-facing cost, for the Management
	// Overhead readout and the budget harness. Atomic rather than under mu:
	// they are incremented on every call and read from another goroutine, and
	// taking the client's lock to read a counter would serialise reporting
	// against real work.
	requests int64
	bytesOut int64
}

// Requests is how many HTTP round trips this client has made to the device.
func (c *Client) Requests() int64 { return atomic.LoadInt64(&c.requests) }

// BytesOut is how many request-body bytes have been sent.
func (c *Client) BytesOut() int64 { return atomic.LoadInt64(&c.bytesOut) }

// Options configure a Client.
type Options struct {
	Host       string // "192.168.1.1" or "192.168.1.1:8080"
	HTTPS      bool
	PinnedCert string        // hex SHA-256 of the DER leaf; empty = trust on first use
	Timeout    time.Duration // per-request; 0 uses defaultTimeout
}

// New builds a Client. It performs no I/O.
func New(opt Options) *Client {
	scheme := "http"
	if opt.HTTPS {
		scheme = "https"
	}
	timeout := opt.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	c := &Client{
		baseURL:    fmt.Sprintf("%s://%s/ubus", scheme, opt.Host),
		pinnedCert: strings.ToLower(opt.PinnedCert),
		session:    nullSession,
	}
	tr := &http.Transport{
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     KeepAliveIdle,
		ForceAttemptHTTP2:   false,
	}
	if opt.HTTPS {
		tr.TLSClientConfig = &tls.Config{
			// The device's certificate is self-signed with CN=OpenWrt, so the
			// standard chain check can only ever fail. Verify by pin instead.
			InsecureSkipVerify: true, //nolint:gosec // pinned in verifyPin
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				return c.verifyPin(raw)
			},
		}
	}
	c.http = &http.Client{
		Transport: tr,
		Timeout:   timeout,
		// A device sees the login request before choosing its redirect. Following
		// a 307/308 would resend the password-bearing POST to an arbitrary host;
		// even a rejected redirect error may include a reflected Location. Treat
		// every redirect as its fixed-metadata HTTP response instead.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c
}

func (c *Client) verifyPin(rawCerts [][]byte) error {
	if len(rawCerts) == 0 {
		return errors.New("ubus: device presented no certificate")
	}
	sum := sha256.Sum256(rawCerts[0])
	got := hex.EncodeToString(sum[:]) // lowercase hex

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pinnedCert == "" {
		// Trust on first use. Adoption records this; every later connection
		// must match it, and a mismatch is surfaced loudly rather than
		// silently re-pinned — a device that changes cert has been reflashed
		// or replaced, and the operator needs to say which.
		c.pinnedCert = got
		return nil
	}
	if got != c.pinnedCert {
		// Truncate safely: a caller-supplied pin may be any length, and
		// slicing it blindly panics inside the TLS handshake callback.
		return &certificatePinError{pinned: c.pinnedCert, got: got}
	}
	return nil
}

// certificatePinError is an allowlisted transport diagnostic. Unlike an HTTP
// parser error it contains only hashes computed locally, never response text.
type certificatePinError struct{ pinned, got string }

func (e *certificatePinError) Error() string {
	return fmt.Sprintf("ubus: certificate fingerprint changed "+
		"(pinned %s, got %s) — device reflashed, replaced, or intercepted",
		short(e.pinned), short(e.got))
}

func short(s string) string {
	if len(s) > 16 {
		return s[:16] + "…"
	}
	return s
}

// PinnedCert returns the fingerprint in use, for persisting at adoption.
func (c *Client) PinnedCert() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pinnedCert
}

// Session returns the current token. The apply engine needs this to prove that
// confirm goes out on the same session that applied.
func (c *Client) Session() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.session
}

// BeginConfirmWindow suppresses session refresh and transport retry until the
// returned func is called. Hold it for the whole apply→confirm sequence.
func (c *Client) BeginConfirmWindow() (end func()) {
	c.mu.Lock()
	c.confirmWindow = true
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.confirmWindow = false
			c.mu.Unlock()
		})
	}
}

// FreshSession returns a second Client against the same device, sharing the
// certificate pin.
//
// Why it exists: rpcd scopes staged UCI deltas to the session token, and a
// rollback restores /etc/config while leaving the applying session's delta in
// place — so the session that applied a change reads back the value it FAILED
// to set. Post-apply verification on the applying session reports every failed
// apply as a success. Closing the connection does not help; the token scopes
// the delta, not the socket.
//
// IMPORTANT — it is not always fresh. Measured on hardware: **while a rollback
// is armed, rpcd returns the APPLYING session's token to any new login.** That
// is deliberate on the device's part (it is how a controller that lost its
// connection can still confirm), but it means an independent session is simply
// unavailable inside the confirmation window. Check Shared() before treating
// the result as independent, and note that Destroy is a no-op on a shared
// session — destroying it would take the applying session with it and
// guarantee the change reverts.
func (c *Client) FreshSession(ctx context.Context) (*Client, error) {
	c.mu.Lock()
	opts := Options{
		Host:       hostFromURL(c.baseURL),
		HTTPS:      len(c.baseURL) > 5 && c.baseURL[:5] == "https",
		PinnedCert: c.pinnedCert,
		Timeout:    c.http.Timeout,
	}
	user, pass := c.user, c.pass
	c.mu.Unlock()

	other := New(opts)
	if err := other.Login(ctx, user, pass); err != nil {
		return nil, fmt.Errorf("fresh session: %w", err)
	}
	if other.Session() == c.Session() {
		// rpcd handed back the parent's token, which it does while a rollback
		// is armed. Mark it so Destroy cannot cut the applying session.
		other.mu.Lock()
		other.shared = true
		other.mu.Unlock()
	}
	return other, nil
}

// Shared reports that this Client's token is the same one its parent holds,
// which rpcd does while a rollback is armed. A shared session cannot be used to
// observe another session's staged delta — it IS that session.
func (c *Client) Shared() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shared
}

func hostFromURL(u string) string {
	s := u
	if i := len("https://"); len(s) > i && s[:i] == "https://" {
		s = s[i:]
	} else if i := len("http://"); len(s) > i && s[:i] == "http://" {
		s = s[i:]
	}
	if i := len(s) - len("/ubus"); i > 0 && s[i:] == "/ubus" {
		s = s[:i]
	}
	return s
}

// Login authenticates and stores the session token.
func (c *Client) Login(ctx context.Context, user, pass string) error {
	var out struct {
		Session string `json:"ubus_rpc_session"`
		Timeout int    `json:"timeout"`
	}
	// Authenticate with the null session explicitly rather than by clearing our
	// own token first. A failed re-login must leave a still-valid session
	// intact — discarding it would turn one transient auth failure into a dead
	// client, and inside a confirmation window into a guaranteed revert.
	err := c.callWithSession(ctx, nullSession, "session", "login",
		map[string]string{"username": user, "password": pass}, &out)
	if err != nil {
		return err
	}
	if out.Session == "" {
		return errors.New("ubus: login returned no session token")
	}
	c.mu.Lock()
	c.session = out.Session
	c.user, c.pass = user, pass
	c.shared = false // a new token: any previous sharing verdict is stale
	c.mu.Unlock()
	return nil
}

// Close releases idle connections. It does NOT destroy the ubus session, which
// survives for SessionIdle regardless of the socket.
func (c *Client) Close() {
	c.http.CloseIdleConnections()
}

// Destroy ends the ubus session server-side, then closes. Use for short-lived
// verification sessions so tokens do not linger for their full 300s.
//
// It deliberately does nothing on a shared session (see FreshSession): while a
// rollback is armed, rpcd hands new logins the applying session's token, so
// destroying "the verification session" would destroy the one thing that can
// still confirm — and the change would revert while the caller believed it was
// tidying up. Measured: doing exactly that turned a healthy apply into a revert.
func (c *Client) Destroy(ctx context.Context) {
	if c.Shared() {
		c.Close()
		return
	}
	_ = c.call(ctx, "session", "destroy", struct{}{}, nil, false)
	c.Close()
}

// Call performs one ubus invocation and decodes the payload into out.
//
// Retry policy, which is entirely dictated by measured device behaviour:
//
//   - ubus status != 0  -> *StatusError, never retried. The session is fine and
//     the target is refused; re-authenticating changes nothing.
//   - JSON-RPC -32002   -> ambiguous (dead session OR ungranted method). Re-login
//     ONCE and retry. Still failing -> *DeniedError{Retried: true}, a permanent
//     capability gap.
//   - inside a confirm window -> neither retry happens, because a token refresh
//     mid-window guarantees the device reverts.
func (c *Client) Call(ctx context.Context, object, method string, args, out any) error {
	return c.call(ctx, object, method, args, out, true)
}

func (c *Client) call(ctx context.Context, object, method string, args, out any, mayRetry bool) error {
	err := c.callOnce(ctx, object, method, args, out)

	var denied *DeniedError
	if !errors.As(err, &denied) {
		return err
	}

	c.mu.Lock()
	inWindow := c.confirmWindow
	user, pass := c.user, c.pass
	c.mu.Unlock()

	if !mayRetry || inWindow || user == "" {
		return err
	}

	// Exactly one re-login, then exactly one retry. If it fails again the ACL
	// simply does not grant this method, and looping would hammer the device
	// forever over a permanent authorization gap.
	if lerr := c.Login(ctx, user, pass); lerr != nil {
		return err // report the original denial, not the login failure
	}
	if err2 := c.callOnce(ctx, object, method, args, out); err2 != nil {
		var d2 *DeniedError
		if errors.As(err2, &d2) {
			d2.Retried = true
			return d2
		}
		return err2
	}
	return nil
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

type rpcResponse struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) callOnce(ctx context.Context, object, method string, args, out any) error {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	return c.callWithSession(ctx, session, object, method, args, out)
}

func (c *Client) callWithSession(ctx context.Context, session, object, method string, args, out any) error {
	if args == nil {
		args = struct{}{}
	}
	c.mu.Lock()
	c.nextID++
	req := rpcRequest{JSONRPC: "2.0", ID: c.nextID, Method: "call",
		Params: []any{session, object, method, args}}
	c.mu.Unlock()

	var resp rpcResponse
	if err := c.post(ctx, req, &resp); err != nil {
		return err
	}
	status, data, err := decodeFrame(object, method, &resp)
	if err != nil {
		return err
	}
	if status != StatusOK {
		return &StatusError{Object: object, Method: method, Status: status}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return &ProtocolError{Code: 0, Message: fmt.Sprintf(
				"%s.%s: decode payload: %s", object, method, jsonDiagnostic(err))}
		}
	}
	return nil
}

// decodeFrame turns one JSON-RPC response into (status, payload).
//
// The whole denial-channel distinction lives here: an error object means rpcd
// refused to proxy at all, while a result array means it proxied and the object
// answered — including when the answer is "no".
func decodeFrame(object, method string, r *rpcResponse) (Status, json.RawMessage, error) {
	if r.Error != nil {
		if r.Error.Code == rpcErrAccessDenied {
			return 0, nil, &DeniedError{Object: object, Method: method}
		}
		// Error.Message is device-controlled. A hostile endpoint can copy the
		// request into it, including the login password or current session token,
		// and this error is propagated through logs and the adoption API. The
		// numeric code and trusted call name are sufficient diagnostics.
		return 0, nil, &ProtocolError{Code: r.Error.Code,
			Message: fmt.Sprintf("%s.%s: JSON-RPC error response", object, method)}
	}
	var frame []json.RawMessage
	if err := json.Unmarshal(r.Result, &frame); err != nil || len(frame) == 0 {
		return 0, nil, &ProtocolError{Code: 0,
			Message: fmt.Sprintf("%s.%s: malformed result frame", object, method)}
	}
	var status Status
	if err := json.Unmarshal(frame[0], &status); err != nil {
		return 0, nil, &ProtocolError{Code: 0,
			Message: fmt.Sprintf("%s.%s: non-numeric status", object, method)}
	}
	if len(frame) > 1 {
		return status, frame[1], nil
	}
	return status, nil, nil
}

func (c *Client) post(ctx context.Context, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.postRaw(ctx, body, out)
}

func (c *Client) postRaw(ctx context.Context, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	// Counted here and nowhere else: this is the single point at which the
	// controller costs the device anything. DEVICE-BUDGET's network budget is
	// stated in requests per minute, so it has to be measured in requests, not
	// inferred from polls — a poll that chunks into two batches is two.
	atomic.AddInt64(&c.requests, 1)
	atomic.AddInt64(&c.bytesOut, int64(len(body)))

	// Reported before the first byte leaves, so always ahead of any answer.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() { sent.Store(true) }}))
	resp, err := c.http.Do(req)
	if err != nil {
		if err = safeTransportError(ctx, err); sent.Load() {
			return lostReplyError{err}
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Never quote an HTTP error body. Every ubus request carries either the
		// login password or an authenticated session token, and a device can
		// reflect those bytes verbatim. Keep only bounded, classified metadata.
		n, readErr := io.Copy(io.Discard,
			io.LimitReader(resp.Body, maxErrorDiagnosticBytes+1))
		body := fmt.Sprintf("%d-byte body", n)
		if n > maxErrorDiagnosticBytes {
			body = fmt.Sprintf("body larger than %d bytes", maxErrorDiagnosticBytes)
		}
		if readErr != nil {
			body = "unreadable body"
		}
		return &ProtocolError{Code: resp.StatusCode, Message: fmt.Sprintf(
			"HTTP %d (%s; %s)", resp.StatusCode,
			responseContentClass(resp.Header.Get("Content-Type")), body)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessResponseBytes+1))
	if err != nil {
		// Judged from the read's own error: a read the caller's context cut
		// short says so, the same as a request it cut short. A failure that
		// came first stays a failure even if the context is cancelled after.
		if ctxErr := cancelledBy(ctx, err); ctxErr != nil {
			return fmt.Errorf("ubus transport: %w", ctxErr)
		}
		return lostReplyError{errors.New("ubus transport: could not read response body")}
	}
	if len(raw) > maxSuccessResponseBytes {
		return &ProtocolError{Code: 0, Message: fmt.Sprintf(
			"response body exceeds the %d-byte controller limit", maxSuccessResponseBytes)}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &ProtocolError{Code: 0,
			Message: "decode JSON response: " + jsonDiagnostic(err)}
	}
	return nil
}

// lostReplyError is a transport failure after the request was sent: the device
// may have served it although no usable answer came back.
type lostReplyError struct{ error }

func (e lostReplyError) Unwrap() error { return e.error }

// ReplyLost reports whether err leaves open that the device served the request.
// A connection that was never made cannot, and an answer of any kind settles it.
func ReplyLost(err error) bool {
	var lost lostReplyError
	return errors.As(err, &lost)
}

// safeTransportError never returns HTTP parser or redirect text. A server can
// read the credential-bearing request and then place it in a malformed status
// line/header, which net/http includes in its error. Only locally generated,
// allowlisted facts cross this boundary.
func safeTransportError(ctx context.Context, err error) error {
	if ctxErr := cancelledBy(ctx, err); ctxErr != nil {
		return fmt.Errorf("ubus transport: %w", ctxErr)
	}
	var pin *certificatePinError
	if errors.As(err, &pin) {
		return fmt.Errorf("ubus transport: %w", pin)
	}
	// These are locally generated socket facts, not text supplied by the HTTP
	// endpoint. Keep the diagnosis while still suppressing the URL, headers and
	// request body carried by the surrounding net/http error.
	if errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return errors.New("ubus transport: controller host has no usable route to the device")
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New("ubus transport: request timed out")
	}
	return errors.New("ubus transport: request failed")
}

// cancelledBy is the caller context's error when the operation's own error
// carries it, so the context cut the operation short; nil otherwise. Reading
// ctx.Err() alone would let a cancellation that came after a completed
// network failure (a reset, a refused login) disguise that failure.
func cancelledBy(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return ctxErr
	}
	return nil
}

// responseContentClass classifies without returning header bytes. Content-Type
// is controlled by the same endpoint as the body and can itself reflect a
// credential, so even a bounded raw value is not safe diagnostic text.
func responseContentClass(raw string) string {
	media := strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]))
	switch {
	case media == "":
		return "content type unspecified"
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		return "JSON response"
	case media == "text/html":
		return "HTML response"
	case media == "text/plain":
		return "text response"
	default:
		return "other content type"
	}
}

// jsonDiagnostic retains deterministic location/type evidence without quoting
// any device-controlled JSON token, field, or value.
func jsonDiagnostic(err error) string {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("syntax error at byte %d", syntax.Offset)
	}
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &mismatch) {
		return fmt.Sprintf("type mismatch at byte %d", mismatch.Offset)
	}
	return "invalid response shape"
}
