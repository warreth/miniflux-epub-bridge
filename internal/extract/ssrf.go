package extract

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// errBlockedAddress marks a dial refused because the target is not a
// public address. It is matched with errors.Is after http.Client wraps it.
var errBlockedAddress = errors.New("ssrf: blocked non-public address")

// dialPolicy controls outbound TCP dials for the fetcher. The zero value is
// the production policy: resolve, reject any non-public candidate IP, then
// connect to the validated IP. allowPrivate exists only for tests (see
// NewTestFetcher); nothing in config, flags, or the UI can set it.
type dialPolicy struct {
	allowPrivate bool
	lookupIP     func(ctx context.Context, host string) ([]net.IP, error)
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
}

func defaultDialPolicy(allowPrivate bool) *dialPolicy {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &dialPolicy{
		allowPrivate: allowPrivate,
		lookupIP: func(ctx context.Context, host string) ([]net.IP, error) {
			return net.DefaultResolver.LookupIP(ctx, "ip", host)
		},
		dial: d.DialContext,
	}
}

// dialContext implements http.Transport.DialContext. The transport passes
// the URL's host:port here; TLS is handled by the transport afterwards, so
// ServerName and certificate verification still use the URL hostname even
// though the TCP connection goes to the pinned IP.
func (p *dialPolicy) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.TrimSuffix(host, ".")
	if i := strings.IndexByte(host, '%'); i >= 0 { // strip IPv6 zone
		host = host[:i]
	}
	var candidates []net.IP
	if ip := net.ParseIP(host); ip != nil {
		candidates = []net.IP{ip}
	} else {
		lookup := p.lookupIP
		if lookup == nil {
			lookup = func(ctx context.Context, h string) ([]net.IP, error) {
				return net.DefaultResolver.LookupIP(ctx, "ip", h)
			}
		}
		resolved, err := lookup(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("lookup %s: %w", host, err)
		}
		candidates = resolved
	}
	candidates = filterCandidates(network, candidates)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("lookup %s: no addresses", host)
	}
	if !p.allowPrivate {
		for _, ip := range candidates {
			if isBlockedIP(ip) {
				return nil, fmt.Errorf("%w: %s", errBlockedAddress, ip.String())
			}
		}
	}
	targets := make([]string, len(candidates))
	for i, ip := range candidates {
		targets[i] = net.JoinHostPort(ip.String(), port)
	}
	dial := p.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	if len(targets) == 1 {
		return dial(ctx, network, targets[0])
	}
	// Race the validated candidates (like a dual-stack dialer); the first
	// success wins and the rest are cancelled/closed.
	type result struct {
		conn net.Conn
		err  error
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, len(targets))
	for _, target := range targets {
		go func(target string) {
			conn, err := dial(ctx, network, target)
			results <- result{conn, err}
		}(target)
	}
	var firstErr error
	for i := range targets {
		r := <-results
		if r.err == nil {
			cancel()
			for j := i + 1; j < len(targets); j++ {
				extra := <-results
				if extra.err == nil {
					extra.conn.Close()
				}
			}
			return r.conn, nil
		}
		if firstErr == nil {
			firstErr = r.err
		}
	}
	return nil, firstErr
}

func filterCandidates(network string, candidates []net.IP) []net.IP {
	out := candidates[:0:0]
	for _, ip := range candidates {
		if ip == nil {
			continue
		}
		if network == "tcp4" && ip.To4() == nil {
			continue
		}
		if network == "tcp6" && ip.To4() != nil {
			continue
		}
		out = append(out, ip)
	}
	return out
}

var blockedPrefixes = []netip.Prefix{
	// IPv4: "this" network, RFC1918, shared/CGNAT, loopback, link-local
	// (includes 169.254.169.254), IETF assignments, documentation,
	// benchmarking, multicast, and reserved space.
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6: unspecified, loopback, discard, Teredo, ORCHID, documentation,
	// benchmarking, unique-local (includes fd00:ec2::254), link-local,
	// and multicast.
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

var (
	// NAT64 embeds an IPv4 in the low 32 bits; check the embedded address.
	nat64Prefixes = []netip.Prefix{
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
	}
	sixToFourPrefix = netip.MustParsePrefix("2002::/16") // embeds IPv4 in bits 16-48
)

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true // fail closed on unparseable addresses
	}
	return isBlockedAddr(addr)
}

func isBlockedAddr(addr netip.Addr) bool {
	addr = addr.Unmap() // ::ffff:a.b.c.d is judged as a.b.c.d
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() ||
		addr.IsMulticast() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsPrivate() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	if addr.Is6() {
		b := addr.As16()
		for _, p := range nat64Prefixes {
			if p.Contains(addr) {
				if isBlockedAddr(netip.AddrFrom4(*(*[4]byte)(b[12:16]))) {
					return true
				}
			}
		}
		if sixToFourPrefix.Contains(addr) {
			if isBlockedAddr(netip.AddrFrom4(*(*[4]byte)(b[2:6]))) {
				return true
			}
		}
	}
	return false
}
