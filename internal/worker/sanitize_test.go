package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAWorkersReportIsTrimmedToWhatTheServerKeeps(t *testing.T) {
	hb := Heartbeat{PublicBase: "http://redis:6379"}
	for i := 0; i < 500; i++ {
		hb.Torrents = append(hb.Torrents, TorrentDigest{Infohash: strings.Repeat("A", 40), Name: strings.Repeat("é", 4000)})
	}
	hb.clamp()
	require.Len(t, hb.Torrents, maxReportedTorrents)
	require.LessOrEqual(t, len(hb.Torrents[0].Name), maxNameBytes)
	require.Equal(t, strings.Repeat("a", 40), hb.Torrents[0].Infohash)
	require.Empty(t, hb.PublicBase)

	r := Result{Error: "<img src=x>", Name: strings.Repeat("x", 9000), Files: make([]FileEntry, 10000), OK: true,
		Summary: json.RawMessage(`"` + strings.Repeat("x", maxSummaryBytes) + `"`)}
	r.clamp()
	require.Equal(t, "summary_too_large", r.Error)
	require.False(t, r.OK)
	require.Nil(t, r.Summary)
	require.Len(t, r.Files, maxListedFiles)
	require.Len(t, r.Name, maxNameBytes)
	bad := Result{Error: "<img src=x>"}
	bad.clamp()
	require.Equal(t, "worker_error", bad.Error)
}

type countingQuota struct{ bytes map[string]int64 }

func (q *countingQuota) AcquireJob(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}
func (q *countingQuota) ReleaseJob(context.Context, string, string) error { return nil }
func (q *countingQuota) AddBytes(_ context.Context, sid string, n int64) error {
	q.bytes[sid] += n
	return nil
}

func TestChargeOnlyMarksTorrentsAJobAskedFor(t *testing.T) {
	rdb := newRedisClient(t)
	registry := NewRegistry(rdb, NewMemoryEnrollments())
	quota := &countingQuota{bytes: map[string]int64{}}
	service := &Service{Registry: registry, Quota: quota, JobTTL: time.Hour}
	ctx := t.Context()
	mine := strings.Repeat("a", 40)
	require.NoError(t, registry.SaveJob(ctx, &JobRecord{ID: "j1", SessionID: "s1", WorkerID: "w_1", Infohash: mine, CreatedAt: time.Now()}, time.Hour))
	hb := Heartbeat{Torrents: []TorrentDigest{{Infohash: mine, HaveBytes: 100}}}
	for i := 0; i < 20; i++ {
		hb.Torrents = append(hb.Torrents, TorrentDigest{Infohash: strings.Repeat("0", 39) + string(rune('a'+i)), HaveBytes: 5})
	}
	service.Charge("w_1", hb)
	require.Equal(t, int64(100), quota.bytes["s1"])
	keys, err := rdb.Keys(ctx, "charged:*").Result()
	require.NoError(t, err)
	require.Equal(t, []string{"charged:w_1:" + mine}, keys)
}

func TestAJobsSelectsAndRenewalsAreRateLimited(t *testing.T) {
	registry := NewRegistry(newRedisClient(t), NewMemoryEnrollments())
	service := &Service{Registry: registry}
	ctx := t.Context()
	for i := 0; i < renewsPerMinute; i++ {
		require.NoError(t, service.spendJobRate(ctx, "j1", "renew", renewsPerMinute))
	}
	require.ErrorIs(t, service.spendJobRate(ctx, "j1", "renew", renewsPerMinute), ErrJobRate)
	require.NoError(t, service.spendJobRate(ctx, "j2", "renew", renewsPerMinute), "per job")
}
