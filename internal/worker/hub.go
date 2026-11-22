package worker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// The control plane's server end. Workers dial in over WSS; the first frame
// is a hello that either enrolls (a one-shot token, or the fleet's shared
// secret while that is allowed) or proves the worker's key.
// From then on the link carries heartbeats up and signed jobs down.

const (
	helloTimeout  = 10 * time.Second
	helloBytes    = 8 << 10
	writeTimeout  = 10 * time.Second
	readTimeout   = 45 * time.Second
	helloSkew     = 2 * time.Minute
	resultTimeout = 120 * time.Second
	maxFrameBytes = 4 << 20
	// Links not admitted yet: per address and in all. Each one is a socket
	// held open on nothing but a promise to say hello.
	maxUnadmittedPerIP = 4
	maxUnadmitted      = 64
)

// ClientIPKey is where the route in front of HandleLink leaves the caller's
// address; without it the socket's peer is used.
const ClientIPKey = "ss.clientIP"

type hello struct {
	Type            string `json:"type"`
	WorkerID        string `json:"workerId"`
	PubKey          string `json:"pubkey"`
	Version         string `json:"version"`
	PublicBase      string `json:"publicBase"`
	TS              int64  `json:"ts"`
	Sig             string `json:"sig"`
	EnrollmentToken string `json:"enrollmentToken"`
	// A newer worker adds a nonce, what it can do, and a second signature
	// over both; the first one stays for servers that do not know them.
	Nonce string   `json:"nonce"`
	Caps  []string `json:"caps"`
	Sig2  string   `json:"sig2"`
}

// CapSigDomain is a worker that verifies jobs and tickets under their
// domain prefixes.
const CapSigDomain = "sigdomain"

// admission is who a hello turned out to be and what it can take.
type admission struct {
	workerID string
	domain   bool
}

type Result struct {
	Type          string          `json:"type"`
	JobID         string          `json:"jobId"`
	Kind          string          `json:"kind"`
	OK            bool            `json:"ok"`
	Error         string          `json:"error"`
	Detail        string          `json:"detail"`
	Infohash      string          `json:"infohash"`
	Name          string          `json:"name"`
	Files         []FileEntry     `json:"files"`
	SelectedBytes int64           `json:"selectedBytes"`
	Summary       json.RawMessage `json:"summary,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

// link is one connected worker.
type link struct {
	workerID string
	// domain: jobs to this worker are signed under JobDomain.
	domain  bool
	conn    *websocket.Conn
	send    chan []byte
	pending map[string]chan Result
	mu      sync.Mutex
	closed  chan struct{}
	once    sync.Once
}

// Hub accepts worker links and routes jobs to them.
type Hub struct {
	// Bases is what a worker may name as its public base.
	Bases BasePolicy
	// NoSharedSecret turns the shared secret away as an enrollment token,
	// leaving only one-shot tokens; enrolled workers are not affected.
	NoSharedSecret bool
	registry       *Registry
	signer         *Signer
	secret         string
	upgrader       websocket.Upgrader
	onBeat         func(workerID string, hb Heartbeat)

	waiting     sync.Mutex
	unadmitted  map[string]int
	unadmittedN int
}

func NewHub(registry *Registry, signer *Signer, enrollmentSecret string) *Hub {
	return &Hub{
		registry: registry,
		signer:   signer,
		secret:   enrollmentSecret,
		// A worker sends no Origin; a page that tries to open the link does.
		upgrader:   websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }},
		unadmitted: map[string]int{},
	}
}

// OnHeartbeat registers a callback for every heartbeat the registry recorded.
func (h *Hub) OnHeartbeat(fn func(workerID string, hb Heartbeat)) {
	h.onBeat = fn
}

// Enabled is whether any worker could ever join.
func (h *Hub) Enabled() bool {
	return h.secret != ""
}

// HandleLink is the /ws/worker-link endpoint.
func (h *Hub) HandleLink(c *gin.Context) {
	if !h.Enabled() {
		c.Status(http.StatusNotFound)
		return
	}
	ip := c.GetString(ClientIPKey)
	if ip == "" {
		ip, _, _ = net.SplitHostPort(c.Request.RemoteAddr)
	}
	if !h.enter(ip) {
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "too_many_links"})
		return
	}
	conn, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		h.leave(ip)
		return
	}
	go h.serve(conn, ip)
}

func (h *Hub) enter(ip string) bool {
	h.waiting.Lock()
	defer h.waiting.Unlock()
	if h.unadmittedN >= maxUnadmitted || h.unadmitted[ip] >= maxUnadmittedPerIP {
		return false
	}
	h.unadmitted[ip]++
	h.unadmittedN++
	return true
}

func (h *Hub) leave(ip string) {
	h.waiting.Lock()
	defer h.waiting.Unlock()
	if h.unadmitted[ip]--; h.unadmitted[ip] <= 0 {
		delete(h.unadmitted, ip)
	}
	h.unadmittedN--
}

func (h *Hub) serve(conn *websocket.Conn, ip string) {
	ctx := context.Background()
	defer conn.Close()
	waiting := true
	defer func() {
		if waiting {
			h.leave(ip)
		}
	}()
	conn.SetReadLimit(helloBytes)
	_ = conn.SetReadDeadline(time.Now().Add(helloTimeout))
	var hi hello
	if err := conn.ReadJSON(&hi); err != nil || hi.Type != "hello" {
		return
	}
	admitted, err := h.admit(ctx, hi)
	workerID := admitted.workerID
	waiting = false
	h.leave(ip)
	if err != nil {
		slog.Warn("worker link refused", "error", err, "worker", hi.WorkerID)
		_ = conn.WriteJSON(gin.H{"type": "reject", "error": err.Error()})
		return
	}
	conn.SetReadLimit(maxFrameBytes)
	l := &link{workerID: workerID, domain: admitted.domain, conn: conn, send: make(chan []byte, 64), pending: map[string]chan Result{}, closed: make(chan struct{})}
	h.registry.Attach(ctx, workerID, hi.PubKey, hi.PublicBase, l)
	defer h.registry.Detach(workerID, l)
	welcome, _ := json.Marshal(gin.H{"type": "welcome", "workerId": workerID, "serverPubkey": h.signer.PublicKeyB64(),
		"sigDomain": admitted.domain})
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := conn.WriteMessage(websocket.TextMessage, welcome); err != nil {
		return
	}
	slog.Info("worker linked", "worker", workerID, "publicBase", hi.PublicBase, "version", hi.Version)
	go l.writer()
	defer l.close()
	beats := make(chan Heartbeat, 1)
	go h.digestBeats(l, beats)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		_, raw, err := conn.ReadMessage()
		if err != nil {
			slog.Info("worker link closed", "worker", workerID, "error", err)
			return
		}
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &head) != nil {
			continue
		}
		switch head.Type {
		case "heartbeat":
			var hb Heartbeat
			if json.Unmarshal(raw, &hb) != nil {
				continue
			}
			hb.clamp()
			if !h.registry.Observe(ctx, workerID, l, hb) {
				return
			}
			queueBeat(beats, hb)
			select {
			case l.send <- []byte(`{"type":"ack"}`):
			default:
			}
		case "result":
			var result Result
			if json.Unmarshal(raw, &result) != nil {
				continue
			}
			result.clamp()
			result.Raw = raw
			l.deliver(result)
		}
	}
}

// admit decides who this is: an enrollment with a one-shot token or the
// shared secret mints a worker id and binds the key; anyone else must sign
// as the key on file. A worker that ever said hello with a nonce must keep
// doing so, so its old hellos cannot be replayed without one.
func (h *Hub) admit(ctx context.Context, hi hello) (admission, error) {
	if hi.PubKey == "" || hi.Sig == "" {
		return admission{}, errors.New("hello_incomplete")
	}
	now := time.Now().Unix()
	if hi.TS < now-int64(helloSkew.Seconds()) || hi.TS > now+int64(helloSkew.Seconds()) {
		return admission{}, errors.New("hello_clock_skew")
	}
	if !VerifyHello(hi.PubKey, hi.WorkerID, hi.PublicBase, hi.TS, hi.Sig) {
		return admission{}, errors.New("hello_signature")
	}
	v2 := hi.Sig2 != ""
	if v2 {
		if hi.Nonce == "" || len(hi.Nonce) > 64 || len(hi.Caps) > 16 {
			return admission{}, errors.New("hello_incomplete")
		}
		if !VerifyHello2(hi.PubKey, hi.WorkerID, hi.PublicBase, hi.TS, hi.Nonce, hi.Caps, hi.Sig2) {
			return admission{}, errors.New("hello_signature")
		}
		fresh, err := h.registry.rdb.SetNX(ctx, "hello:nonce:"+hi.PubKey+":"+hi.Nonce, 1, 2*helloSkew+time.Minute).Result()
		if err != nil {
			return admission{}, err
		}
		if !fresh {
			return admission{}, errors.New("hello_replayed")
		}
	}
	if err := h.Bases.CheckBase(hi.PublicBase); err != nil {
		return admission{}, err
	}
	admitted := admission{domain: v2 && slices.Contains(hi.Caps, CapSigDomain)}
	if hi.WorkerID == "" {
		id := "w_" + randomID(6)
		ok, err := h.enrollmentAllowed(ctx, hi.EnrollmentToken, id)
		if err != nil {
			return admission{}, err
		}
		if !ok {
			return admission{}, errors.New("enrollment_refused")
		}
		if err := h.registry.Enroll(ctx, id, hi.PubKey, hi.PublicBase); err != nil {
			return admission{}, err
		}
		if v2 {
			h.registry.rememberHello2(ctx, id)
		}
		slog.Info("worker enrolled", "worker", id)
		admitted.workerID = id
		return admitted, nil
	}
	known, err := h.registry.PubKey(ctx, hi.WorkerID)
	if err != nil {
		return admission{}, err
	}
	if known == "" || subtle.ConstantTimeCompare([]byte(known), []byte(hi.PubKey)) != 1 {
		return admission{}, errors.New("unknown_worker")
	}
	if v2 {
		h.registry.rememberHello2(ctx, hi.WorkerID)
	} else if h.registry.speaksHello2(ctx, hi.WorkerID) {
		return admission{}, errors.New("hello_downgrade")
	}
	admitted.workerID = hi.WorkerID
	return admitted, nil
}

// enrollmentAllowed spends a one-shot token on id, or accepts the shared
// secret unless that was turned off.
func (h *Hub) enrollmentAllowed(ctx context.Context, token, id string) (bool, error) {
	if strings.HasPrefix(token, EnrollmentTokenPrefix) {
		return h.registry.enrollments.SpendToken(ctx, HashEnrollmentToken(token), id)
	}
	if h.NoSharedSecret || token == "" {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(h.secret)) == 1, nil
}

// digestBeats hands each heartbeat to the callback off the read loop: the
// callback may wait on a room lock held by a dispatch that waits on this very
// link's next result. One goroutine per link keeps a worker's beats in order.
func (h *Hub) digestBeats(l *link, beats <-chan Heartbeat) {
	for {
		select {
		case <-l.closed:
			return
		case hb := <-beats:
			if h.onBeat != nil {
				h.onBeat(l.workerID, hb)
			}
		}
	}
}

// queueBeat leaves only the newest beat waiting: each one is a full snapshot,
// so a backlog behind a slow callback is worth nothing.
func queueBeat(beats chan Heartbeat, hb Heartbeat) {
	select {
	case beats <- hb:
	default:
		select {
		case <-beats:
		default:
		}
		beats <- hb
	}
}

func (l *link) writer() {
	for {
		select {
		case <-l.closed:
			return
		case msg := <-l.send:
			_ = l.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := l.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				l.close()
				return
			}
		}
	}
}

func (l *link) close() {
	l.once.Do(func() {
		close(l.closed)
		l.mu.Lock()
		for id, ch := range l.pending {
			close(ch)
			delete(l.pending, id)
		}
		l.mu.Unlock()
		_ = l.conn.Close()
	})
}

func (l *link) deliver(result Result) {
	l.mu.Lock()
	ch := l.pending[result.JobID]
	delete(l.pending, result.JobID)
	l.mu.Unlock()
	if ch != nil {
		ch <- result
		close(ch)
	}
}

var ErrWorkerGone = errors.New("worker_gone")

// Dispatch signs a job, sends it, and waits for the result.
func (h *Hub) Dispatch(ctx context.Context, job Job, wait time.Duration) (Result, error) {
	l := h.registry.Link(job.WorkerID)
	if l == nil {
		return Result{}, ErrWorkerGone
	}
	env, err := h.signer.SignJob(job, 2*time.Minute, l.domain)
	if err != nil {
		return Result{}, err
	}
	raw, _ := json.Marshal(env)
	ch := make(chan Result, 1)
	l.mu.Lock()
	l.pending[job.JobID] = ch
	l.mu.Unlock()
	defer l.forget(job.JobID, ch)
	select {
	case l.send <- raw:
	case <-l.closed:
		return Result{}, ErrWorkerGone
	case <-time.After(writeTimeout):
		return Result{}, ErrWorkerGone
	}
	if wait <= 0 {
		wait = resultTimeout
	}
	select {
	case result, ok := <-ch:
		if !ok {
			return Result{}, ErrWorkerGone
		}
		return result, nil
	case <-l.closed:
		return Result{}, ErrWorkerGone
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-time.After(wait):
		return Result{}, errors.New("worker_timeout")
	}
}

// forget drops a dispatch's waiter unless a newer one took its job id.
func (l *link) forget(jobID string, ch chan Result) {
	l.mu.Lock()
	if l.pending[jobID] == ch {
		delete(l.pending, jobID)
	}
	l.mu.Unlock()
}

// Send fires a job without waiting for its result.
func (h *Hub) Send(job Job) error {
	l := h.registry.Link(job.WorkerID)
	if l == nil {
		return ErrWorkerGone
	}
	env, err := h.signer.SignJob(job, 2*time.Minute, l.domain)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(env)
	select {
	case l.send <- raw:
		return nil
	case <-l.closed:
		return ErrWorkerGone
	case <-time.After(writeTimeout):
		return ErrWorkerGone
	}
}
