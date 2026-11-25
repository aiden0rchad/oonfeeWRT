// Package mqttpub publishes device state, internet state and alert
// transitions to the owner's MQTT broker (D31). It publishes only: it never
// subscribes, and it drops a connection on which the broker sends anything
// but protocol replies, so nothing a broker sends can reach the controller
// or a router. It holds no router reference at all.
//
// The client is github.com/pascaldekloe/mqtt (MQTT 3.1.1). Every message is
// sent "at most once" (QoS 0). Device and internet states are retained, so a
// subscriber that joins later gets the last one; alert transitions are not.
//
// Each connection is its own library client with a clean session. The
// library's own reconnect is never used: it would resume the session
// (CleanSession=false) and keep a connection whose PING went unanswered.
package mqttpub

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/pascaldekloe/mqtt"
)

const (
	// AlertQueueLimit bounds the alert transitions waiting for the broker.
	// When it is full the oldest is dropped and counted.
	AlertQueueLimit = 256
	// AlertMaxAge drops a transition the broker could not take in time, as
	// alert notices expire after 30 minutes (alerts.enqueue): a reconnect
	// never replays an old burst.
	AlertMaxAge = 30 * time.Minute
	// DeviceQueueLimit bounds the devices waiting to be published, and the
	// devices whose retained state the publisher records. A device is
	// queued once however often it is polled; its state is read when it is
	// sent, so the newest state always wins.
	DeviceQueueLimit = 4096
	// DevicePage is how many devices one read takes, so a sweep holds the
	// database for short reads rather than one long one.
	DevicePage = 256
)

// Device is one adopted router's state as published. It names the router by
// number only and carries nothing about any client but a count.
type Device struct {
	ID              int64    `json:"id"`
	Role            string   `json:"role"`
	Functions       []string `json:"functions"`
	Status          string   `json:"status"`
	FirmwareVersion *string  `json:"firmware_version"`
	LastSeen        *int64   `json:"last_seen"`
	ManagementMode  string   `json:"management_mode"`
	WirelessClients *int     `json:"wireless_clients"`
	// DiscoveryToken tells one adoption of the router from another for
	// discovery identifiers: random, made when the router is adopted. It is
	// never in the state message. A router without one is not announced.
	DiscoveryToken string `json:"-"`
}

// openWrtRelease is the only firmware description understood: an OpenWrt
// release or snapshot, optionally with its build revision. Only the release
// number is published. It has at most six digits and no letters, so it can
// carry no MAC address or name; the revision's hexadecimal suffix could, so it
// is never sent.
var openWrtRelease = regexp.MustCompile(`^OpenWrt (SNAPSHOT|[0-9]{1,2}\.[0-9]{1,2}(?:\.[0-9]{1,2})?(?:-rc[0-9])?)(?: r[0-9]{1,7}-[0-9a-f]{6,12})?$`)

// FirmwareVersion is the release number of an OpenWrt release description
// ("24.10.0" for "OpenWrt 24.10.0 r28427-6df0e3d02a"). A description of any
// other shape gives nil: what a router reports is never passed on as text.
func FirmwareVersion(release string) *string {
	m := openWrtRelease.FindStringSubmatch(release)
	if m == nil {
		return nil
	}
	v := m[1]
	return &v
}

// DeviceQuery names the devices to read: those listed in IDs when it is
// non-nil, otherwise up to Limit with an ID above AfterID, in ID order.
type DeviceQuery struct {
	AfterID int64
	Limit   int
	IDs     []int64
}

// Alert is one incident opening or resolving, as published: by number, with
// fixed labels. Rule and router names are never sent; a client rule's subject
// is "client" and nothing says which client.
type Alert struct {
	Event      string   `json:"event"`
	IncidentID int64    `json:"incident_id"`
	RuleID     int64    `json:"rule_id"`
	Subject    string   `json:"subject"`
	DeviceID   *int64   `json:"device_id,omitempty"`
	Condition  string   `json:"condition"`
	Category   string   `json:"category"`
	Urgency    string   `json:"urgency"`
	StartedAt  int64    `json:"started_at"`
	ResolvedAt *int64   `json:"resolved_at"`
	Value      *float64 `json:"value"`
	At         int64    `json:"at"`
}

// WANMetric is one internet measurement as the dashboard shows it: the newest
// five-minute value, when it was measured, and "fresh", "last_observed" or
// "unavailable".
type WANMetric struct {
	Status string   `json:"status"`
	Value  *float64 `json:"value"`
	AsOf   *int64   `json:"as_of"`
}

// WAN is the internet state as published: the gateway by number and the
// measurements the controller already holds. No address, not even the probe
// target's, is sent.
type WAN struct {
	GatewayDeviceID *int64    `json:"gateway_device_id"`
	Freshness       string    `json:"freshness"`
	AsOf            *int64    `json:"as_of"`
	Reachable       WANMetric `json:"reachable"`
	LatencyMS       WANMetric `json:"latency_ms"`
	LossPct         WANMetric `json:"loss_pct"`
	DownloadBps     WANMetric `json:"download_bps"`
	UploadBps       WANMetric `json:"upload_bps"`
}

// Setting is what the publisher loads: the saved connection, whether
// publishing is on, its revision, and the devices whose state is retained on
// that broker; and Home Assistant discovery: whether it is on, its prefix,
// the controller's identifier part, and the discovery keys (controller, or
// one adoption of a router) whose message is retained under
// DiscoveryRetainedPrefix.
type Setting struct {
	Config   *integrations.MQTTConfig
	Enabled  bool
	Revision int64
	Retained []int64

	Discovery               bool
	DiscoveryPrefix         string
	DiscoveryNode           string
	DiscoveryRetainedPrefix string
	DiscoveryRetained       []string
}

// Status is what the publisher is doing, for the settings screen.
type Status struct {
	// State is "off", "connecting", "connected" or "retrying".
	State         string `json:"state"`
	LastError     string `json:"last_error"`
	LastErrorAt   *int64 `json:"last_error_at"`
	ConnectedAt   *int64 `json:"connected_at"`
	LastPublishAt *int64 `json:"last_publish_at"`
	Published     uint64 `json:"published"`
	QueuedAlerts  int    `json:"queued_alerts"`
	DroppedAlerts uint64 `json:"dropped_alerts"`
}

// TopicSet is every topic under a prefix.
type TopicSet struct {
	Status, Devices, Alerts, WAN, Test string
}

// Topics are the topics under a prefix.
func Topics(prefix string) TopicSet {
	return TopicSet{Status: prefix + "/status", Devices: prefix + "/devices/+/state", Alerts: prefix + "/alerts",
		WAN: prefix + "/wan/state", Test: prefix + "/test"}
}

func deviceTopic(prefix string, id int64) string {
	return prefix + "/devices/" + strconv.FormatInt(id, 10) + "/state"
}

type queuedAlert struct {
	seq     uint64
	at      time.Time
	payload []byte
}

var (
	// errRevoked ends work started under a setting that has since changed.
	errRevoked = errors.New("the MQTT settings changed")
	// errInbound ends a connection on which the broker sent anything but
	// the CONNACK and PINGRESP a publish-only client expects: the publisher
	// subscribed to nothing, and answering or buffering what a broker
	// pushes is not its job.
	errInbound = errors.New("the broker sent a message or packet a publish-only client never asked for; the connection was closed")
)

// Publisher runs one broker session while publishing is on. Its hooks,
// DevicePolled and Alerts, take a mutex that no network call ever holds and
// never wait, so a dead or slow broker cannot slow the poll loop or the
// alert evaluation that call them.
//
// Every change to the setting moves the publisher to a new generation
// (Revoke). Each connection, the session's and a test's, belongs to the
// generation it started in; Revoke cuts all of them before it returns and
// none can open again, so nothing is sent under a setting the owner changed.
type Publisher struct {
	Log *slog.Logger
	// Load reads the saved setting.
	Load func(context.Context) (Setting, error)
	// Devices reads the adopted devices a query names. It runs on the
	// publisher's goroutine only.
	Devices func(ctx context.Context, q DeviceQuery) ([]Device, error)
	// WAN reads the internet state; nil publishes none.
	WAN func(context.Context) (WAN, error)
	// Retained records the devices whose state is retained on the broker of
	// the setting at a revision, so a router removed while the broker was
	// unreachable, or while the controller was stopped, is still cleared. It
	// fails once the setting has moved on. nil records nothing.
	Retained func(ctx context.Context, revision int64, ids []int64) error
	// DiscoveryRetained records, in the same way, the discovery keys whose
	// message is retained under prefix. nil records nothing.
	DiscoveryRetained func(ctx context.Context, revision int64, prefix string, keys []string) error
	// Dial replaces the broker connection in tests; nil uses the config's.
	// Like MQTTConfig.Dial it hands the TCP connection to hold before any
	// TLS handshake.
	Dial func(ctx context.Context, config integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error)
	Now  func() time.Time

	// Sweep republishes changed states this often even without a poll, for
	// what no poll reports: a rename, a removal, a device gone quiet, the
	// internet state.
	Sweep time.Duration
	// ReconnectMin and ReconnectMax bound the reconnect backoff, which
	// doubles on each failure. A refusal (bad account, not authorised)
	// waits ReconnectMax. A connection resets the backoff only once it has
	// stayed up for ReconnectMax, so a broker that accepts and drops at
	// once is not hammered.
	ReconnectMin, ReconnectMax time.Duration
	// IOTimeout is the longest a dial, handshake, write or PING may take.
	IOTimeout time.Duration
	// PingEvery is how long a session may stay silent before it pings.
	PingEvery time.Duration

	mu     sync.Mutex
	gen    uint64
	fence  chan struct{}
	closed bool
	links  map[*link]struct{}
	active bool
	// epoch changes on every Revoke but not on Reload: alert sinks handed out
	// under it stay good across a discovery-only change. carry tells the next
	// session to keep what is queued.
	epoch   uint64
	carry   bool
	dirty   map[int64]struct{}
	all     bool
	alerts  []queuedAlert
	nextSeq uint64
	status  Status
	wake    chan struct{}
	reload  chan struct{}
	started sync.Once
}

// keepAlive is the CONNECT keep-alive in seconds. The broker drops a client
// silent for one and a half times it, so an idle session pings at half.
const keepAlive = 60

// New returns a publisher with production timing.
func New(log *slog.Logger, load func(context.Context) (Setting, error),
	devices func(context.Context, DeviceQuery) ([]Device, error)) *Publisher {
	return &Publisher{Log: log, Load: load, Devices: devices, Now: time.Now,
		Sweep: time.Minute, ReconnectMin: time.Second, ReconnectMax: 2 * time.Minute, IOTimeout: 10 * time.Second,
		PingEvery: keepAlive * time.Second / 2}
}

func (p *Publisher) init() {
	p.started.Do(func() {
		p.wake = make(chan struct{}, 1)
		p.reload = make(chan struct{}, 1)
		p.fence = make(chan struct{})
		p.links = map[*link]struct{}{}
		p.dirty = map[int64]struct{}{}
		p.status.State = "off"
	})
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Generation is read before the setting is loaded, and handed to Test, so a
// test of a setting changed in between sends nothing.
func (p *Publisher) Generation() uint64 {
	if p == nil {
		return 0
	}
	p.init()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gen
}

// Revoke is called after every committed change to the setting, before the
// change is answered. It cuts every broker connection opened under the old
// setting, session and test alike, and fences them so none opens again;
// nothing queued under the old setting is sent. on is whether publishing is
// on after the change, for the status shown meanwhile. It never waits on the
// broker.
func (p *Publisher) Revoke(on bool) {
	if p == nil {
		return
	}
	p.init()
	p.revoke(on, false, false)
}

// Reload is Revoke for a change that leaves the broker, the topic prefix and
// publishing as they were: Home Assistant discovery turned on or off, or its
// prefix. Connections are cut and fenced alike, so the next one works from
// the new setting, but queued alert transitions and device states, the
// counts, and alert sinks already handed out carry over to it.
func (p *Publisher) Reload(on bool) {
	if p == nil {
		return
	}
	p.init()
	p.revoke(on, false, on)
}

// Close is Revoke for shutdown: every connection is cut and none opens again,
// so neither a session nor a test holds the shutdown on the broker.
func (p *Publisher) Close() {
	if p == nil {
		return
	}
	p.init()
	p.revoke(false, true, false)
}

func (p *Publisher) revoke(on, closing, keep bool) {
	p.mu.Lock()
	defer signal(p.reload)
	defer p.mu.Unlock()
	p.gen++
	close(p.fence)
	p.fence = make(chan struct{})
	p.closed = p.closed || closing
	// Cut under the lock: no other revoke, nor Close, can return while a
	// link of this generation is still open or still dialling. Aborting
	// closes a socket and never waits on the broker.
	for l := range p.links {
		l.cutLocked()
	}
	clear(p.links)
	if keep && p.active && !p.closed {
		p.carry = true
		p.status.State = "connecting"
		return
	}
	p.epoch++
	p.carry = false
	p.active = false
	p.dirty, p.all, p.alerts = map[int64]struct{}{}, false, nil
	// The counts describe the current setting only: figures from a broker
	// or prefix the Owner has replaced must not read as this one's.
	p.status = Status{}
	if on && !p.closed {
		p.status.State = "connecting"
	} else {
		p.status.State = "off"
	}
}

// DevicePolled queues a device's state after a poll. It does nothing while
// publishing is off, and never waits.
func (p *Publisher) DevicePolled(id int64) {
	if p == nil {
		return
	}
	p.init()
	p.mu.Lock()
	queued := false
	if p.active {
		if _, ok := p.dirty[id]; ok || len(p.dirty) < DeviceQueueLimit {
			p.dirty[id] = struct{}{}
		} else {
			p.all = true
		}
		queued = true
	}
	p.mu.Unlock()
	if queued {
		signal(p.wake)
	}
}

// Refresh asks the session for a sweep now: every adopted device's state and
// discovery message is checked, and those of a device no longer adopted are
// cleared. The API calls it after an adoption or an un-adoption, so neither
// waits for the next sweep. It does nothing while publishing is off, and
// never waits.
func (p *Publisher) Refresh() {
	if p == nil {
		return
	}
	p.init()
	p.mu.Lock()
	on := p.active
	if on {
		p.all = true
	}
	p.mu.Unlock()
	if on {
		signal(p.wake)
	}
}

// AlertSink is taken before an alert evaluation starts. It is nil while
// publishing is off; otherwise it queues that evaluation's transitions only
// if publishing is still on under the same setting when they arrive, so a
// transition from before publishing was turned on, or from before a change
// of broker, never reaches the broker. Neither it nor the sink ever waits.
func (p *Publisher) AlertSink() func([]Alert) {
	if p == nil {
		return nil
	}
	p.init()
	p.mu.Lock()
	epoch, active := p.epoch, p.active
	p.mu.Unlock()
	if !active {
		return nil
	}
	return func(items []Alert) { p.queueAlerts(epoch, items) }
}

func (p *Publisher) queueAlerts(epoch uint64, items []Alert) {
	if len(items) == 0 {
		return
	}
	now := p.now()
	payloads := make([][]byte, 0, len(items))
	for _, item := range items {
		if blob, err := json.Marshal(item); err == nil {
			payloads = append(payloads, blob)
		}
	}
	p.mu.Lock()
	if !p.active || p.epoch != epoch {
		p.mu.Unlock()
		return
	}
	for _, blob := range payloads {
		if len(p.alerts) >= AlertQueueLimit {
			p.alerts = p.alerts[1:]
			p.status.DroppedAlerts++
		}
		p.nextSeq++
		p.alerts = append(p.alerts, queuedAlert{seq: p.nextSeq, at: now, payload: blob})
	}
	p.mu.Unlock()
	signal(p.wake)
}

// Status reports what the publisher is doing. It never waits on the broker.
func (p *Publisher) Status() Status {
	if p == nil {
		return Status{State: "off"}
	}
	p.init()
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.status
	s.QueuedAlerts = len(p.alerts)
	return s
}

func (p *Publisher) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// current reports whether gen is still the publisher's generation, and the
// channel closed when it stops being so.
func (p *Publisher) current(gen uint64) (bool, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return gen == p.gen && !p.closed, p.fence
}

func (p *Publisher) revoked(gen uint64) bool {
	ok, _ := p.current(gen)
	return !ok
}

func (p *Publisher) setState(gen uint64, state string) {
	p.mu.Lock()
	if gen == p.gen {
		p.status.State = state
		if state == "connected" {
			at := p.now().Unix()
			p.status.ConnectedAt = &at
		}
	}
	p.mu.Unlock()
}

func (p *Publisher) noteError(gen uint64, err error) {
	text := describe(err)
	p.mu.Lock()
	if gen != p.gen {
		p.mu.Unlock()
		return
	}
	at := p.now().Unix()
	p.status.LastError, p.status.LastErrorAt = text, &at
	if p.status.State != "off" {
		p.status.State = "retrying"
	}
	p.mu.Unlock()
	if p.Log != nil {
		p.Log.Warn("MQTT broker unavailable; publishing will retry", "err", text)
	}
}

// describe says what went wrong without repeating the library's packet
// detail.
func describe(err error) string {
	switch {
	case err == nil:
		return ""
	case mqtt.IsConnectionRefused(err):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return "the broker did not answer in time"
	case errors.Is(err, mqtt.ErrCanceled), errors.Is(err, mqtt.ErrAbandoned):
		return "the broker did not answer in time"
	}
	return err.Error()
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// activate starts or stops accepting hooks for gen; nothing queued before it
// carries over, nor an earlier session's error, unless Reload asked for it.
// It does nothing, and reports false, once gen is revoked.
func (p *Publisher) activate(gen uint64, on bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != p.gen || p.closed {
		return false
	}
	carry := p.carry && on
	p.carry = false
	p.active = on
	p.all = on
	if !carry {
		p.dirty = map[int64]struct{}{}
		p.alerts = nil
		if !on {
			p.epoch++
		}
	}
	p.status.LastError, p.status.LastErrorAt = "", nil
	if on {
		p.status.State = "connecting"
	} else {
		p.status.State = "off"
	}
	return true
}

func (p *Publisher) markAll(gen uint64) {
	p.mu.Lock()
	if gen == p.gen {
		p.all = true
	}
	p.mu.Unlock()
}

// Run publishes while the owner has it on, until ctx ends. It returns
// promptly when ctx ends whatever the broker does: the connection is cut,
// not closed politely, and the broker sends the "offline" will.
func (p *Publisher) Run(ctx context.Context) {
	p.init()
	for {
		select {
		case <-p.reload:
		default:
		}
		gen := p.Generation()
		setting, err := p.Load(ctx)
		if ctx.Err() != nil {
			p.activate(gen, false)
			return
		}
		if err == nil && setting.Config != nil && setting.Enabled {
			p.session(ctx, gen, setting)
			if ctx.Err() != nil {
				return
			}
			p.mu.Lock()
			closed := p.closed
			p.mu.Unlock()
			if closed {
				<-ctx.Done()
				return
			}
			continue
		}
		p.activate(gen, false)
		if err != nil {
			p.noteError(gen, errors.New("the saved MQTT settings could not be read"))
		}
		select {
		case <-ctx.Done():
			return
		case <-p.reload:
		}
	}
}

// link is one connection's place in its generation. It dials once: the
// library's own reconnect, which ReadSlices attempts when a connection
// closes, is refused before anything is dialled. Revoke cuts it: a dial in
// progress is cancelled, a TCP connection is closed at once even in the
// middle of its TLS handshake, a connection that completes after that is
// closed before anything is written, and the link's context, under which
// its session reads the database and waits on pings, ends.
type link struct {
	p          *Publisher
	dialed     bool               // under p.mu
	dead       bool               // under p.mu
	violated   bool               // under p.mu: the broker sent what it must not
	pings      int                // under p.mu: PINGREQs sent and not yet answered
	conn       net.Conn           // under p.mu
	cancelDial context.CancelFunc // under p.mu
	cancel     context.CancelFunc
}

// enlist registers a link for gen, with a context that ends with ctx or
// when the link is cut, or reports false when gen is revoked.
func (p *Publisher) enlist(ctx context.Context, gen uint64) (*link, context.Context, <-chan struct{}, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != p.gen || p.closed {
		return nil, nil, nil, false
	}
	lctx, cancel := context.WithCancel(ctx)
	l := &link{p: p, cancel: cancel}
	p.links[l] = struct{}{}
	return l, lctx, p.fence, true
}

// claim allows the link's one dial, which cancel ends early.
func (l *link) claim(cancel context.CancelFunc) bool {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.dead || l.dialed {
		return false
	}
	l.dialed, l.cancelDial = true, cancel
	return true
}

// hold takes the TCP connection before any TLS handshake, so a cut closes it
// at once rather than when the cancelled handshake gets round to it.
func (l *link) hold(conn net.Conn) error {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.dead {
		return errRevoked
	}
	l.conn = conn
	return nil
}

func (l *link) track(conn net.Conn, err error) (net.Conn, error) {
	if err != nil {
		return nil, err
	}
	guarded := &inboundGuard{Conn: conn, l: l}
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.dead {
		abort(conn)
		return nil, errRevoked
	}
	l.conn = guarded
	return guarded, nil
}

// expectPing counts a PINGREQ about to be sent, so its PINGRESP is allowed.
func (l *link) expectPing() {
	l.p.mu.Lock()
	l.pings++
	l.p.mu.Unlock()
}

// pong takes one PINGRESP, and reports false for one nobody asked for.
func (l *link) pong() bool {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	if l.pings == 0 {
		return false
	}
	l.pings--
	return true
}

// cut aborts the link's connection, or its dial, and refuses any later one.
func (l *link) cut() {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	l.cutLocked()
	delete(l.p.links, l)
}

func (l *link) cutLocked() {
	l.dead = true
	l.cancel()
	if l.cancelDial != nil {
		l.cancelDial()
	}
	if l.conn != nil {
		abort(l.conn)
	}
}

func (l *link) violation() bool {
	l.p.mu.Lock()
	defer l.p.mu.Unlock()
	return l.violated
}

// abort closes a connection at once: under TLS the TCP connection itself, so
// no close-notify is written to a broker that stopped reading, and with a
// zero linger, so what the kernel still holds is discarded rather than
// delivered after the change that cut it. It never waits on the broker.
func abort(conn net.Conn) {
	raw := conn
	if c, ok := conn.(interface{ NetConn() net.Conn }); ok {
		raw = c.NetConn()
	}
	if tcp, ok := raw.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = raw.Close()
}

// inboundGuard reads what the broker sends ahead of the library and ends
// the connection at the first byte of anything but the two packets a
// publish-only client expects: one CONNACK, first, and after it one PINGRESP
// for each PINGREQ sent, each of its fixed size. The library never sees, let
// alone answers, a PUBLISH, PUBREL or any other packet a broker pushes, and
// an unasked PINGRESP cannot pass for the answer to a later PINGREQ.
type inboundGuard struct {
	net.Conn
	l *link
	// Parse state, used by the library's one reading goroutine only.
	connacked bool
	inLength  bool
	length    int
	shift     uint
	want      int
	body      int
}

// NetConn is the connection under the guard, for abort.
func (g *inboundGuard) NetConn() net.Conn {
	if c, ok := g.Conn.(interface{ NetConn() net.Conn }); ok {
		return c.NetConn()
	}
	return g.Conn
}

func (g *inboundGuard) Read(b []byte) (int, error) {
	n, err := g.Conn.Read(b)
	if g.scan(b[:n]) {
		g.l.p.mu.Lock()
		g.l.violated = true
		g.l.p.mu.Unlock()
		g.l.cut()
		return 0, errInbound
	}
	return n, err
}

// scan follows the packet stream and reports whether b breaks it.
func (g *inboundGuard) scan(b []byte) bool {
	for len(b) > 0 {
		switch {
		case g.body > 0:
			k := min(g.body, len(b))
			g.body -= k
			b = b[k:]
		case !g.inLength:
			kind, flags := b[0]>>4, b[0]&0x0f
			b = b[1:]
			switch {
			case kind == 2 && flags == 0 && !g.connacked: // CONNACK
				g.connacked, g.want = true, 2
			case kind == 13 && flags == 0 && g.connacked && g.l.pong(): // PINGRESP
				g.want = 0
			default:
				return true
			}
			g.inLength, g.length, g.shift = true, 0, 0
		default:
			c := b[0]
			b = b[1:]
			g.length |= int(c&0x7f) << g.shift
			g.shift += 7
			if c&0x80 != 0 {
				if g.shift >= 28 {
					return true
				}
				continue
			}
			g.inLength = false
			if g.length != g.want {
				return true
			}
			g.body = g.length
		}
	}
	return false
}

func (p *Publisher) newClient(config integrations.MQTTConfig, clientID string, will bool, l *link) (*mqtt.Client, error) {
	settings := &mqtt.Config{
		Dialer: func(ctx context.Context) (net.Conn, error) {
			dctx, cancel := context.WithCancel(ctx)
			defer cancel()
			if !l.claim(cancel) {
				return nil, errRevoked
			}
			if p.Dial != nil {
				return l.track(p.Dial(dctx, config, l.hold))
			}
			return l.track(config.Dial(dctx, l.hold))
		},
		PauseTimeout: p.IOTimeout,
		UserName:     config.Username,
		KeepAlive:    keepAlive,
		CleanSession: true,
		// Publishing at most once only: no transaction slots, no
		// in-memory resend store to grow.
		AtLeastOnceMax: 0, ExactlyOnceMax: 0,
	}
	if config.Password != "" {
		settings.Password = []byte(config.Password)
	}
	if will {
		settings.Will.Topic, settings.Will.Message, settings.Will.Retain = Topics(config.TopicPrefix).Status, []byte("offline"), true
	}
	return mqtt.VolatileSession(clientID, settings)
}

// read connects the client and then reads until the connection ends. One
// ReadSlices call does both: it answers keep-alives itself and returns only
// on an error (the guard turns anything else the broker sends into one).
// The link is cut the moment reading ends, so a write still in progress
// fails at once rather than after its timeout.
func read(client *mqtt.Client, l *link, out chan<- error, done chan<- struct{}) {
	defer close(done)
	_, _, err := client.ReadSlices()
	l.cut()
	var big *mqtt.BigMessage
	if err == nil || errors.As(err, &big) || l.violation() {
		err = errInbound
	}
	out <- err
}

// destination is where a session publishes: the topic prefix, the revision
// of the setting it belongs to, and the devices recorded as retained there;
// and for Home Assistant discovery whether it is on, its prefix, the
// controller's identifier part, and the devices whose discovery message is
// recorded as retained under discoveryRecorded.
type destination struct {
	prefix   string
	revision int64
	retained map[int64]struct{}

	discovery         bool
	discoveryPrefix   string
	node              string
	discoveryRecorded string
	discoveryRetained map[string]struct{}
}

// session publishes under gen until gen is revoked or ctx ends, connecting
// again with backoff whenever a connection fails.
func (p *Publisher) session(ctx context.Context, gen uint64, setting Setting) {
	config := *setting.Config
	if !p.activate(gen, true) {
		return
	}
	dest := &destination{prefix: config.TopicPrefix, revision: setting.Revision, retained: map[int64]struct{}{},
		discovery: setting.Discovery && setting.DiscoveryNode != "", discoveryPrefix: setting.DiscoveryPrefix,
		node: setting.DiscoveryNode, discoveryRecorded: setting.DiscoveryRetainedPrefix, discoveryRetained: map[string]struct{}{}}
	for _, id := range setting.Retained {
		dest.retained[id] = struct{}{}
	}
	for _, key := range setting.DiscoveryRetained {
		dest.discoveryRetained[key] = struct{}{}
	}
	backoff := p.ReconnectMin
	for {
		up, err := p.connection(ctx, gen, config, dest)
		ok, fence := p.current(gen)
		if !ok || ctx.Err() != nil {
			return
		}
		p.noteError(gen, err)
		if up >= p.ReconnectMax {
			backoff = p.ReconnectMin
		}
		wait := backoff
		if mqtt.IsConnectionRefused(err) {
			wait = p.ReconnectMax
		} else {
			backoff = min(backoff*2, p.ReconnectMax)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-fence:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// connection runs one broker connection and reports how long it stayed up.
// It returns a nil error only when gen was revoked or ctx ended.
func (p *Publisher) connection(ctx context.Context, gen uint64, config integrations.MQTTConfig,
	dest *destination) (time.Duration, error) {
	l, lctx, fence, ok := p.enlist(ctx, gen)
	if !ok {
		return 0, nil
	}
	stopCut := context.AfterFunc(ctx, l.cut)
	client, err := p.newClient(config, config.ClientID, true, l)
	if err != nil {
		stopCut()
		l.cut()
		return 0, err
	}
	readErr := make(chan error, 1)
	readDone := make(chan struct{})
	go read(client, l, readErr, readDone)
	// Cut before Close: Close would otherwise write to a broker that may
	// have stopped reading. No DISCONNECT is sent, so the broker sends the
	// "offline" will.
	defer func() {
		stopCut()
		l.cut()
		_ = client.Close()
		<-readDone
	}()

	timeout := time.NewTimer(p.IOTimeout + time.Second)
	select {
	case <-client.Online():
		timeout.Stop()
	case err := <-readErr:
		timeout.Stop()
		return 0, err
	case <-timeout.C:
		return 0, errors.New("the broker did not answer in time")
	case <-fence:
		timeout.Stop()
		return 0, nil
	case <-ctx.Done():
		timeout.Stop()
		return 0, nil
	}
	since := time.Now()
	up := func() time.Duration { return time.Since(since) }
	// fail is what ended the connection: nothing when gen or ctx ended; what
	// the reader saw when it cut the link (and with it lctx) under a write
	// or a database read; otherwise err.
	fail := func(err error) (time.Duration, error) {
		if err = p.cause(gen, ctx, err); err != nil && lctx.Err() != nil {
			err = <-readErr
		}
		return up(), err
	}
	p.setState(gen, "connected")
	topics := Topics(config.TopicPrefix)
	if err := p.publish(lctx, gen, client, topics.Status, []byte("online"), true); err != nil {
		return fail(err)
	}
	p.markAll(gen)
	sent := map[int64][32]byte{}
	var wanSent *[32]byte
	// Discovery messages go out again on every connection: retained, they
	// are also what Home Assistant reads when it starts.
	discoverySent := map[string][32]byte{}
	sweep := time.NewTicker(p.Sweep)
	defer sweep.Stop()
	ping := time.NewTicker(p.pingEvery())
	defer ping.Stop()
	for {
		if err := p.flush(lctx, gen, l, client, dest, sent, &wanSent, discoverySent); err != nil {
			return fail(err)
		}
		select {
		case <-ctx.Done():
			return up(), nil
		case <-fence:
			return up(), nil
		case err := <-readErr:
			return up(), err
		case <-p.wake:
		case <-sweep.C:
			p.markAll(gen)
		case <-ping.C:
			if err := p.ping(lctx, l, client, false); err != nil {
				return fail(err)
			}
		}
	}
}

// cause is nil when err is only the end of gen or ctx.
func (p *Publisher) cause(gen uint64, ctx context.Context, err error) error {
	if ctx.Err() != nil || p.revoked(gen) {
		return nil
	}
	return err
}

func (p *Publisher) pingEvery() time.Duration {
	if p.PingEvery > 0 {
		return p.PingEvery
	}
	return keepAlive * time.Second / 2
}

// ping keeps an idle session open and proves the broker still answers; a
// session that published recently needs none unless force. An unanswered
// PING ends the connection.
func (p *Publisher) ping(ctx context.Context, l *link, client *mqtt.Client, force bool) error {
	p.mu.Lock()
	last := p.status.LastPublishAt
	p.mu.Unlock()
	if !force && last != nil && p.now().Sub(time.Unix(*last, 0)) < p.pingEvery() {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
	defer cancel()
	l.expectPing()
	return client.Ping(pctx.Done())
}

func (p *Publisher) publish(ctx context.Context, gen uint64, client *mqtt.Client, topic string, payload []byte, retain bool) error {
	if p.revoked(gen) {
		return errRevoked
	}
	pctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
	defer cancel()
	var err error
	if retain {
		err = client.PublishRetained(pctx.Done(), payload, topic)
	} else {
		err = client.Publish(pctx.Done(), payload, topic)
	}
	if err != nil {
		return err
	}
	p.mu.Lock()
	if gen == p.gen {
		at := p.now().Unix()
		p.status.LastPublishAt = &at
		p.status.Published++
	}
	p.mu.Unlock()
	return nil
}

// flush sends the queued alert transitions, oldest first, then every queued
// device whose state changed since this connection last sent it, each
// before its discovery message while discovery is on. On a sweep it also
// clears the discovery message and the retained state of every recorded
// device no longer adopted, clears every recorded discovery message once
// discovery is off or its prefix changed, sends the controller's discovery
// message, and sends the internet state if it changed. A failure leaves what
// was not sent queued. A database failure keeps the connection: what could
// not be read or recorded is tried again at the next sweep.
func (p *Publisher) flush(ctx context.Context, gen uint64, l *link, client *mqtt.Client, dest *destination,
	sent map[int64][32]byte, wanSent **[32]byte, discoverySent map[string][32]byte) error {
	topics := Topics(dest.prefix)
	p.mu.Lock()
	sweeping := p.all
	p.mu.Unlock()
	if sweeping {
		// The controller is announced before the alert transitions, after
		// any clear of an earlier prefix: on a first connection its Alerts
		// entity is then announced before the first alert arrives.
		if err := p.clearDiscovery(ctx, gen, l, client, dest, discoverySent); err != nil {
			return err
		}
		if err := p.sendDiscovery(ctx, gen, client, dest, []discoveryEntry{{key: controllerKey}}, discoverySent); err != nil {
			if !errors.Is(err, errNotRecorded) {
				return err
			}
			if ctx.Err() != nil || p.revoked(gen) {
				return errRevoked
			}
			if p.Log != nil {
				p.Log.Warn("MQTT retained discovery messages could not be recorded", "err", err)
			}
		}
	}
	// While discovery is on, the alert transitions wait for the controller's
	// discovery message on this connection, which holds their Alerts entity:
	// sent before it, a transition would reach no entity. When it could not
	// be sent (its record failed, or the clears of an earlier prefix are not
	// recorded yet) they stay queued, and the next sweep tries again.
	if _, announced := discoverySent[controllerKey]; !dest.discovery || announced {
		for {
			p.mu.Lock()
			cutoff := p.now().Add(-AlertMaxAge)
			for len(p.alerts) > 0 && p.alerts[0].at.Before(cutoff) {
				p.alerts = p.alerts[1:]
				p.status.DroppedAlerts++
			}
			if len(p.alerts) == 0 {
				p.mu.Unlock()
				break
			}
			next := p.alerts[0]
			p.mu.Unlock()
			if err := p.publish(ctx, gen, client, topics.Alerts, next.payload, false); err != nil {
				return err
			}
			p.mu.Lock()
			if len(p.alerts) > 0 && p.alerts[0].seq == next.seq {
				p.alerts = p.alerts[1:]
			}
			p.mu.Unlock()
		}
	}

	p.mu.Lock()
	dirty, all := p.dirty, p.all
	p.dirty, p.all = map[int64]struct{}{}, false
	p.mu.Unlock()
	if len(dirty) == 0 && !all {
		return nil
	}
	requeue := func() {
		p.mu.Lock()
		if gen == p.gen {
			for id := range dirty {
				if len(p.dirty) < DeviceQueueLimit {
					p.dirty[id] = struct{}{}
				}
			}
			p.all = p.all || all
		}
		p.mu.Unlock()
	}
	// failed ends a flush on an error that is not the broker's.
	failed := func(what string, err error) error {
		requeue()
		if ctx.Err() != nil || p.revoked(gen) {
			return errRevoked
		}
		if p.Log != nil {
			p.Log.Warn(what, "err", err)
		}
		return nil
	}
	// discoveryFailed ends a flush on a broker error. A discovery record that
	// could not be written only logs: the states and the internet state still
	// go out, and the next sweep announces again.
	discoveryFailed := func(err error) error {
		if !errors.Is(err, errNotRecorded) {
			requeue()
			return err
		}
		if ctx.Err() != nil || p.revoked(gen) {
			requeue()
			return errRevoked
		}
		if p.Log != nil {
			p.Log.Warn("MQTT retained discovery messages could not be recorded", "err", err)
		}
		return nil
	}
	if !all {
		// Only the polled devices, read by number.
		ids := make([]int64, 0, len(dirty))
		for id := range dirty {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for chunk := range slices.Chunk(ids, DevicePage) {
			page, err := p.readDevices(ctx, DeviceQuery{IDs: chunk})
			if err != nil {
				return failed("MQTT device states could not be read", err)
			}
			// A router's state goes before its discovery message: a router
			// added under a removed router's number then has its own state
			// retained by the time Home Assistant subscribes for it.
			if err := p.clearReplaced(ctx, gen, l, client, dest, page, discoverySent); err != nil {
				requeue()
				return err
			}
			if err := p.sendDevices(ctx, gen, client, dest, page, sent, dirty); err != nil {
				if errors.Is(err, errNotRecorded) {
					return failed("MQTT retained device states could not be recorded", err)
				}
				requeue()
				return err
			}
			if err := p.sendDiscovery(ctx, gen, client, dest, withState(dest.discoveryEntries(page), sent), discoverySent); err != nil {
				if err := discoveryFailed(err); err != nil {
					return err
				}
			}
			for _, id := range chunk {
				// Not adopted any more: the sweep clears it.
				delete(dirty, id)
			}
		}
		return nil
	}

	if err := p.clearDiscovery(ctx, gen, l, client, dest, discoverySent); err != nil {
		requeue()
		return err
	}
	if err := p.sendDiscovery(ctx, gen, client, dest, []discoveryEntry{{key: controllerKey}}, discoverySent); err != nil {
		if err := discoveryFailed(err); err != nil {
			return err
		}
	}
	present := map[int64]bool{}
	presentKeys := map[string]bool{controllerKey: true}
	var after int64
	for {
		page, err := p.readDevices(ctx, DeviceQuery{AfterID: after, Limit: DevicePage})
		if err != nil {
			return failed("MQTT device states could not be read", err)
		}
		for _, d := range page {
			present[d.ID], after = true, d.ID
		}
		entries := dest.discoveryEntries(page)
		for _, e := range entries {
			presentKeys[e.key] = true
		}
		if err := p.clearReplaced(ctx, gen, l, client, dest, page, discoverySent); err != nil {
			requeue()
			return err
		}
		if err := p.sendDevices(ctx, gen, client, dest, page, sent, nil); err != nil {
			if errors.Is(err, errNotRecorded) {
				return failed("MQTT retained device states could not be recorded", err)
			}
			requeue()
			return err
		}
		if err := p.sendDiscovery(ctx, gen, client, dest, withState(entries, sent), discoverySent); err != nil {
			if err := discoveryFailed(err); err != nil {
				return err
			}
		}
		if len(page) < DevicePage {
			break
		}
	}
	// A removed router's discovery message is cleared before its state:
	// Home Assistant then removes its entities, and none of them is left to
	// read the empty state.
	if dest.discoveryActive() {
		var discoveryGone []string
		for key := range dest.discoveryRetained {
			if !presentKeys[key] {
				discoveryGone = append(discoveryGone, key)
			}
		}
		if err := p.clearDiscoveryKeys(ctx, gen, l, client, dest, discoveryGone, discoverySent); err != nil {
			return err
		}
	}
	gone := make([]int64, 0)
	for id := range dest.retained {
		if !present[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		slices.Sort(gone)
		for _, id := range gone {
			// An empty retained message clears the broker's copy.
			if err := p.publish(ctx, gen, client, deviceTopic(dest.prefix, id), nil, true); err != nil {
				p.markAll(gen)
				return err
			}
			delete(sent, id)
		}
		// QoS 0 has no receipt, but a broker handles one connection's
		// packets in order: its answer to a PING sent after the clears
		// shows it has read them. Until then they stay recorded, and are
		// cleared again on the next connection.
		if err := p.ping(ctx, l, client, true); err != nil {
			p.markAll(gen)
			return err
		}
		kept := make(map[int64]struct{}, len(dest.retained))
		for id := range dest.retained {
			if present[id] {
				kept[id] = struct{}{}
			}
		}
		if err := p.record(ctx, gen, dest.revision, kept); err != nil {
			if p.revoked(gen) || ctx.Err() != nil {
				return errRevoked
			}
			if p.Log != nil {
				p.Log.Warn("MQTT retained device states could not be recorded", "err", err)
			}
		} else {
			dest.retained = kept
		}
	}
	if p.WAN != nil {
		rctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
		wan, err := p.WAN(rctx)
		cancel()
		if err != nil {
			if ctx.Err() != nil || p.revoked(gen) {
				return errRevoked
			}
			if p.Log != nil {
				p.Log.Warn("MQTT internet state could not be read", "err", err)
			}
			return nil
		}
		payload, err := json.Marshal(wan)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(payload)
		if *wanSent == nil || **wanSent != sum {
			if err := p.publish(ctx, gen, client, topics.WAN, payload, true); err != nil {
				p.markAll(gen)
				return err
			}
			*wanSent = &sum
		}
	}
	return nil
}

// errNotRecorded stops a device state from being sent: its retained topic
// could not be recorded first, so it could never be cleared.
var errNotRecorded = errors.New("the retained device states could not be recorded")

func (p *Publisher) readDevices(ctx context.Context, q DeviceQuery) ([]Device, error) {
	rctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
	defer cancel()
	return p.Devices(rctx, q)
}

// sendDevices publishes each device in page whose state changed since this
// connection last sent it, deleting it from dirty (when given) once sent. A
// device not yet recorded as retained is recorded before anything is sent,
// so no retained topic exists that the controller does not know of.
func (p *Publisher) sendDevices(ctx context.Context, gen uint64, client *mqtt.Client, dest *destination,
	page []Device, sent map[int64][32]byte, dirty map[int64]struct{}) error {
	type outgoing struct {
		id      int64
		payload []byte
		sum     [32]byte
	}
	var out []outgoing
	var added []int64
	for _, d := range page {
		payload, err := json.Marshal(d)
		if err != nil {
			delete(dirty, d.ID)
			continue
		}
		sum := sha256.Sum256(payload)
		if prev, ok := sent[d.ID]; ok && prev == sum {
			delete(dirty, d.ID)
			continue
		}
		if _, ok := dest.retained[d.ID]; !ok {
			if len(dest.retained)+len(added) >= DeviceQueueLimit {
				// One that cannot be recorded is not sent.
				delete(dirty, d.ID)
				continue
			}
			added = append(added, d.ID)
		}
		out = append(out, outgoing{d.ID, payload, sum})
	}
	if len(added) > 0 {
		next := make(map[int64]struct{}, len(dest.retained)+len(added))
		for id := range dest.retained {
			next[id] = struct{}{}
		}
		for _, id := range added {
			next[id] = struct{}{}
		}
		if err := p.record(ctx, gen, dest.revision, next); err != nil {
			return fmt.Errorf("%w: %w", errNotRecorded, err)
		}
		dest.retained = next
	}
	for _, o := range out {
		if err := p.publish(ctx, gen, client, deviceTopic(dest.prefix, o.id), o.payload, true); err != nil {
			return err
		}
		sent[o.id] = o.sum
		delete(dirty, o.id)
	}
	return nil
}

// record saves which devices have a retained state on the broker of the
// setting at revision. It fails once gen is revoked, or once the stored
// setting has moved past revision, and ends with the controller.
func (p *Publisher) record(ctx context.Context, gen uint64, revision int64, retained map[int64]struct{}) error {
	if p.Retained == nil {
		return nil
	}
	if p.revoked(gen) {
		return errRevoked
	}
	ids := make([]int64, 0, len(retained))
	for id := range retained {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	rctx, cancel := context.WithTimeout(ctx, p.IOTimeout)
	defer cancel()
	return p.Retained(rctx, revision, ids)
}

// TestResult is the outcome of a connection test.
type TestResult struct {
	// State is "published" (connected and sent a test message),
	// "connected" (connected and sent nothing, as publishing is off) or
	// "failed".
	State     string `json:"state"`
	Topic     string `json:"topic,omitempty"`
	Error     string `json:"error,omitempty"`
	CheckedAt int64  `json:"checked_at"`
}

// Test connects to the broker with its own client identifier, so a running
// session is not displaced, and disconnects. With publish it first sends one
// message to the test topic; without it, it sends nothing at all. gen is the
// Generation read before the setting was loaded: if the setting changed since,
// or changes during the test, the test is cut and sends nothing more.
func (p *Publisher) Test(ctx context.Context, gen uint64, config integrations.MQTTConfig, publish bool) TestResult {
	p.init()
	result := TestResult{CheckedAt: p.now().Unix(), State: "failed"}
	l, lctx, fence, ok := p.enlist(ctx, gen)
	if !ok {
		result.Error = "the MQTT settings changed or the controller is stopping; test again"
		return result
	}
	client, err := p.newClient(config, testClientID(config.ClientID), false, l)
	if err != nil {
		l.cut()
		result.Error = describe(err)
		return result
	}
	// Revoke and Close cut this link with every other; a cancelled request
	// cuts it too, so a write stalled on the broker ends at once.
	stopCut := context.AfterFunc(ctx, l.cut)
	readErr := make(chan error, 1)
	readDone := make(chan struct{})
	go read(client, l, readErr, readDone)
	defer func() {
		stopCut()
		l.cut()
		_ = client.Close()
		<-readDone
	}()
	timeout := time.NewTimer(p.IOTimeout + time.Second)
	defer timeout.Stop()
	select {
	case <-client.Online():
	case err := <-readErr:
		result.Error = describe(err)
		return result
	case <-timeout.C:
		result.Error = "the broker did not answer in time"
		return result
	case <-fence:
		result.Error = "the MQTT settings changed or the controller is stopping; test again"
		return result
	case <-ctx.Done():
		result.Error = "the test was cancelled"
		return result
	}
	if publish {
		topic := Topics(config.TopicPrefix).Test
		payload, _ := json.Marshal(map[string]any{"test": true, "at": p.now().Unix()})
		pctx, cancel := context.WithTimeout(lctx, p.IOTimeout)
		err := errRevoked
		if !p.revoked(gen) {
			err = client.Publish(pctx.Done(), payload, topic)
		}
		cancel()
		if err != nil {
			if p.revoked(gen) {
				result.Error = "the MQTT settings changed or the controller is stopping; test again"
			} else {
				result.Error = describe(err)
			}
			return result
		}
		result.State, result.Topic = "published", topic
	} else {
		result.State = "connected"
	}
	// DISCONNECT gets two seconds; then the connection is cut under it.
	cut := time.AfterFunc(2*time.Second, l.cut)
	_ = client.Disconnect(nil)
	cut.Stop()
	return result
}

// testClientID differs from the session's in its last letter, and stays
// within the 23 letters and digits every MQTT 3.1.1 broker accepts.
func testClientID(id string) string {
	if len(id) >= 23 {
		id = id[:22]
	}
	return id + "t"
}
