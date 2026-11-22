package sync

import (
	stdsync "sync"
	"time"

	"github.com/giulianoo0/ss/internal/clientip"
)

// Bounds on what one subscriber holds open, the lobby included: a household
// with a few tabs and a TV never comes near them; a script that opens
// sockets by the hundred does. Variables so tests can shrink them.
var (
	maxSocketsPerIP     = 32
	maxSocketsPerIPRoom = 12
	maxJoinsPerIPRoom   = 30
	joinWindow          = time.Minute
)

// connLimits counts the sockets each subscriber holds open, in the whole hub
// and in each room, and how often it opened one into a room lately.
type connLimits struct {
	mu     stdsync.Mutex
	open   map[string]int
	inRoom map[string]int
	joins  map[string][]time.Time
	swept  time.Time
}

// acquire takes a socket slot for ip in roomID, or says why there is none.
// An address the hub cannot trust ("") is not counted. The release it
// returns gives the slot back; call it once the socket is done.
func (l *connLimits) acquire(ip, roomID string, now time.Time) (func(), string) {
	key := clientip.Subscriber(ip)
	if key == "" {
		return func() {}, ""
	}
	roomKey := roomID + "|" + key
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open == nil {
		l.open = make(map[string]int)
		l.inRoom = make(map[string]int)
		l.joins = make(map[string][]time.Time)
	}
	l.sweep(now)
	if l.open[key] >= maxSocketsPerIP || l.inRoom[roomKey] >= maxSocketsPerIPRoom {
		return nil, "too_many_connections"
	}
	recent := l.recentJoins(roomKey, now)
	if len(recent) >= maxJoinsPerIPRoom {
		l.joins[roomKey] = recent
		return nil, "too_many_connections"
	}
	l.joins[roomKey] = append(recent, now)
	l.open[key]++
	l.inRoom[roomKey]++
	var once stdsync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.open[key]--; l.open[key] <= 0 {
				delete(l.open, key)
			}
			if l.inRoom[roomKey]--; l.inRoom[roomKey] <= 0 {
				delete(l.inRoom, roomKey)
			}
		})
	}, ""
}

func (l *connLimits) recentJoins(roomKey string, now time.Time) []time.Time {
	cutoff := now.Add(-joinWindow)
	recent := l.joins[roomKey][:0]
	for _, at := range l.joins[roomKey] {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	return recent
}

func (l *connLimits) sweep(now time.Time) {
	if now.Sub(l.swept) < joinWindow {
		return
	}
	l.swept = now
	cutoff := now.Add(-joinWindow)
	for key, times := range l.joins {
		if len(times) == 0 || !times[len(times)-1].After(cutoff) {
			delete(l.joins, key)
		}
	}
}
