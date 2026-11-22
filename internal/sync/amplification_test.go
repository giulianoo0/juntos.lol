package sync

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/config"
)

func TestReadyReportsWakeTheRoomAtMostEveryQuarterSecond(t *testing.T) {
	hub, _, server := newHubTestServer(t, config.Config{})
	hub.gateTimeout = time.Minute
	host := dialHubWS(t, server)
	helloHubClient(t, host, "host", 1)
	guest := dialHubWS(t, server)
	helloHubClient(t, guest, "guest", 2)
	require.Equal(t, "members", readHubEvent(t, host).Type)
	require.NoError(t, host.WriteJSON(Inbound{Type: "play", PositionMs: 30_000, Rate: 1}))
	require.Equal(t, "state", readHubEvent(t, host).Type)
	require.Equal(t, "waiting", readHubEvent(t, host).Type)

	for buffer := int64(100); buffer <= 400; buffer += 100 {
		require.NoError(t, guest.WriteJSON(Inbound{Type: "ready", PositionMs: 30_000, BufferAheadMs: buffer}))
	}

	var waits []Outbound
	for {
		require.NoError(t, host.SetReadDeadline(time.Now().Add(600*time.Millisecond)))
		var event Outbound
		if err := host.ReadJSON(&event); err != nil {
			break
		}
		if event.Type == "waiting" {
			waits = append(waits, event)
		}
	}
	require.NotEmpty(t, waits)
	require.LessOrEqual(t, len(waits), 2, "quatro relatórios não viram quatro broadcasts")
	last := waits[len(waits)-1]
	for _, member := range last.Readiness {
		if member.MemberID == "m2" {
			require.Equal(t, int64(400), member.BufferAheadMs, "o último estado sai")
		}
	}
}

func TestAFloodOfReadyReportsIsDroppedQuietly(t *testing.T) {
	limiter := newRateLimiter(clientMessageRules, defaultMessageRule)
	now := time.Now()
	allowed := 0
	for range 50 {
		if limiter.allow("ready", now).ok {
			allowed++
		}
	}
	require.Equal(t, clientMessageRules["ready"].burst, allowed)
	require.True(t, quietRefusals["ready"])
}

func TestASlowClientIsClosedInsteadOfMissingMessages(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		require.NoError(t, err)
		accepted <- conn
	}))
	t.Cleanup(server.Close)
	remote, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	_ = response.Body.Close()
	t.Cleanup(func() { _ = remote.Close() })

	slow := &client{id: "m2", conn: <-accepted, send: make(chan Outbound, 1)}
	r := &roomConn{id: "r1"}
	r.send(slow, Outbound{Type: "state"})
	r.send(slow, Outbound{Type: "state"})

	require.True(t, slow.lagging.Load())
	require.NoError(t, remote.SetReadDeadline(time.Now().Add(time.Second)))
	_, _, err = remote.ReadMessage()
	require.Error(t, err, "o socket do cliente lento fecha e ele reconecta para retomar o assento")
}
