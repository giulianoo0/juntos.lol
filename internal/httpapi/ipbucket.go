package httpapi

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/giulianoo0/ss/internal/worker"
)

// ipBucket is the key a per-address limit counts on: the IPv4 address, or
// the /64 an IPv6 one sits in, since anyone holding one address of a /64
// holds them all.
func ipBucket(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return addr.String()
	}
	return prefix.String()
}

// workerLinkAttemptsPerMinute bounds how often one address may try the
// worker link; a worker's own reconnects back off from a second to a minute.
const workerLinkAttemptsPerMinute = 20

// workerLinkGate counts link attempts per address and hands the address to
// the hub, which caps the links still waiting for their hello.
func workerLinkGate(behindEdge bool) gin.HandlerFunc {
	attempts := newWindowLimiter(workerLinkAttemptsPerMinute, time.Minute)
	return func(c *gin.Context) {
		ip := ipBucket(requestIP(c.Request, behindEdge))
		if !attempts.allow(ip) {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too_many_attempts"})
			return
		}
		c.Set(worker.ClientIPKey, ip)
		c.Next()
	}
}
