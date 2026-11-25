// Package netguard limits where the controller's connections to services an
// operator names (AdGuard Home, an MQTT broker, an owner's LibreSpeed server)
// can go: a private network address is allowed; loopback (localhost),
// link-local, cloud-metadata, shared, documentation and other reserved
// addresses are not. A host name is resolved once, every answer checked, and
// an already checked address dialled, so the name cannot resolve somewhere
// else at dial time. An address the controller host holds on its own LAN
// interface is a private address like any other and is allowed: a service
// on the same machine, reached by that address, is a supported setup.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
)

var deniedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// deprecatedOrReservedV6 are IPv6 ranges no service is reached at, as the
// ntfy guard (internal/alerts) refuses them: the deprecated IPv4-compatible
// and IPv4-translated forms (which carry any IPv4 address, loopback
// included), deprecated site-local space, the retired 6bone range and the
// newer documentation range.
var deprecatedOrReservedV6 = []netip.Prefix{
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("3ffe::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var (
	globalUnicastV6 = netip.MustParsePrefix("2000::/3")
	uniqueLocalV6   = netip.MustParsePrefix("fc00::/7")
)

// Allowed reports whether a service may be reached at ip. An IPv6 address
// must be global unicast (2000::/3) or unique local (fc00::/7); the rest of
// the space is reserved.
func Allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if ip.Is6() && !globalUnicastV6.Contains(ip) && !uniqueLocalV6.Contains(ip) {
		return false
	}
	for _, prefix := range deniedNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	for _, prefix := range deprecatedOrReservedV6 {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true // Explicitly configured RFC1918 and IPv6 ULA services are supported.
}

// ValidHostname reports whether host is a lower-case ASCII DNS name. An
// internationalised name is entered in its xn-- form, so what is saved,
// disclosed and resolved is one spelling.
func ValidHostname(host string) bool {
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

// Lookup resolves a host name, as net.Resolver.LookupIPAddr does.
type Lookup func(context.Context, string) ([]net.IPAddr, error)

// DialFunc connects to an address, as net.Dialer.DialContext does.
type DialFunc func(context.Context, string, string) (net.Conn, error)

// Dial connects to address (host:port) only if every address its host
// resolves to is Allowed, and then dials one of those addresses, never the
// name. A TLS client keeps the original host name for SNI and verification.
func Dial(ctx context.Context, address string, lookup Lookup, dial DialFunc) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("invalid service destination")
	}
	addresses, err := lookup(ctx, host)
	if err != nil || len(addresses) == 0 || len(addresses) > 64 {
		return nil, errors.New("service destination could not be resolved")
	}
	validated := make([]netip.Addr, 0, len(addresses))
	for _, resolved := range addresses {
		ip, ok := netip.AddrFromSlice(resolved.IP)
		if !ok || resolved.Zone != "" || !Allowed(ip) {
			return nil, errors.New("service destination resolves to a restricted address")
		}
		validated = append(validated, ip.Unmap())
	}
	for _, ip := range validated {
		conn, err := dial(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("service destination could not be reached")
}
