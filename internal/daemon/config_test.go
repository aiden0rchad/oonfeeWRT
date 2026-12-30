package daemon

import (
	"net/netip"
	"testing"
)

// Every address in a trusted prefix can claim HTTPS for plain HTTP, so a
// prefix broader than /16 (IPv4) or /64 (IPv6) is refused, and a mapped IPv4
// prefix is read as the IPv4 prefix it is compared against.
func TestParseTrustedProxiesBoundsPrefixes(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want string
	}{
		{"172.18.0.2", "172.18.0.2/32"},
		{"10.20.0.0/16", "10.20.0.0/16"},
		{"fd00:1:2:3::/64", "fd00:1:2:3::/64"},
		{"::ffff:192.0.2.0/120", "192.0.2.0/24"},
		{"::ffff:192.0.2.9", "192.0.2.9/32"},
	} {
		got, err := ParseTrustedProxies(c.raw)
		if err != nil || len(got) != 1 || got[0] != netip.MustParsePrefix(c.want) {
			t.Errorf("%s: got %v, %v; want %s", c.raw, got, err, c.want)
		}
	}
	for _, raw := range []string{
		"0.0.0.0/0", "10.0.0.0/15", "::/0", "fd00::/63", "::ffff:0.0.0.0/96",
		"172.18.0.2, 0.0.0.0/0",
	} {
		if got, err := ParseTrustedProxies(raw); err == nil {
			t.Errorf("%s: accepted as %v", raw, got)
		}
	}
}
