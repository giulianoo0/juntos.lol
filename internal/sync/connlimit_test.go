package sync

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/config"
	"github.com/giulianoo0/ss/internal/room"
)

func shrink[T any](t *testing.T, target *T, value T) {
	t.Helper()
	previous := *target
	*target = value
	t.Cleanup(func() { *target = previous })
}

func limitedHub(t *testing.T) (*Hub, *room.Store, *httptest.Server) {
	t.Helper()
	hub, store, server := newHubTestServer(t, config.Config{})
	hub.SetClientIP(func(r *http.Request) string { return r.Header.Get("X-Test-Ip") })
	return hub, store, server
}

func dialRoomFrom(t *testing.T, server *httptest.Server, roomID, ip string) *websocket.Conn {
	t.Helper()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	target.Scheme = "ws"
	target.Path = "/ws/rooms/" + roomID
	conn, response, err := websocket.DefaultDialer.Dial(target.String(), http.Header{"X-Test-Ip": {ip}})
	if response != nil {
		defer response.Body.Close()
	}
	require.NoError(t, err, "o excesso é recusado depois do upgrade, nunca com 403")
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestOneAddressHoldsOnlySoManySocketsInARoom(t *testing.T) {
	shrink(t, &maxSocketsPerIPRoom, 2)
	_, _, server := limitedHub(t)
	first := dialRoomFrom(t, server, "r1", "203.0.113.5")
	helloHubClient(t, first, "a", 1)
	second := dialRoomFrom(t, server, "r1", "203.0.113.5")
	helloHubClient(t, second, "b", 2)

	refused := dialRoomFrom(t, server, "r1", "203.0.113.5")
	require.Equal(t, "too_many_connections", readHubEvent(t, refused).ErrCode)

	other := dialRoomFrom(t, server, "r1", "198.51.100.9")
	helloHubClient(t, other, "c", 3)

	require.NoError(t, first.Close())
	require.Eventually(t, func() bool {
		again := dialRoomFrom(t, server, "r1", "203.0.113.5")
		require.NoError(t, again.WriteJSON(Inbound{Type: "hello", Nickname: "d"}))
		return readHubEvent(t, again).Type == "welcome"
	}, 2*time.Second, 50*time.Millisecond, "a socket that closed gives its slot back")
}

func TestOneIPv6LineCountsAsOneAddress(t *testing.T) {
	shrink(t, &maxSocketsPerIP, 1)
	_, _, server := limitedHub(t)
	first := dialRoomFrom(t, server, "r1", "2001:db8:1:2::1")
	helloHubClient(t, first, "a", 1)
	refused := dialRoomFrom(t, server, "r1", "2001:db8:1:2::ffff")
	require.Equal(t, "too_many_connections", readHubEvent(t, refused).ErrCode)
}

func TestReconnectingInALoopIsSlowedDown(t *testing.T) {
	shrink(t, &maxJoinsPerIPRoom, 3)
	_, _, server := limitedHub(t)
	for range 3 {
		conn := dialRoomFrom(t, server, "r1", "203.0.113.5")
		helloHubClient(t, conn, "a", 1)
		require.NoError(t, conn.Close())
	}
	refused := dialRoomFrom(t, server, "r1", "203.0.113.5")
	require.Equal(t, "too_many_connections", readHubEvent(t, refused).ErrCode)
}

func approvalRoom(t *testing.T, store *room.Store, id string) {
	t.Helper()
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: id, Status: "ready", ControllerID: "m1", OwnerToken: joinOwnerToken,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	require.NoError(t, store.SetAccess(t.Context(), id, room.Access{Mode: room.JoinApproval}))
}

func knockFrom(t *testing.T, server *httptest.Server, roomID, ip string) Outbound {
	t.Helper()
	conn := dialRoomFrom(t, server, roomID, ip)
	require.NoError(t, conn.WriteJSON(Inbound{Type: "hello", Nickname: "guest"}))
	return readHubEvent(t, conn)
}

func TestALobbyHoldsOnlySoManyKnocks(t *testing.T) {
	shrink(t, &maxKnocksPerRoom, 2)
	_, store, server := limitedHub(t)
	approvalRoom(t, store, "r2")
	require.Equal(t, "lobby", knockFrom(t, server, "r2", "203.0.113.1").Type)
	require.Equal(t, "lobby", knockFrom(t, server, "r2", "203.0.113.2").Type)
	require.Equal(t, "lobby_full", knockFrom(t, server, "r2", "203.0.113.3").ErrCode)
}

func TestOneAddressKnocksOnOnlySoManyDoors(t *testing.T) {
	shrink(t, &maxKnocksPerIP, 2)
	_, store, server := limitedHub(t)
	for _, id := range []string{"r2", "r3", "r4"} {
		approvalRoom(t, store, id)
	}
	require.Equal(t, "lobby", knockFrom(t, server, "r2", "203.0.113.1").Type)
	require.Equal(t, "lobby", knockFrom(t, server, "r3", "203.0.113.1").Type)
	require.Equal(t, "lobby_full", knockFrom(t, server, "r4", "203.0.113.1").ErrCode)
	require.Equal(t, "lobby", knockFrom(t, server, "r4", "203.0.113.2").Type)
}
