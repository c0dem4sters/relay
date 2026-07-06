package delivery

import (
	"errors"
	"net/netip"
	"testing"
)

func TestBlockPrivateRejectsDangerousRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1",        // loopback v4
		"127.10.20.30",     // loopback v4 (whole /8)
		"::1",              // loopback v6
		"169.254.169.254",  // cloud metadata (link-local)
		"169.254.0.1",      // link-local v4
		"fe80::1",          // link-local v6
		"10.0.0.1",         // private v4
		"172.16.5.9",       // private v4
		"192.168.1.1",      // private v4
		"fc00::1",          // unique-local v6
		"fd12:3456::1",     // unique-local v6
		"0.0.0.0",          // unspecified v4
		"::",               // unspecified v6
		"224.0.0.1",        // multicast v4
		"::ffff:127.0.0.1", // v4-mapped loopback (must be judged by v4 rules)
		// Ranges netip's classifiers miss -- covered by the prefix denylist:
		"100.64.0.1",             // CGNAT / shared address space (RFC6598)
		"100.100.100.200",        // Alibaba/Oracle cloud metadata (inside CGNAT)
		"192.0.0.1",              // IETF protocol assignments
		"192.0.2.1",              // TEST-NET-1
		"198.51.100.1",           // TEST-NET-2
		"203.0.113.1",            // TEST-NET-3
		"198.18.0.1",             // benchmarking
		"240.0.0.1",              // Class E / reserved
		"255.255.255.255",        // limited broadcast
		"fec0::1",                // deprecated IPv6 site-local
		"64:ff9b::7f00:1",        // NAT64-embedded 127.0.0.1
		"2002:7f00:1::1",         // 6to4-embedded 127.0.0.1
		"::ffff:169.254.169.254", // v4-mapped cloud metadata
	}
	for _, s := range blocked {
		addr := netip.MustParseAddr(s)
		if err := BlockPrivate(addr); err == nil {
			t.Errorf("BlockPrivate(%s) = nil, want blocked", s)
		} else if !errors.Is(err, ErrBlockedIP) {
			t.Errorf("BlockPrivate(%s) error = %v, want to wrap ErrBlockedIP", s, err)
		}
	}
}

func TestBlockPrivateAllowsPublic(t *testing.T) {
	allowed := []string{
		"8.8.8.8",
		"1.1.1.1",
		"93.184.216.34",        // example.com
		"2001:4860:4860::8888", // public v6 (Google DNS)
	}
	for _, s := range allowed {
		addr := netip.MustParseAddr(s)
		if err := BlockPrivate(addr); err != nil {
			t.Errorf("BlockPrivate(%s) = %v, want allowed", s, err)
		}
	}
}

func TestBlockPrivateRejectsInvalidAddr(t *testing.T) {
	if err := BlockPrivate(netip.Addr{}); err == nil {
		t.Error("BlockPrivate(zero addr) = nil, want blocked")
	}
}

func TestAllowAllPermitsEverything(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "8.8.8.8"} {
		if err := AllowAll(netip.MustParseAddr(s)); err != nil {
			t.Errorf("AllowAll(%s) = %v, want nil", s, err)
		}
	}
}
