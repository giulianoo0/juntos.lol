package room

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// presignedKey holds the names one generation of a room's client media was
// signed for: the only names a publish may ask the bucket about.
func presignedKey(id string, generation int) string {
	return "room:" + id + ":presigned:" + strconv.Itoa(generation)
}

// The budget a room's client media is charged against. Bytes and objects
// count for the room's whole life, so a swap does not refill them; small
// segments count per generation, where a region's tail legitimately is one.
type PresignLimits struct {
	MaxBytes   int64
	MaxObjects int64
	MaxSmall   int64
}

type PresignObject struct {
	Name  string
	Size  int64
	Small bool
}

var (
	ErrPresignGeneration = errors.New("presign for a generation the room left")
	ErrPresignBytes      = errors.New("client media byte budget exceeded")
	ErrPresignObjects    = errors.New("client media object budget exceeded")
	ErrPresignSmall      = errors.New("too many small client media objects")
)

// ChargePresign records objects about to be signed under the room's claim and
// charges them, or refuses all of them. A name signed again is charged its
// bytes but is not a new object. A room made before objects were counted
// (no client_media_objects field) keeps the byte budget only, so a publish
// still trusts what it signed before the count began.
func (s *Store) ChargePresign(ctx context.Context, id string, generation int, objects []PresignObject, limits PresignLimits) error {
	args := make([]any, 0, 6+3*len(objects))
	args = append(args, generation, time.Now().UnixMilli(), limits.MaxBytes, limits.MaxObjects, limits.MaxSmall,
		int64(s.ttl/time.Second))
	for _, object := range objects {
		small := "0"
		if object.Small {
			small = "1"
		}
		args = append(args, object.Name, object.Size, small)
	}
	result, err := s.rdb.Eval(ctx, `
if redis.call('EXISTS', KEYS[1]) == 0 or not redis.call('HGET', KEYS[1], 'upload_id') then return 0 end
if tonumber(redis.call('HGET', KEYS[1], 'media_generation') or '0') ~= tonumber(ARGV[1]) then return -1 end
local tracked = redis.call('HEXISTS', KEYS[1], 'client_media_objects') == 1
local bytes, small, fresh, names = 0, 0, {}, {}
for i = 7, #ARGV, 3 do
  bytes = bytes + tonumber(ARGV[i + 1])
  if not fresh[ARGV[i]] and redis.call('SISMEMBER', KEYS[2], ARGV[i]) == 0 then
    fresh[ARGV[i]] = true
    names[#names + 1] = ARGV[i]
    if ARGV[i + 2] == '1' then small = small + 1 end
  end
end
local total = tonumber(redis.call('HGET', KEYS[1], 'client_media_bytes') or '0') + bytes
if total > tonumber(ARGV[3]) then return -2 end
local count = tonumber(redis.call('HGET', KEYS[1], 'client_media_objects') or '0') + #names
if tracked and count > tonumber(ARGV[4]) then return -3 end
local smalls = tonumber(redis.call('HGET', KEYS[1], 'client_media_small') or '0') + small
if smalls > tonumber(ARGV[5]) then return -4 end
redis.call('HSET', KEYS[1], 'client_media_bytes', string.format('%.0f', total),
  'client_media_small', smalls, 'client_media_touched', ARGV[2])
if tracked then redis.call('HSET', KEYS[1], 'client_media_objects', count) end
if #names > 0 then
  redis.call('SADD', KEYS[2], unpack(names))
  redis.call('EXPIRE', KEYS[2], ARGV[6])
end
return 1
`, []string{roomKey(id), presignedKey(id, generation)}, args...).Int()
	if err != nil {
		return fmt.Errorf("charge client presign: %w", err)
	}
	switch result {
	case 1:
		return nil
	case -1:
		return ErrPresignGeneration
	case -2:
		return ErrPresignBytes
	case -3:
		return ErrPresignObjects
	case -4:
		return ErrPresignSmall
	}
	return ErrNotFound
}

// Presigned reports which names were signed for this generation. A room from
// before the record was kept answers every name as signed.
func (s *Store) Presigned(ctx context.Context, id string, generation int, names []string) ([]bool, error) {
	known := make([]bool, len(names))
	if len(names) == 0 {
		return known, nil
	}
	args := make([]any, len(names))
	for i, name := range names {
		args[i] = name
	}
	result, err := s.rdb.Eval(ctx, `
if redis.call('HEXISTS', KEYS[1], 'client_media_objects') == 0 then return {-1} end
local out = {}
for i = 1, #ARGV do out[i] = redis.call('SISMEMBER', KEYS[2], ARGV[i]) end
return out
`, []string{roomKey(id), presignedKey(id, generation)}, args...).Int64Slice()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, fmt.Errorf("read presigned names: %w", err)
	}
	if len(result) == 1 && result[0] == -1 {
		for i := range known {
			known[i] = true
		}
		return known, nil
	}
	for i := range known {
		known[i] = i < len(result) && result[i] == 1
	}
	return known, nil
}

// ForgetPresigned drops a generation's record once the room moved past it.
func (s *Store) ForgetPresigned(ctx context.Context, id string, generation int) error {
	return s.rdb.Del(ctx, presignedKey(id, generation)).Err()
}
