package room

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAccessDefaultsToOpenAndRoundTrips(t *testing.T) {
	mr := miniredis.RunT(t)
	s := NewStore(redis.NewClient(&redis.Options{Addr: mr.Addr()}), time.Hour)
	ctx := context.Background()
	now := time.Now()
	require.NoError(t, s.Create(ctx, &Room{ID: "abc", Status: "ready", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}))

	access, err := s.Access(ctx, "abc")
	require.NoError(t, err)
	require.Equal(t, JoinOpen, access.Mode)
	require.Empty(t, access.PasswordHash)

	require.NoError(t, s.SetAccess(ctx, "abc", Access{Mode: JoinPassword, PasswordHash: "hash"}))
	access, err = s.Access(ctx, "abc")
	require.NoError(t, err)
	require.Equal(t, Access{Mode: JoinPassword, PasswordHash: "hash"}, access)

	got, err := s.Get(ctx, "abc")
	require.NoError(t, err)
	require.Equal(t, JoinPassword, got.JoinMode, "the room says how it is entered")

	require.NoError(t, s.SetAccess(ctx, "abc", Access{Mode: JoinApproval}))
	access, err = s.Access(ctx, "abc")
	require.NoError(t, err)
	require.Equal(t, Access{Mode: JoinApproval}, access, "leaving password mode drops the hash")

	_, err = s.Access(ctx, "missing")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestPasswordHashVerifies(t *testing.T) {
	hash, err := HashPassword("pipoca 123")
	require.NoError(t, err)
	require.Contains(t, hash, "$argon2id$")
	require.True(t, verified(t, "pipoca 123", hash))
	require.False(t, verified(t, "pipoca 124", hash))
	require.False(t, verified(t, "pipoca 123", ""))
	require.False(t, verified(t, "pipoca 123", "$argon2id$garbage"))

	again, err := HashPassword("pipoca 123")
	require.NoError(t, err)
	require.NotEqual(t, hash, again, "every hash has its own salt")
}

func TestValidJoinMode(t *testing.T) {
	for _, mode := range []string{JoinOpen, JoinPassword, JoinApproval} {
		require.True(t, ValidJoinMode(mode))
	}
	require.False(t, ValidJoinMode(""))
	require.False(t, ValidJoinMode("secret"))
}

func verified(t *testing.T, password, encoded string) bool {
	t.Helper()
	ok, err := VerifyPassword(password, encoded)
	require.NoError(t, err)
	return ok
}

func TestHashingWaitsBrieflyForASlotThenGivesUp(t *testing.T) {
	previous, previousWait := argonSlots, argonWait
	argonSlots, argonWait = make(chan struct{}, 1), 20*time.Millisecond
	t.Cleanup(func() { argonSlots, argonWait = previous, previousWait })
	argonSlots <- struct{}{}

	_, err := HashPassword("pipoca")
	require.ErrorIs(t, err, ErrPasswordBusy)
	_, err = VerifyPassword("pipoca", "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5")
	require.ErrorIs(t, err, ErrPasswordBusy)

	<-argonSlots
	_, err = HashPassword("pipoca")
	require.NoError(t, err)
}
