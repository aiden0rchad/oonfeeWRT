package integrations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DefaultMQTTTopicPrefix is the first topic level when the owner names none.
const DefaultMQTTTopicPrefix = "oonfeewrt"

// MQTTConfig is the owner's broker connection (D31). It is encrypted as a
// whole; never return this type from an API.
type MQTTConfig struct {
	Host           string `json:"host"`
	Port           int    `json:"port"`
	TLS            bool   `json:"tls"`
	TLSFingerprint string `json:"tls_fingerprint"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	TopicPrefix    string `json:"topic_prefix"`
	// ClientID is made once, when the connection is first saved, and kept
	// across edits, so the broker sees one client. 21 letters and digits:
	// MQTT 3.1.1 servers must accept 1 to 23 of them (MQTT-3.1.3-5).
	ClientID string `json:"client_id"`
}

// Normalize validates c and puts it in its stored form. A missing topic
// prefix becomes DefaultMQTTTopicPrefix and a missing client identifier is
// generated.
func (c *MQTTConfig) Normalize() error {
	host := strings.ToLower(strings.TrimSpace(c.Host))
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if address, err := netip.ParseAddr(host); err == nil {
		if !allowedServiceIP(address) {
			return errors.New("loopback, link-local, cloud-metadata, shared-address, and multicast brokers are not allowed")
		}
		host = address.Unmap().String()
	} else if !validHostname(host) {
		return errors.New("the broker must be a host name or an IP address, without a scheme, port, or path")
	} else if name := strings.TrimSuffix(host, "."); name == "localhost" || strings.HasSuffix(name, ".localhost") {
		// Always loopback (RFC 6761); the dial would refuse it anyway.
		return errors.New("loopback, link-local, cloud-metadata, shared-address, and multicast brokers are not allowed")
	}
	c.Host = host
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("the broker port must be between 1 and 65535")
	}
	c.TLSFingerprint = strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(c.TLSFingerprint), "sha256:"), ":", ""))
	if c.TLSFingerprint != "" {
		if !c.TLS {
			return errors.New("a certificate pin needs TLS")
		}
		pin, err := hex.DecodeString(c.TLSFingerprint)
		if err != nil || len(pin) != sha256.Size {
			return errors.New("the certificate fingerprint must be a SHA-256 value (64 hexadecimal characters)")
		}
	}
	if len(c.Username) > 256 || !utf8.ValidString(c.Username) || strings.ContainsAny(c.Username, "\r\n\x00") ||
		len(c.Password) > 1024 || strings.ContainsAny(c.Password, "\x00") {
		return errors.New("the username or password is invalid or too long")
	}
	// MQTT 3.1.1 sends a password only with a user name (MQTT-3.1.2-22).
	if c.Username == "" && c.Password != "" {
		return errors.New("a username is required when a password is set")
	}
	c.TopicPrefix = strings.TrimSpace(c.TopicPrefix)
	if c.TopicPrefix == "" {
		c.TopicPrefix = DefaultMQTTTopicPrefix
	}
	if !validTopicPrefix(c.TopicPrefix) {
		return errors.New("the topic prefix must be 1 to 64 letters, digits, hyphens or underscores, in levels separated by single slashes")
	}
	if c.ClientID == "" {
		var b [6]byte
		if _, err := rand.Read(b[:]); err != nil {
			return errors.New("a client identifier could not be generated")
		}
		c.ClientID = "oonfeewrt" + hex.EncodeToString(b[:])
	}
	if len(c.ClientID) > 23 || strings.TrimLeft(c.ClientID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return errors.New("the stored client identifier is invalid")
	}
	return nil
}

// SameBroker reports whether c and other reach the same broker as the same
// account, so a saved password may be kept for an edit.
func (c MQTTConfig) SameBroker(other MQTTConfig) bool {
	return c.Host == other.Host && c.Port == other.Port && c.TLS == other.TLS &&
		c.TLSFingerprint == other.TLSFingerprint && c.Username == other.Username
}

func validHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// validTopicPrefix keeps the prefix to plain topic levels: no wildcards, no
// "$" system topics, no empty levels.
func validTopicPrefix(prefix string) bool {
	if len(prefix) > 64 {
		return false
	}
	for _, level := range strings.Split(prefix, "/") {
		if level == "" {
			return false
		}
		for _, r := range level {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return false
			}
		}
	}
	return true
}

// Dial opens the connection to the broker under the rules the AdGuard Home
// connection follows: the name is resolved once, every address it resolves
// to must be allowed, and the checked address is dialled. With TLS, the
// certificate is verified normally, or against the exact pin when one is set.
// hold is given the TCP connection before any TLS handshake, so whoever may
// have to cut it can close it at once, mid-handshake included; if hold
// refuses it, the connection is closed and nothing is written to it.
func (c MQTTConfig) Dial(ctx context.Context, hold func(net.Conn) error) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: -1}
	conn, err := dialService(ctx, net.JoinHostPort(c.Host, strconv.Itoa(c.Port)), net.DefaultResolver.LookupIPAddr, dialer.DialContext)
	if err != nil {
		return nil, err
	}
	if err := hold(conn); err != nil {
		conn.Close()
		return nil, err
	}
	if !c.TLS {
		return conn, nil
	}
	config := serviceTLS(c.TLSFingerprint)
	config.ServerName = c.Host
	secure := tls.Client(conn, config)
	if err := secure.HandshakeContext(ctx); err != nil {
		conn.Close()
		return nil, errors.New("TLS with the broker failed: " + err.Error())
	}
	return secure, nil
}
