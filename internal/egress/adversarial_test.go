package egress

import (
	"net/netip"
	"testing"
)

// Spellings of internal addresses that a hostile agent (or a hostile DNS
// answer) could use to reach the host, the LAN or cloud metadata through an
// allow-listed name.
func TestInternalAddressesInEveryDisguiseAreBlocked(t *testing.T) {
	for _, s := range []string{
		"::ffff:169.254.169.254", // IPv4-mapped metadata
		"::ffff:192.168.0.1",     // IPv4-mapped LAN
		"::127.0.0.1",            // IPv4-compatible (deprecated) loopback
		"64:ff9b::7f00:1",        // NAT64 form of 127.0.0.1
		"64:ff9b::a9fe:a9fe",     // NAT64 form of 169.254.169.254
		"2002:7f00:1::",          // 6to4 wrapping 127.0.0.1
		"2002:a9fe:a9fe::",       // 6to4 wrapping the metadata address
		"fd00:ec2::254",          // AWS IPv6 metadata
		"0.1.2.3",                // "this network"
		"255.255.255.255",        // broadcast
		"192.0.0.1",              // IETF protocol assignments
		"198.18.0.1",             // benchmarking range, used by some LANs
		"100.100.100.200",        // Alibaba metadata (CGNAT range)
		"fe80::1%eth0",           // zoned link-local
		"ff02::1",                // multicast
		"::",                     // unspecified
		"fec0::1",                // deprecated site-local
	} {
		a, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("test bug: %s: %v", s, err)
		}
		if !IsBlocked(a) {
			t.Errorf("%s must be blocked", s)
		}
	}
}
