package worker

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/giulianoo0/ss/internal/remux"
)

// Heartbeat is what a worker reports every ten seconds. The affinity table is
// derived from it on arrival and never stored.
type Heartbeat struct {
	Type       string `json:"type"`
	Version    string `json:"version"`
	UptimeSecs int64  `json:"uptimeSecs"`
	PublicBase string `json:"publicBase"`
	Ready      bool   `json:"ready"`
	Draining   bool   `json:"draining"`
	Cert       *struct {
		NotAfter   *int64  `json:"notAfter"`
		LastResult *string `json:"lastResult"`
	} `json:"cert"`
	Disk         DiskReport        `json:"disk"`
	Relayed      bool              `json:"relayed"`
	Transfer     *TransferStats    `json:"transfer"`
	Leases       int               `json:"leases"`
	MaxLeases    int               `json:"maxLeases"`
	MaxTorrents  int               `json:"maxTorrents"`
	PermitsInUse int64             `json:"permitsInUse"`
	Torrents     []TorrentDigest   `json:"torrents"`
	Remux        *remux.Capability `json:"remux,omitempty"`
}

// TransferStats is the worker's serving-bandwidth ceiling and how much of
// it the last stretch actually used.
type TransferStats struct {
	CapBps  int64 `json:"capBps"`
	UsedBps int64 `json:"usedBps"`
}

// DiskReport is a worker's storage as it last reported it. Used is what
// admission counts on — a window's worth reserved per torrent — and Real is
// what the volume actually carries; the window punches the rest back out.
type DiskReport struct {
	Used  int64 `json:"used"`
	Real  int64 `json:"real"`
	Quota int64 `json:"quota"`
}

type TorrentDigest struct {
	Infohash      string   `json:"infohash"`
	Name          string   `json:"name"`
	Phase         string   `json:"phase"`
	HaveBytes     int64    `json:"haveBytes"`
	SelectedBytes int64    `json:"selectedBytes"`
	DiskBytes     int64    `json:"diskBytes"`
	Peers         int64    `json:"peers"`
	DownSpeed     int64    `json:"downSpeed"`
	UpSpeed       int64    `json:"upSpeed"`
	UploadedBytes int64    `json:"uploadedBytes"`
	Leases        []string `json:"leases"`
	IdleSecs      int64    `json:"idleSecs"`
}

// Worker is one node's live state, kept in memory beside its link.
type Worker struct {
	ID         string
	PublicBase string
	PubKey     string
	LastSeen   time.Time
	Heartbeat  Heartbeat
	// Domain: tickets for this worker are signed under TicketDomain.
	Domain bool
	link   *link
}

// EffectiveBase is where browsers reach this worker: its own address, or
// the fleet's relay when the worker asked to stay private.
func (w *Worker) EffectiveBase(relayBase string) string {
	if w.Heartbeat.Relayed && relayBase != "" {
		return relayBase + "/relay/" + w.ID
	}
	return w.PublicBase
}

// Healthy is whether a job may be placed here right now.
func (w *Worker) Healthy(now time.Time) bool {
	return w.link != nil && now.Sub(w.LastSeen) < 35*time.Second && w.Heartbeat.Ready && !w.Heartbeat.Draining
}

func (w *Worker) Holds(infohash string) (TorrentDigest, bool) {
	for _, t := range w.Heartbeat.Torrents {
		if t.Infohash == infohash {
			return t, true
		}
	}
	return TorrentDigest{}, false
}

// Registry is liveness in memory (this instance's links) plus durable facts:
// who is enrolled and with which key in Enrollments, what jobs exist in Redis.
type Registry struct {
	mu          sync.RWMutex
	workers     map[string]*Worker
	rdb         *redis.Client
	enrollments Enrollments
}

func NewRegistry(rdb *redis.Client, enrollments Enrollments) *Registry {
	return &Registry{workers: map[string]*Worker{}, rdb: rdb, enrollments: enrollments}
}

const workersBySeen = "workers:by_seen"

func (r *Registry) Enroll(ctx context.Context, id, pubkey, publicBase string) error {
	if err := r.enrollments.Enroll(ctx, id, pubkey, publicBase); err != nil {
		return err
	}
	return r.rdb.ZAdd(ctx, workersBySeen, redis.Z{Score: float64(time.Now().Unix()), Member: id}).Err()
}

// PubKey answers an enrolled worker's key, "" when unknown.
func (r *Registry) PubKey(ctx context.Context, id string) (string, error) {
	return r.enrollments.PubKey(ctx, id)
}

func (r *Registry) Attach(ctx context.Context, id, pubkey, publicBase string, l *link) {
	r.mu.Lock()
	w := r.workers[id]
	if w == nil {
		w = &Worker{ID: id}
		r.workers[id] = w
	}
	w.PubKey = pubkey
	w.PublicBase = publicBase
	w.LastSeen = time.Now()
	w.link = l
	w.Domain = l != nil && l.domain
	r.mu.Unlock()
	if err := r.enrollments.SetPublicBase(ctx, id, publicBase); err != nil {
		log.Printf("worker %s: keep public base: %v", id, err)
	}
	r.rdb.ZAdd(ctx, workersBySeen, redis.Z{Score: float64(time.Now().Unix()), Member: id})
}

func hello2Key(id string) string { return "worker:" + id + ":hello2" }

// rememberHello2 records that a worker says hello with a nonce, after which
// a hello without one is refused for it.
func (r *Registry) rememberHello2(ctx context.Context, id string) {
	r.rdb.Set(ctx, hello2Key(id), 1, 0)
}

func (r *Registry) speaksHello2(ctx context.Context, id string) bool {
	n, err := r.rdb.Exists(ctx, hello2Key(id)).Result()
	return err == nil && n == 1
}

// SignsDomain is whether a worker verifies tickets under TicketDomain.
func (r *Registry) SignsDomain(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	w := r.workers[id]
	return w != nil && w.Domain
}

// Detach drops a link; the worker's facts stay, its liveness does not.
func (r *Registry) Detach(id string, l *link) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w := r.workers[id]; w != nil && w.link == l {
		w.link = nil
	}
}

// Observe records a heartbeat from a link; false when that link is no
// longer the worker's current one.
func (r *Registry) Observe(ctx context.Context, id string, l *link, hb Heartbeat) bool {
	r.mu.Lock()
	w := r.workers[id]
	if w == nil || (l != nil && w.link != l) {
		r.mu.Unlock()
		return false
	}
	w.LastSeen = time.Now()
	// The base is the one the signed hello named and the policy passed; a
	// heartbeat is not signed and does not get to move it.
	w.Heartbeat = hb
	r.mu.Unlock()
	r.rdb.ZAdd(ctx, workersBySeen, redis.Z{Score: float64(time.Now().Unix()), Member: id})
	if hb.Cert != nil && hb.Cert.NotAfter != nil {
		if err := r.enrollments.SetCertNotAfter(ctx, id, *hb.Cert.NotAfter); err != nil {
			log.Printf("worker %s: keep cert expiry: %v", id, err)
		}
	}
	return true
}

// Cull forgets workers silent for maxAge with no live link, so a machine that
// re-enrolled under a fresh id leaves no ghost on the status page.
func (r *Registry) Cull(ctx context.Context, now time.Time, maxAge time.Duration) {
	r.mu.Lock()
	var stale []string
	for id, w := range r.workers {
		if w.link == nil && now.Sub(w.LastSeen) > maxAge {
			delete(r.workers, id)
			stale = append(stale, id)
		}
	}
	r.mu.Unlock()
	for _, id := range stale {
		if err := r.enrollments.Forget(ctx, id); err != nil {
			log.Printf("worker %s: forget enrollment: %v", id, err)
		}
		r.rdb.Del(ctx, hello2Key(id))
		r.rdb.ZRem(ctx, workersBySeen, id)
		log.Printf("worker %s silent for over %s; forgotten", id, maxAge)
	}
}

// ChargeMark remembers how many bytes of an infohash on a worker were
// already charged, so a heartbeat's growth is charged once, and a reset
// (the worker reaped and re-downloaded) starts a fresh count.
func (r *Registry) ChargeMark(ctx context.Context, workerID, infohash string, have int64) (delta int64) {
	key := "charged:" + workerID + ":" + infohash
	last, err := r.rdb.Get(ctx, key).Int64()
	if err != nil {
		last = 0
	}
	if have < last {
		last = 0
	}
	r.rdb.Set(ctx, key, have, 48*time.Hour)
	return have - last
}

// Get answers a copy of a worker's live state.
func (r *Registry) Get(id string) (Worker, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	w := r.workers[id]
	if w == nil {
		return Worker{}, false
	}
	return *w, true
}

// Digest answers what a worker last reported about an infohash.
func (r *Registry) Digest(workerID, infohash string) (TorrentDigest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	w := r.workers[workerID]
	if w == nil {
		return TorrentDigest{}, false
	}
	return w.Holds(infohash)
}

// Link answers the live link to a worker, nil when it is not connected here.
func (r *Registry) Link(id string) *link {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if w := r.workers[id]; w != nil {
		return w.link
	}
	return nil
}

// Snapshot lists every worker this instance knows, most recently seen first.
func (r *Registry) Snapshot() []Worker {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Worker, 0, len(r.workers))
	for _, w := range r.workers {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}

// JobRecord is a job's durable state. Everything a browser can ask about
// lives here so any instance can answer for it.
type JobRecord struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	// Client is the address bucket the job was asked from.
	Client string `json:"client,omitempty"`
	RoomID string `json:"roomId,omitempty"`
	// Kind is "" for a torrent and "youtube" for a link the worker resolves;
	// a YouTube job has no infohash, no lease and no files.
	Kind       string          `json:"kind,omitempty"`
	URL        string          `json:"url,omitempty"`
	Summary    json.RawMessage `json:"summary,omitempty"`
	Infohash   string          `json:"infohash"`
	WorkerID   string          `json:"workerId"`
	LeaseID    string          `json:"leaseId"`
	State      string          `json:"state"`
	Error      string          `json:"error,omitempty"`
	Name       string          `json:"name,omitempty"`
	Files      []FileEntry     `json:"files,omitempty"`
	FileIndex  *int            `json:"fileIndex,omitempty"`
	Audience   string          `json:"audience,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	LastSeenAt time.Time       `json:"lastSeenAt"`
	HaveBytes  int64           `json:"haveBytes"`
}

type FileEntry struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
}

const (
	JobResolving = "resolving"
	JobListed    = "listed"
	JobSelecting = "selecting"
	JobServing   = "serving"
	JobFailed    = "failed"
	JobReleased  = "released"
)

func jobKey(id string) string          { return "job:" + id }
func workerJobsKey(id string) string   { return "worker:" + id + ":jobs" }
func roomJobsKey(roomID string) string { return "room:" + roomID + ":jobs" }

const jobsAllKey = "jobs:all"

func (r *Registry) SaveJob(ctx context.Context, job *JobRecord, ttl time.Duration) error {
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	pipe := r.rdb.TxPipeline()
	pipe.Set(ctx, jobKey(job.ID), raw, ttl)
	pipe.SAdd(ctx, workerJobsKey(job.WorkerID), job.ID)
	pipe.Expire(ctx, workerJobsKey(job.WorkerID), ttl)
	pipe.SAdd(ctx, jobsAllKey, job.ID)
	if job.RoomID != "" {
		pipe.SAdd(ctx, roomJobsKey(job.RoomID), job.ID)
		pipe.Expire(ctx, roomJobsKey(job.RoomID), ttl)
	}
	_, err = pipe.Exec(ctx)
	return err
}

// MoveJobRoom names the room a job feeds, leaving the one it fed before so
// that room's end no longer releases it.
func (r *Registry) MoveJobRoom(ctx context.Context, job *JobRecord, roomID string, ttl time.Duration) error {
	if job.RoomID != "" && job.RoomID != roomID {
		r.rdb.SRem(ctx, roomJobsKey(job.RoomID), job.ID)
	}
	job.RoomID = roomID
	return r.SaveJob(ctx, job, ttl)
}

// LoadJob reads a job, nil when unknown.
func (r *Registry) LoadJob(ctx context.Context, id string) (*JobRecord, error) {
	raw, err := r.rdb.Get(ctx, jobKey(id)).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var job JobRecord
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, err
	}
	return &job, nil
}

func (r *Registry) DeleteJob(ctx context.Context, job *JobRecord) error {
	pipe := r.rdb.TxPipeline()
	pipe.Del(ctx, jobKey(job.ID))
	pipe.SRem(ctx, workerJobsKey(job.WorkerID), job.ID)
	pipe.SRem(ctx, jobsAllKey, job.ID)
	if job.RoomID != "" {
		pipe.SRem(ctx, roomJobsKey(job.RoomID), job.ID)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (r *Registry) JobsForRoom(ctx context.Context, roomID string) ([]string, error) {
	return r.rdb.SMembers(ctx, roomJobsKey(roomID)).Result()
}

func (r *Registry) JobsForWorker(ctx context.Context, workerID string) ([]string, error) {
	return r.rdb.SMembers(ctx, workerJobsKey(workerID)).Result()
}

func (r *Registry) AllJobs(ctx context.Context) ([]string, error) {
	return r.rdb.SMembers(ctx, jobsAllKey).Result()
}
