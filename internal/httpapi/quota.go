package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/giulianoo0/ss/internal/worker"
)

// Quota enforces three per-session torrent budgets, each on its own clock:
// dispatches per hour, jobs at once, and bytes per day. A session costs
// nothing to make, so dispatches and jobs at once are also counted per
// client address (an IPv4, or an IPv6 /64).
type Quota struct {
	rdb               *redis.Client
	dispatchPerHour   int
	concurrentJobs    int
	bytesPerDay       int64
	ipDispatchPerHour int
	ipConcurrentJobs  int
}

// NewQuota returns a Quota; a zero limit disables that budget.
func NewQuota(rdb *redis.Client, dispatchPerHour, concurrentJobs int, bytesPerDay int64) *Quota {
	return &Quota{rdb: rdb, dispatchPerHour: dispatchPerHour, concurrentJobs: concurrentJobs, bytesPerDay: bytesPerDay}
}

// WithClientLimits sets the per-address budgets; zero disables one.
func (q *Quota) WithClientLimits(dispatchPerHour, concurrentJobs int) *Quota {
	q.ipDispatchPerHour, q.ipConcurrentJobs = dispatchPerHour, concurrentJobs
	return q
}

func ipDispatchKey(client string) string {
	return "quota:ip:" + client + ":dispatch:" + time.Now().UTC().Format("2006010215")
}

// ipJobsKey is a sorted set of the address's jobs scored by when each one
// lapses, so a job whose release never came stops counting on its own.
func ipJobsKey(client string) string { return "quota:ip:" + client + ":jobs" }

func dispatchKey(sid string) string {
	return "quota:" + sid + ":dispatch:" + time.Now().UTC().Format("2006010215")
}
func jobsKey(sid string) string { return "quota:" + sid + ":jobs" }
func bytesKey(sid string) string {
	return "quota:" + sid + ":bytes:" + time.Now().UTC().Format("20060102")
}

// QuotaVerdict names which budget refused, or "" for none.
type QuotaVerdict string

const (
	QuotaOK             QuotaVerdict = ""
	QuotaDispatchLimit  QuotaVerdict = "dispatch_limit"
	QuotaConcurrentJobs QuotaVerdict = "concurrent_jobs"
	QuotaBytesLimit     QuotaVerdict = "bytes_limit"
)

// CheckDispatch spends one dispatch from the session's and the address's
// hourly budgets and verifies the others have room. The dispatch is counted
// even when another budget refuses.
func (q *Quota) CheckDispatch(ctx context.Context, owner worker.Owner) (QuotaVerdict, error) {
	sid := owner.Session
	if q.dispatchPerHour > 0 {
		over, err := q.spend(ctx, dispatchKey(sid), q.dispatchPerHour)
		if err != nil || over {
			return verdictOr(over, QuotaDispatchLimit), err
		}
	}
	if owner.Client != "" && q.ipDispatchPerHour > 0 {
		over, err := q.spend(ctx, ipDispatchKey(owner.Client), q.ipDispatchPerHour)
		if err != nil || over {
			return verdictOr(over, QuotaDispatchLimit), err
		}
	}
	if q.concurrentJobs > 0 {
		n, err := q.rdb.SCard(ctx, jobsKey(sid)).Result()
		if err != nil {
			return QuotaOK, err
		}
		if n >= int64(q.concurrentJobs) {
			return QuotaConcurrentJobs, nil
		}
	}
	if owner.Client != "" && q.ipConcurrentJobs > 0 {
		n, err := q.ipJobs(ctx, owner.Client)
		if err != nil {
			return QuotaOK, err
		}
		if n >= int64(q.ipConcurrentJobs) {
			return QuotaConcurrentJobs, nil
		}
	}
	if q.bytesPerDay > 0 {
		n, err := q.rdb.Get(ctx, bytesKey(sid)).Int64()
		if err != nil && err != redis.Nil {
			return QuotaOK, err
		}
		if n >= q.bytesPerDay {
			return QuotaBytesLimit, nil
		}
	}
	return QuotaOK, nil
}

func verdictOr(over bool, verdict QuotaVerdict) QuotaVerdict {
	if over {
		return verdict
	}
	return QuotaOK
}

// spend counts one against an hourly key; true when that went over limit.
func (q *Quota) spend(ctx context.Context, key string, limit int) (bool, error) {
	n, err := q.rdb.Incr(ctx, key).Result()
	if err != nil {
		return false, err
	}
	if n == 1 {
		q.rdb.Expire(ctx, key, time.Hour)
	}
	return n > int64(limit), nil
}

// ipJobs counts the address's jobs that have not lapsed.
func (q *Quota) ipJobs(ctx context.Context, client string) (int64, error) {
	key := ipJobsKey(client)
	q.rdb.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(time.Now().Unix(), 10))
	return q.rdb.ZCard(ctx, key).Result()
}

// probeListPerHour caps fleet listings per session-hour; each one mints a fresh
// probe ticket per worker.
const probeListPerHour = 60

func probesKey(sid string) string {
	return "quota:" + sid + ":probes:" + time.Now().UTC().Format("2006010215")
}

// CheckProbes spends one fleet listing from the session's hourly budget;
// false means the budget is gone.
func (q *Quota) CheckProbes(ctx context.Context, sid string) (bool, error) {
	key := probesKey(sid)
	n, err := q.rdb.Incr(ctx, key).Result()
	if err != nil {
		return true, err
	}
	if n == 1 {
		q.rdb.Expire(ctx, key, time.Hour)
	}
	return n <= probeListPerHour, nil
}

// extensionRegisterPerHour caps how many repositories one account may try
// to register; each try reads GitHub twice.
const extensionRegisterPerHour = 10

func extensionRegisterKey(accountID int64) string {
	return "quota:account:" + strconv.FormatInt(accountID, 10) + ":extregister:" + time.Now().UTC().Format("2006010215")
}

// CheckExtensionRegister spends one try from the account's hour; false means
// the hour is gone.
func (q *Quota) CheckExtensionRegister(ctx context.Context, accountID int64) (bool, error) {
	key := extensionRegisterKey(accountID)
	n, err := q.rdb.Incr(ctx, key).Result()
	if err != nil {
		return true, err
	}
	if n == 1 {
		q.rdb.Expire(ctx, key, time.Hour)
	}
	return n <= extensionRegisterPerHour, nil
}

// AcquireJob records a running job against the session and its address,
// refusing when either concurrent budget is full. ttl bounds a job whose
// release never comes.
func (q *Quota) AcquireJob(ctx context.Context, owner worker.Owner, jobID string, ttl time.Duration) (bool, error) {
	key := jobsKey(owner.Session)
	if err := q.rdb.SAdd(ctx, key, jobID).Err(); err != nil {
		return false, err
	}
	q.rdb.Expire(ctx, key, ttl)
	if q.concurrentJobs > 0 {
		n, err := q.rdb.SCard(ctx, key).Result()
		if err != nil {
			return false, err
		}
		if n > int64(q.concurrentJobs) {
			q.rdb.SRem(ctx, key, jobID)
			return false, nil
		}
	}
	if owner.Client == "" || q.ipConcurrentJobs <= 0 {
		return true, nil
	}
	ipKey := ipJobsKey(owner.Client)
	if err := q.rdb.ZAdd(ctx, ipKey, redis.Z{Score: float64(time.Now().Add(ttl).Unix()), Member: jobID}).Err(); err != nil {
		q.rdb.SRem(ctx, key, jobID)
		return false, err
	}
	q.rdb.Expire(ctx, ipKey, ttl)
	n, err := q.ipJobs(ctx, owner.Client)
	if err != nil || n > int64(q.ipConcurrentJobs) {
		q.rdb.SRem(ctx, key, jobID)
		q.rdb.ZRem(ctx, ipKey, jobID)
		return false, err
	}
	return true, nil
}

func (q *Quota) ReleaseJob(ctx context.Context, owner worker.Owner, jobID string) error {
	if owner.Client != "" {
		q.rdb.ZRem(ctx, ipJobsKey(owner.Client), jobID)
	}
	return q.rdb.SRem(ctx, jobsKey(owner.Session), jobID).Err()
}

func (q *Quota) AddBytes(ctx context.Context, sid string, n int64) error {
	if n <= 0 {
		return nil
	}
	key := bytesKey(sid)
	total, err := q.rdb.IncrBy(ctx, key, n).Result()
	if err != nil {
		return err
	}
	if total == n {
		q.rdb.Expire(ctx, key, 48*time.Hour)
	}
	return nil
}

// Dispatch is the middleware for job-starting routes: 429 with the budget's name.
func (q *Quota) Dispatch() gin.HandlerFunc {
	return func(c *gin.Context) {
		sid := SessionID(c)
		if sid == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "no_session"})
			return
		}
		verdict, err := q.CheckDispatch(c.Request.Context(), JobOwner(c))
		if err != nil {
			slog.ErrorContext(c.Request.Context(), "quota check", "error", err)
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		if verdict != QuotaOK {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "quota_exceeded", "reason": string(verdict)})
			return
		}
		c.Next()
	}
}
