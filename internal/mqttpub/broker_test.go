package mqttpub

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

// fakeBroker is an in-process MQTT 3.1.1 server: it reads the real packets
// off a TCP connection, checks them against the specification, answers
// CONNECT and PINGREQ, and records every CONNECT and PUBLISH. Anything a
// publish-only client must never send (SUBSCRIBE, QoS above 0, a malformed
// packet) is recorded as a violation and fails the test.
type fakeBroker struct {
	t  *testing.T
	ln net.Listener
	// refuse is the CONNACK return code; 0 accepts.
	refuse atomic.Uint32
	// push is a packet the broker sends the next client it accepts,
	// unsolicited, once.
	push atomic.Pointer[[]byte]
	// silentPing makes the broker ignore PINGREQ, as a half-dead one does.
	silentPing atomic.Bool
	// doublePong makes the broker answer each PINGREQ twice.
	doublePong atomic.Bool

	mu         sync.Mutex
	pings      int
	accepted   int
	connects   []connectInfo
	messages   []message
	violations []string
	disconnect int
	conns      []net.Conn
}

type connectInfo struct {
	clientID, username, password string
	hasUsername, hasPassword     bool
	willTopic                    string
	willMessage                  []byte
	willRetain                   bool
	willQoS                      byte
	keepAlive                    uint16
	cleanSession                 bool
}

type message struct {
	topic   string
	payload []byte
	retain  bool
	// will marks the will the broker published for a connection that
	// ended without DISCONNECT (MQTT-3.1.2-8).
	will bool
}

func startBroker(t *testing.T) *fakeBroker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &fakeBroker{t: t, ln: ln}
	go b.accept()
	t.Cleanup(func() {
		ln.Close()
		b.mu.Lock()
		for _, conn := range b.conns {
			conn.Close()
		}
		violations := append([]string(nil), b.violations...)
		b.mu.Unlock()
		for _, v := range violations {
			t.Errorf("MQTT violation: %s", v)
		}
	})
	return b
}

// dial connects to the broker; Publisher.Dial uses it in place of the
// configuration's own dialler, which refuses loopback addresses.
func (b *fakeBroker) dial(ctx context.Context, _ integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", b.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	if err := hold(conn); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (b *fakeBroker) violate(format string, args ...any) {
	b.mu.Lock()
	b.violations = append(b.violations, fmt.Sprintf(format, args...))
	b.mu.Unlock()
}

func (b *fakeBroker) accept() {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.mu.Lock()
		b.accepted++
		b.conns = append(b.conns, conn)
		b.mu.Unlock()
		go b.serve(conn)
	}
}

// dropAll closes every connection from the broker's side.
func (b *fakeBroker) dropAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, conn := range b.conns {
		conn.Close()
	}
	b.conns = nil
}

func readPacket(r *bufio.Reader) (kind, flags byte, body []byte, err error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, nil, err
	}
	var length, shift int
	for i := 0; ; i++ {
		if i == 4 {
			return 0, 0, nil, errors.New("remaining length longer than four bytes")
		}
		c, err := r.ReadByte()
		if err != nil {
			return 0, 0, nil, err
		}
		length |= int(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
	}
	body = make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, 0, nil, err
	}
	return first >> 4, first & 0x0f, body, nil
}

// field reads one length-prefixed string or binary field.
func field(b []byte) ([]byte, []byte, bool) {
	if len(b) < 2 {
		return nil, nil, false
	}
	n := int(binary.BigEndian.Uint16(b))
	if len(b) < 2+n {
		return nil, nil, false
	}
	return b[2 : 2+n], b[2+n:], true
}

func parseConnect(body []byte) (connectInfo, error) {
	var info connectInfo
	name, rest, ok := field(body)
	if !ok || string(name) != "MQTT" || len(rest) < 4 {
		return info, errors.New("CONNECT protocol name is not MQTT")
	}
	level, flags := rest[0], rest[1]
	if level != 4 {
		return info, fmt.Errorf("CONNECT protocol level %d, want 4 (MQTT 3.1.1)", level)
	}
	if flags&0x01 != 0 {
		return info, errors.New("CONNECT reserved flag set (MQTT-3.1.2-3)")
	}
	info.keepAlive = binary.BigEndian.Uint16(rest[2:4])
	info.cleanSession = flags&0x02 != 0
	rest = rest[4:]
	var id []byte
	if id, rest, ok = field(rest); !ok {
		return info, errors.New("CONNECT client identifier truncated")
	}
	info.clientID = string(id)
	if flags&0x04 != 0 {
		var topic, msg []byte
		if topic, rest, ok = field(rest); !ok {
			return info, errors.New("CONNECT will topic truncated")
		}
		if msg, rest, ok = field(rest); !ok {
			return info, errors.New("CONNECT will message truncated")
		}
		info.willTopic, info.willMessage = string(topic), msg
		info.willQoS, info.willRetain = (flags>>3)&0x03, flags&0x20 != 0
	} else if flags&0x38 != 0 {
		return info, errors.New("CONNECT will QoS or retain without a will (MQTT-3.1.2-11)")
	}
	if flags&0x80 != 0 {
		var user []byte
		if user, rest, ok = field(rest); !ok {
			return info, errors.New("CONNECT username truncated")
		}
		info.username, info.hasUsername = string(user), true
	}
	if flags&0x40 != 0 {
		if flags&0x80 == 0 {
			return info, errors.New("CONNECT password without username (MQTT-3.1.2-22)")
		}
		var pass []byte
		if pass, rest, ok = field(rest); !ok {
			return info, errors.New("CONNECT password truncated")
		}
		info.password, info.hasPassword = string(pass), true
	}
	if len(rest) != 0 {
		return info, errors.New("CONNECT has trailing bytes")
	}
	return info, nil
}

func (b *fakeBroker) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	kind, _, body, err := readPacket(r)
	if err != nil {
		return
	}
	if kind != 1 {
		b.violate("first packet type %d, want CONNECT (MQTT-3.1.0-1)", kind)
		return
	}
	info, err := parseConnect(body)
	if err != nil {
		b.violate("%v", err)
		return
	}
	code := byte(b.refuse.Load())
	b.mu.Lock()
	b.connects = append(b.connects, info)
	b.mu.Unlock()
	if _, err := conn.Write([]byte{0x20, 0x02, 0x00, code}); err != nil || code != 0 {
		return
	}
	polite := false
	defer func() {
		if !polite && info.willTopic != "" {
			b.mu.Lock()
			b.messages = append(b.messages, message{topic: info.willTopic, payload: info.willMessage, retain: info.willRetain, will: true})
			b.mu.Unlock()
		}
	}()
	if packet := b.push.Swap(nil); packet != nil {
		_, _ = conn.Write(*packet)
	}
	for {
		kind, flags, body, err := readPacket(r)
		if err != nil {
			return
		}
		switch kind {
		case 3: // PUBLISH
			if qos := (flags >> 1) & 0x03; qos != 0 {
				b.violate("PUBLISH with QoS %d; the publisher sends at most once", qos)
				return
			}
			topic, payload, ok := field(body)
			if !ok {
				b.violate("PUBLISH topic truncated")
				return
			}
			b.mu.Lock()
			b.messages = append(b.messages, message{topic: string(topic), payload: append([]byte(nil), payload...), retain: flags&0x01 != 0})
			b.mu.Unlock()
		case 12: // PINGREQ
			b.mu.Lock()
			b.pings++
			b.mu.Unlock()
			if b.silentPing.Load() {
				continue
			}
			if _, err := conn.Write([]byte{0xd0, 0x00}); err != nil {
				return
			}
			if b.doublePong.Load() {
				if _, err := conn.Write([]byte{0xd0, 0x00}); err != nil {
					return
				}
			}
		case 14: // DISCONNECT
			polite = true
			b.mu.Lock()
			b.disconnect++
			b.mu.Unlock()
			return
		case 8:
			b.violate("SUBSCRIBE sent; the publisher must never subscribe")
			return
		default:
			b.violate("unexpected packet type %d", kind)
			return
		}
	}
}

func (b *fakeBroker) snapshot() (accepted int, connects []connectInfo, messages []message, disconnects int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.accepted, append([]connectInfo(nil), b.connects...), append([]message(nil), b.messages...), b.disconnect
}

func (b *fakeBroker) topicMessages(topic string) []message {
	_, _, messages, _ := b.snapshot()
	var out []message
	for _, m := range messages {
		if m.topic == topic {
			out = append(out, m)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// stallConn is a connection to a broker that stopped reading: once stalled,
// a write blocks until its deadline or until the connection is closed, as a
// write into a full TCP window does.
type stallConn struct {
	net.Conn
	stalled   *atomic.Bool
	blocked   chan struct{}
	closed    chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	deadline  time.Time
}

func (c *stallConn) Write(p []byte) (int, error) {
	if !c.stalled.Load() {
		return c.Conn.Write(p)
	}
	select {
	case c.blocked <- struct{}{}:
	default:
	}
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	case <-timeout:
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *stallConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *stallConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *stallConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}
