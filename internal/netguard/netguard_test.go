package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

// The boundary between a service on the owner's network or the internet and
// an address no configured service is reached at.
func TestAllowed(t *testing.T) {
	for _, ok := range []string{"10.0.0.2", "192.168.1.10", "172.16.0.1", "8.8.8.8", "fd12::1", "2606:4700::1111", "::ffff:10.0.0.2"} {
		if !Allowed(netip.MustParseAddr(ok)) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{
		"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "100.64.0.1", "192.0.2.7", "0.0.0.0", "224.0.0.1",
		"2001:db8::1", "3fff::1", "3ffe::1", "fec0::1", "::10.0.0.2", "::ffff:0:7f00:1", "fd00:ec2::254", "4000::1",
		"::ffff:127.0.0.1",
	} {
		if Allowed(netip.MustParseAddr(bad)) {
			t.Errorf("%s allowed", bad)
		}
	}
}

func TestDialValidatesEveryDNSAnswerBeforeConnecting(t *testing.T) {
	for _, addresses := range [][]net.IPAddr{
		{{IP: net.ParseIP("0.0.0.1")}}, {{IP: net.ParseIP("255.255.255.255")}},
		{{IP: net.ParseIP("10.0.0.2")}, {IP: net.ParseIP("169.254.169.254")}},
		{{IP: net.ParseIP("127.0.0.1")}}, {{IP: net.ParseIP("fd00:ec2::254")}},
	} {
		called := false
		_, err := Dial(context.Background(), "dns.example.test:443", func(context.Context, string) ([]net.IPAddr, error) { return addresses, nil }, func(context.Context, string, string) (net.Conn, error) { called = true; return nil, nil })
		if err == nil || called {
			t.Fatalf("unsafe DNS set connected: %+v", addresses)
		}
	}
	var lookedUp, dialed string
	_, err := Dial(context.Background(), "dns.example.test:8443", func(_ context.Context, host string) ([]net.IPAddr, error) {
		lookedUp = host
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}, nil
	}, func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = address
		return nil, errors.New("fixture stop")
	})
	if err == nil || lookedUp != "dns.example.test" || dialed != "10.0.0.2:8443" {
		t.Fatalf("did not pin resolved address: %s %s %v", lookedUp, dialed, err)
	}
}
