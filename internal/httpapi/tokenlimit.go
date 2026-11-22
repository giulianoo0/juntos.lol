package httpapi

import (
	"sync"
	"time"
)

// tokenLimiter is a token bucket per key: burst at once, then rate a second.
// A call may cost more than one token, so a limit can count objects rather
// than requests.
type tokenLimiter struct {
	rate  float64
	burst float64

	mu      sync.Mutex
	buckets map[string]*tokenBucket
	swept   time.Time
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newTokenLimiter(rate, burst float64) *tokenLimiter {
	return &tokenLimiter{rate: rate, burst: burst, buckets: make(map[string]*tokenBucket)}
}

func (l *tokenLimiter) allow(key string, cost float64) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	// A bucket that had time to fill again says nothing a new one would not.
	full := time.Duration(l.burst / l.rate * float64(time.Second))
	if now.Sub(l.swept) > max(full, time.Minute) {
		for k, b := range l.buckets {
			if now.Sub(b.last) > full {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b := l.buckets[key]
	if b == nil {
		b = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < cost {
		return false
	}
	b.tokens -= cost
	return true
}
