package worker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// BasePolicy decides which addresses a worker may name as its public base
// and which ones the relay may dial for it. A worker is only as trusted as
// its key: whatever base it names, the server and every browser go there.
type BasePolicy struct {
	// AllowPrivate admits http and private, loopback or bare hostnames:
	// local stacks and tests.
	AllowPrivate bool
	// Allow are non-public ranges that are fine anyway (a tailnet).
	Allow []netip.Prefix
}

var ErrBaseRefused = errors.New("public_base_refused")

// CheckBase validates a base as written: https, a public-looking host, no
// path or credentials. DNS is not consulted here; Dial checks what a name
// resolves to every time it is used.
func (p BasePolicy) CheckBase(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ErrBaseRefused
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !p.AllowPrivate {
			return ErrBaseRefused
		}
	default:
		return ErrBaseRefused
	}
	host := u.Hostname()
	if host == "" {
		return ErrBaseRefused
	}
	if p.AllowPrivate {
		return nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !p.permits(ip) {
			return ErrBaseRefused
		}
		return nil
	}
	if err := CheckPublicHostname(host); err != nil {
		return ErrBaseRefused
	}
	return nil
}

func (p BasePolicy) permits(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, prefix := range p.Allow {
		if prefix.Contains(ip) {
			return true
		}
	}
	return PublicAddr(ip)
}

// Dial connects to addr only when every address its host resolves to is
// allowed, and then to one of exactly those addresses, so a name cannot
// flip to an internal one between the check and the connection.
func (p BasePolicy) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s: no address", host)
	}
	if !p.AllowPrivate {
		for _, ip := range ips {
			if !p.permits(ip) {
				return nil, fmt.Errorf("%s resolves to %s: %w", host, ip, ErrBaseRefused)
			}
		}
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	var last error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

var nonPublicRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// PublicAddr is whether an address is reachable on the public internet and
// is none of the private, loopback, link-local, shared (CGNAT),
// documentation, translation or reserved ranges.
func PublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range nonPublicRanges {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

var internalSuffixes = []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".intranet", ".corp"}

// CheckPublicHostname refuses a name that can only mean something inside a
// network: single labels (compose services), localhost and the internal
// suffixes, and anything made only of digits, hex and dots, which some
// parsers read as an IPv4 address (127.1, 2130706433, 0x7f.1).
func CheckPublicHostname(host string) error {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || len(host) > 253 {
		return errors.New("empty or long host")
	}
	if strings.HasPrefix(host, "[") || strings.Contains(host, ":") {
		return errors.New("bracketed host")
	}
	if !strings.Contains(host, ".") {
		return errors.New("single-label host")
	}
	if host == "localhost" {
		return errors.New("localhost")
	}
	for _, suffix := range internalSuffixes {
		if strings.HasSuffix(host, suffix) {
			return errors.New("internal suffix")
		}
	}
	if numericLooking(host) {
		return errors.New("numeric host")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return errors.New("bad label")
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
				return errors.New("bad character")
			}
		}
	}
	return nil
}

// numericLooking is a host whose last label is all digits, or which is made
// only of hex digits, x and dots: WHATWG URL parsing turns either into an
// IPv4 address, canonical or not.
func numericLooking(host string) bool {
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	if strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "" {
		return true
	}
	return false
}
