package room

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

var testPresignLimits = PresignLimits{MaxBytes: 1000, MaxObjects: 3, MaxSmall: 1}

func presignRoom(t *testing.T) (*Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	s := NewStore(redis.NewClient(&redis.Options{Addr: mr.Addr()}), time.Hour)
	now := time.Now()
	require.NoError(t, s.Create(t.Context(), &Room{ID: "r1", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}))
	return s, mr
}

func TestChargePresignRefusesARoomWithoutAClaim(t *testing.T) {
	s, _ := presignRoom(t)
	err := s.ChargePresign(t.Context(), "r1", 0, []PresignObject{{Name: "cs_0_1.m4s", Size: 10}}, testPresignLimits)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestChargePresignCountsDistinctObjectsAndKeepsTheBudgetAcrossASwap(t *testing.T) {
	s, _ := presignRoom(t)
	ctx := t.Context()
	require.NoError(t, s.ReserveUpload(ctx, "r1", "client:a", time.Now()))

	require.NoError(t, s.ChargePresign(ctx, "r1", 0, []PresignObject{{Name: "cs_0_1.m4s", Size: 100}, {Name: "cs_0_2.m4s", Size: 100}}, testPresignLimits))
	require.NoError(t, s.ChargePresign(ctx, "r1", 0, []PresignObject{{Name: "cs_0_1.m4s", Size: 100}}, testPresignLimits), "a name signed again is not a new object")
	require.ErrorIs(t, s.ChargePresign(ctx, "r1", 0, []PresignObject{{Name: "cs_0_3.m4s", Size: 10}, {Name: "cs_0_4.m4s", Size: 10}}, testPresignLimits), ErrPresignObjects)
	require.ErrorIs(t, s.ChargePresign(ctx, "r1", 1, []PresignObject{{Name: "cs_0_3.m4s", Size: 10}}, testPresignLimits), ErrPresignGeneration)

	known, err := s.Presigned(ctx, "r1", 0, []string{"cs_0_1.m4s", "cs_0_3.m4s"})
	require.NoError(t, err)
	require.Equal(t, []bool{true, false}, known)

	_, generation, err := s.SwapSource(ctx, "r1", "m1", "next.mkv", StatusUploading, time.Now())
	require.NoError(t, err)
	require.NoError(t, s.ReserveUpload(ctx, "r1", "client:b", time.Now()))
	require.ErrorIs(t, s.ChargePresign(ctx, "r1", generation, []PresignObject{{Name: "cs_0_1.m4s", Size: 10}, {Name: "cs_0_9.m4s", Size: 10}}, testPresignLimits), ErrPresignObjects,
		"a swap does not refill the room's objects")
	require.ErrorIs(t, s.ChargePresign(ctx, "r1", generation, []PresignObject{{Name: "cs_0_1.m4s", Size: 800}}, testPresignLimits), ErrPresignBytes,
		"nor its bytes")
	require.NoError(t, s.ChargePresign(ctx, "r1", generation, []PresignObject{{Name: "cs_0_1.m4s", Size: 10}}, testPresignLimits))
}

func TestChargePresignCapsSmallSegments(t *testing.T) {
	s, _ := presignRoom(t)
	ctx := t.Context()
	require.NoError(t, s.ReserveUpload(ctx, "r1", "client:a", time.Now()))
	require.NoError(t, s.ChargePresign(ctx, "r1", 0, []PresignObject{{Name: "cs_0_1.m4s", Size: 1, Small: true}}, testPresignLimits))
	require.ErrorIs(t, s.ChargePresign(ctx, "r1", 0, []PresignObject{{Name: "cs_0_2.m4s", Size: 1, Small: true}}, testPresignLimits), ErrPresignSmall)
}

func TestPresignedTrustsARoomFromBeforeTheRecord(t *testing.T) {
	s, mr := presignRoom(t)
	mr.HDel("room:r1", "client_media_objects")
	known, err := s.Presigned(t.Context(), "r1", 0, []string{"cs_0_1.m4s"})
	require.NoError(t, err)
	require.Equal(t, []bool{true}, known)
}
