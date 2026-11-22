package worker

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func t0ctx() context.Context { return context.Background() }

type fakeWorker struct {
	conn *websocket.Conn
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func dialWorker(t *testing.T, url string) *fakeWorker {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return &fakeWorker{conn: conn, pub: pub, priv: priv}
}

func (w *fakeWorker) hello(workerID, token string) map[string]any {
	pubB64 := base64.RawURLEncoding.EncodeToString(w.pub)
	ts := time.Now().Unix()
	sig := ed25519.Sign(w.priv, []byte(fmt.Sprintf("hello|%s|%s|https://w.test|%d", workerID, pubB64, ts)))
	msg := map[string]any{"type": "hello", "workerId": workerID, "pubkey": pubB64, "version": "test", "publicBase": "https://w.test", "ts": ts, "sig": base64.RawURLEncoding.EncodeToString(sig)}
	if token != "" {
		msg["enrollmentToken"] = token
	}
	return msg
}

func (w *fakeWorker) read(t *testing.T) map[string]any {
	t.Helper()
	_ = w.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var msg map[string]any
	require.NoError(t, w.conn.ReadJSON(&msg))
	return msg
}

func newHubServer(t *testing.T, secret string) (*Hub, *Registry, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	registry := newRegistry(t)
	signer, err := LoadOrCreateSigner("")
	require.NoError(t, err)
	hub := NewHub(registry, signer, secret)
	r := gin.New()
	r.GET("/ws/worker-link", hub.HandleLink)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return hub, registry, "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/worker-link"
}

func TestEnrollHeartbeatDispatch(t *testing.T) {
	hub, registry, url := newHubServer(t, "s3cret")
	w := dialWorker(t, url)
	require.NoError(t, w.conn.WriteJSON(w.hello("", "s3cret")))
	welcome := w.read(t)
	require.Equal(t, "welcome", welcome["type"])
	workerID := welcome["workerId"].(string)
	require.True(t, strings.HasPrefix(workerID, "w_"))
	require.Equal(t, hub.signer.PublicKeyB64(), welcome["serverPubkey"])

	require.NoError(t, w.conn.WriteJSON(map[string]any{"type": "heartbeat", "ready": true, "maxLeases": 4, "publicBase": "https://w.test"}))
	require.Equal(t, "ack", w.read(t)["type"])
	require.Eventually(t, func() bool {
		got, ok := registry.Get(workerID)
		return ok && got.Heartbeat.Ready
	}, 2*time.Second, 10*time.Millisecond)

	done := make(chan Result, 1)
	go func() {
		res, err := hub.Dispatch(t0ctx(), Job{Kind: "lease", JobID: "j1", WorkerID: workerID, Infohash: strings.Repeat("a", 40), LeaseID: "l1"}, 5*time.Second)
		require.NoError(t, err)
		done <- res
	}()
	frame := w.read(t)
	require.Equal(t, "job", frame["type"])
	payload, err := base64.RawURLEncoding.DecodeString(frame["payload"].(string))
	require.NoError(t, err)
	sig, err := base64.RawURLEncoding.DecodeString(frame["sig"].(string))
	require.NoError(t, err)
	serverPub, _ := base64.RawURLEncoding.DecodeString(hub.signer.PublicKeyB64())
	require.True(t, ed25519.Verify(ed25519.PublicKey(serverPub), payload, sig))
	var job Job
	require.NoError(t, json.Unmarshal(payload, &job))
	require.Equal(t, workerID, job.WorkerID)
	require.NoError(t, w.conn.WriteJSON(map[string]any{"type": "result", "jobId": "j1", "kind": "lease", "ok": true, "name": "Show", "files": []map[string]any{{"index": 0, "name": "e1.mkv", "path": "Show/e1.mkv", "size": 100}}}))
	select {
	case res := <-done:
		require.True(t, res.OK)
		require.Equal(t, "Show", res.Name)
		require.Len(t, res.Files, 1)
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}

	w.conn.Close()
	again := &fakeWorker{pub: w.pub, priv: w.priv}
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	defer conn.Close()
	again.conn = conn
	require.NoError(t, conn.WriteJSON(again.hello(workerID, "")))
	require.Equal(t, "welcome", again.read(t)["type"])
}

func TestHubRefusals(t *testing.T) {
	_, _, url := newHubServer(t, "s3cret")
	w := dialWorker(t, url)
	require.NoError(t, w.conn.WriteJSON(w.hello("", "wrong")))
	msg := w.read(t)
	require.Equal(t, "reject", msg["type"])
	require.Equal(t, "enrollment_refused", msg["error"])

	other := dialWorker(t, url)
	require.NoError(t, other.conn.WriteJSON(other.hello("w_unknown", "")))
	msg = other.read(t)
	require.Equal(t, "reject", msg["type"])
	require.Equal(t, "unknown_worker", msg["error"])

	forged := dialWorker(t, url)
	h := forged.hello("", "s3cret")
	h["sig"] = base64.RawURLEncoding.EncodeToString(make([]byte, 64))
	require.NoError(t, forged.conn.WriteJSON(h))
	require.Equal(t, "hello_signature", forged.read(t)["error"])
}

func TestHubDisabledWithoutSecret(t *testing.T) {
	hub, _, url := newHubServer(t, "")
	require.False(t, hub.Enabled())
	_, resp, err := websocket.DefaultDialer.Dial(url, nil)
	require.Error(t, err)
	require.Equal(t, 404, resp.StatusCode)
}

func enrolled(t *testing.T, url string) (*fakeWorker, string) {
	t.Helper()
	w := dialWorker(t, url)
	require.NoError(t, w.conn.WriteJSON(w.hello("", "s3cret")))
	welcome := w.read(t)
	require.Equal(t, "welcome", welcome["type"])
	return w, welcome["workerId"].(string)
}

// A heartbeat callback that waits on a dispatch to the same worker (a room
// lock held across Hub.Dispatch) must not freeze the link that carries the
// dispatch's result.
func TestHeartbeatCallbackWaitingOnADispatchDoesNotFreezeTheLink(t *testing.T) {
	hub, _, url := newHubServer(t, "s3cret")
	w, workerID := enrolled(t, url)
	outcome := make(chan error, 1)
	var once sync.Once
	hub.OnHeartbeat(func(id string, _ Heartbeat) {
		once.Do(func() {
			res, err := hub.Dispatch(t0ctx(), Job{Kind: "select", JobID: "s1", WorkerID: id}, 3*time.Second)
			if err == nil && !res.OK {
				err = fmt.Errorf("refused")
			}
			outcome <- err
		})
	})
	require.NoError(t, w.conn.WriteJSON(map[string]any{"type": "heartbeat", "ready": true}))
	for {
		frame := w.read(t)
		if frame["type"] == "job" {
			break
		}
	}
	require.NoError(t, w.conn.WriteJSON(map[string]any{"type": "result", "jobId": "s1", "kind": "select", "ok": true}))
	select {
	case err := <-outcome:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch never heard its result")
	}
	_, ok := hub.registry.Get(workerID)
	require.True(t, ok)
}

func TestDispatchForgetsItsWaiterOnEveryExit(t *testing.T) {
	hub, registry, url := newHubServer(t, "s3cret")
	w, workerID := enrolled(t, url)
	go func() {
		for {
			_ = w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, _, err := w.conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t0ctx(), 50*time.Millisecond)
	defer cancel()
	_, err := hub.Dispatch(ctx, Job{Kind: "select", JobID: "c1", WorkerID: workerID}, time.Minute)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = hub.Dispatch(t0ctx(), Job{Kind: "select", JobID: "t1", WorkerID: workerID}, 50*time.Millisecond)
	require.Error(t, err)
	l := registry.Link(workerID)
	l.mu.Lock()
	defer l.mu.Unlock()
	require.Empty(t, l.pending)
}

func TestLinksWaitingForTheirHelloAreCapped(t *testing.T) {
	_, _, url := newHubServer(t, "s3cret")
	for i := 0; i < maxUnadmittedPerIP; i++ {
		dialWorker(t, url)
	}
	_, resp, err := websocket.DefaultDialer.Dial(url, nil)
	require.Error(t, err)
	require.Equal(t, 429, resp.StatusCode)
}

func TestAPageCannotOpenTheLink(t *testing.T) {
	_, _, url := newHubServer(t, "s3cret")
	_, resp, err := websocket.DefaultDialer.Dial(url, map[string][]string{"Origin": {"https://evil.example"}})
	require.Error(t, err)
	require.Equal(t, 403, resp.StatusCode)
}

func TestAHelloLargerThanAHelloIsCutOff(t *testing.T) {
	_, _, url := newHubServer(t, "s3cret")
	w := dialWorker(t, url)
	h := w.hello("", "s3cret")
	h["version"] = strings.Repeat("x", helloBytes)
	require.NoError(t, w.conn.WriteJSON(h))
	_ = w.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _, err := w.conn.ReadMessage()
	require.Error(t, err)
}

func TestAOneShotTokenEnrollsOnceAndTheSharedSecretCanBeTurnedOff(t *testing.T) {
	hub, registry, url := newHubServer(t, "s3cret")
	hub.NoSharedSecret = true
	token, hash := NewEnrollmentToken()
	require.NoError(t, registry.enrollments.AddToken(t0ctx(), hash, time.Now().Add(time.Hour)))

	first := dialWorker(t, url)
	require.NoError(t, first.conn.WriteJSON(first.hello("", token)))
	require.Equal(t, "welcome", first.read(t)["type"])

	again := dialWorker(t, url)
	require.NoError(t, again.conn.WriteJSON(again.hello("", token)))
	require.Equal(t, "enrollment_refused", again.read(t)["error"])

	shared := dialWorker(t, url)
	require.NoError(t, shared.conn.WriteJSON(shared.hello("", "s3cret")))
	require.Equal(t, "enrollment_refused", shared.read(t)["error"])
}

func (w *fakeWorker) hello2(workerID, token, nonce string, caps []string) map[string]any {
	msg := w.hello(workerID, token)
	pubB64 := msg["pubkey"].(string)
	ts := msg["ts"].(int64)
	message := fmt.Sprintf("hello2|%s|%s|https://w.test|%d|%s|%s", workerID, pubB64, ts, nonce, strings.Join(caps, ","))
	msg["nonce"], msg["caps"] = nonce, caps
	msg["sig2"] = base64.RawURLEncoding.EncodeToString(ed25519.Sign(w.priv, []byte(message)))
	return msg
}

// A worker that says hello with a nonce gets jobs under the domain prefix,
// cannot have that hello replayed, and cannot be stood in for by its older
// hellos, which carry none.
func TestHelloWithANonceCannotBeReplayedOrDowngraded(t *testing.T) {
	hub, _, url := newHubServer(t, "s3cret")
	w := dialWorker(t, url)
	require.NoError(t, w.conn.WriteJSON(w.hello2("", "s3cret", "n1", []string{CapSigDomain})))
	welcome := w.read(t)
	require.Equal(t, "welcome", welcome["type"])
	require.Equal(t, true, welcome["sigDomain"])
	workerID := welcome["workerId"].(string)

	go func() { _, _ = hub.Dispatch(t0ctx(), Job{Kind: "select", JobID: "s1", WorkerID: workerID}, time.Second) }()
	var frame map[string]any
	for frame = w.read(t); frame["type"] != "job"; frame = w.read(t) {
	}
	payload, _ := base64.RawURLEncoding.DecodeString(frame["payload"].(string))
	sig, _ := base64.RawURLEncoding.DecodeString(frame["sig"].(string))
	serverPub, _ := base64.RawURLEncoding.DecodeString(hub.signer.PublicKeyB64())
	require.True(t, ed25519.Verify(ed25519.PublicKey(serverPub), append([]byte(JobDomain), payload...), sig))

	replay := &fakeWorker{pub: w.pub, priv: w.priv}
	replay.conn, _, _ = websocket.DefaultDialer.Dial(url, nil)
	t.Cleanup(func() { replay.conn.Close() })
	first := replay.hello2(workerID, "", "n2", []string{CapSigDomain})
	require.NoError(t, replay.conn.WriteJSON(first))
	require.Equal(t, "welcome", replay.read(t)["type"])

	again := &fakeWorker{pub: w.pub, priv: w.priv}
	again.conn, _, _ = websocket.DefaultDialer.Dial(url, nil)
	t.Cleanup(func() { again.conn.Close() })
	require.NoError(t, again.conn.WriteJSON(first))
	require.Equal(t, "hello_replayed", again.read(t)["error"])

	legacy := &fakeWorker{pub: w.pub, priv: w.priv}
	legacy.conn, _, _ = websocket.DefaultDialer.Dial(url, nil)
	t.Cleanup(func() { legacy.conn.Close() })
	require.NoError(t, legacy.conn.WriteJSON(legacy.hello(workerID, "")))
	require.Equal(t, "hello_downgrade", legacy.read(t)["error"])
}

// An older worker's hello still gets it in, with bare signatures.
func TestALegacyHelloStillLinksWithoutDomains(t *testing.T) {
	_, _, url := newHubServer(t, "s3cret")
	w := dialWorker(t, url)
	require.NoError(t, w.conn.WriteJSON(w.hello("", "s3cret")))
	welcome := w.read(t)
	require.Equal(t, "welcome", welcome["type"])
	require.Equal(t, false, welcome["sigDomain"])
}
