// Package clientip groups addresses by the block one subscriber usually
// holds, so a limit per address is not dodged by walking a prefix.
package clientip

import "net/netip"

// Prefix is the block of v4Bits (IPv4) or v6Bits (IPv6) around ip, as text,
// or "" when ip is not an address.
func Prefix(ip string, v4Bits, v6Bits int) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	bits := v6Bits
	if addr.Is4() {
		bits = v4Bits
	}
	prefix, err := addr.WithZone("").Prefix(bits)
	if err != nil {
		return ""
	}
	return prefix.String()
}

// Subscriber is the key a per-client limit counts under: the address itself
// for IPv4, its /64 for IPv6, where one line gets a whole /64 to spend.
func Subscriber(ip string) string {
	return Prefix(ip, 32, 64)
}
