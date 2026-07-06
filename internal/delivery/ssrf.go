// Package delivery is the worker's send stage: it takes a claimed delivery,
// performs the outgoing HTTP POST behind an SSRF guard, decides success vs
// retry vs exhaustion, and persists the outcome. It depends only on the domain
// DeliveryProcessorStore port and an injected IP policy, never on the store
// concretes, so it is testable with a real HTTP stub and a permissive policy.
package delivery

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// IPPolicy decides whether a connection to a resolved destination IP is allowed.
// It returns nil to allow the dial, or an error to refuse it. Making the policy
// injectable is what lets the production worker block private ranges while a test
// points at a stub on 127.0.0.1 with AllowAll.
type IPPolicy func(addr netip.Addr) error

// ErrBlockedIP is the sentinel a blocking policy wraps when it refuses a dial. It
// lets callers/tests assert the SSRF guard fired via errors.Is.
var ErrBlockedIP = errors.New("blocked destination ip")

// errRedirectBlocked is returned by the client's CheckRedirect so a 3xx to an
// internal URL cannot smuggle the request past the dial-time guard.
var errRedirectBlocked = errors.New("redirects are not followed")

// blockedPrefixes is a denylist of ranges netip's classifiers do NOT cover but
// which a webhook target must never reach. The standout is CGNAT 100.64.0.0/10
// (RFC6598): it is where EKS pod IPs and the Alibaba/Oracle metadata endpoint
// 100.100.100.200 live, and netip.IsPrivate() misses it. The rest are cheap
// defense-in-depth (test/benchmark/reserved ranges and IPv6 embeddings that can
// smuggle an internal v4 address into a v6 literal).
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),      // CGNAT / shared address space (RFC6598)
	netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments (RFC6890)
	netip.MustParsePrefix("192.0.2.0/24"),       // TEST-NET-1
	netip.MustParsePrefix("198.51.100.0/24"),    // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),     // TEST-NET-3
	netip.MustParsePrefix("198.18.0.0/15"),      // benchmarking (RFC2544)
	netip.MustParsePrefix("240.0.0.0/4"),        // Class E / reserved (covers 255.255.255.255)
	netip.MustParsePrefix("255.255.255.255/32"), // limited broadcast (explicit)
	netip.MustParsePrefix("fec0::/10"),          // deprecated IPv6 site-local
	netip.MustParsePrefix("64:ff9b::/96"),       // NAT64 (RFC6052) -- embeds a v4 address
	netip.MustParsePrefix("2002::/16"),          // 6to4 -- embeds a v4 address (e.g. 2002:7f00:1:: = 127.0.0.1)
	netip.MustParsePrefix("::/96"),              // IPv4-compatible IPv6 (deprecated) -- embeds a v4 address
	netip.MustParsePrefix("::ffff:0:0/96"),      // IPv4-mapped IPv6 (belt-and-suspenders alongside Unmap)
}

// BlockPrivate is the production IP policy. It refuses connections to any address
// a webhook target must never reach: loopback (127.0.0.0/8, ::1), link-local
// including the cloud metadata endpoint 169.254.169.254 (169.254.0.0/16, fe80::/10),
// private (10/8, 172.16/12, 192.168/16), unique-local (fc00::/7), the unspecified
// address (0.0.0.0, ::), multicast, plus everything in blockedPrefixes (CGNAT,
// test/reserved ranges, and IPv6 v4-embedding ranges). netip's classifiers cover
// the first group; the prefix denylist covers the rest.
func BlockPrivate(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid address", ErrBlockedIP)
	}
	// Check embedding prefixes against the original form too, so a v6 literal that
	// embeds an internal v4 address (NAT64/6to4/v4-compatible/v4-mapped) is caught
	// before Unmap collapses only the v4-mapped case.
	orig := addr
	// Judge a v4-mapped v6 address (::ffff:127.0.0.1) by its v4 rules.
	addr = addr.Unmap()
	switch {
	case addr.IsLoopback():
		return fmt.Errorf("%w: loopback %s", ErrBlockedIP, addr)
	case addr.IsLinkLocalUnicast(), addr.IsLinkLocalMulticast():
		return fmt.Errorf("%w: link-local %s", ErrBlockedIP, addr)
	case addr.IsPrivate():
		// IsPrivate covers RFC1918 v4 and RFC4193 unique-local (fc00::/7) v6.
		return fmt.Errorf("%w: private %s", ErrBlockedIP, addr)
	case addr.IsUnspecified():
		return fmt.Errorf("%w: unspecified %s", ErrBlockedIP, addr)
	case addr.IsMulticast():
		return fmt.Errorf("%w: multicast %s", ErrBlockedIP, addr)
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) || p.Contains(orig) {
			return fmt.Errorf("%w: reserved/denied range %s (%s)", ErrBlockedIP, addr, p)
		}
	}
	return nil
}

// AllowAll permits every address. It exists for tests whose stub listens on
// loopback; it must never be selected in production.
func AllowAll(netip.Addr) error { return nil }

// newGuardedClient builds an http.Client that enforces policy on the actual
// post-resolution IP at dial time (via net.Dialer.Control), which is what
// defeats DNS rebinding: a hostname that passes a pre-flight string check but
// resolves to 127.0.0.1 at connect time is still blocked here. It also refuses
// redirects and bounds every request by timeout.
func newGuardedClient(timeout time.Duration, policy IPPolicy) *http.Client {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		// Control runs for every connection attempt, once the host has been
		// resolved, with address as an "ip:port" literal.
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("ssrf guard: parse dial address %q: %w", address, err)
			}
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return fmt.Errorf("ssrf guard: parse dial ip %q: %w", host, err)
			}
			if err := policy(addr); err != nil {
				return fmt.Errorf("ssrf guard: %w", err)
			}
			return nil
		},
	}
	transport := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectBlocked
		},
	}
}
