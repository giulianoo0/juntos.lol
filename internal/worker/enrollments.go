package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Enrollments keeps who is enrolled and with which key: the one fact about a
// worker that must outlive a restart.
type Enrollments interface {
	Enroll(ctx context.Context, id, pubkey, publicBase string) error
	// PubKey answers an enrolled worker's key, "" when unknown.
	PubKey(ctx context.Context, id string) (string, error)
	SetPublicBase(ctx context.Context, id, publicBase string) error
	SetCertNotAfter(ctx context.Context, id string, notAfter int64) error
	// Forget drops the enrollment; the worker has to enroll again.
	Forget(ctx context.Context, id string) error
	// AddToken keeps a one-shot enrollment token's hash until it expires.
	AddToken(ctx context.Context, hash string, expires time.Time) error
	// SpendToken marks a token used by workerID; false when it is unknown,
	// spent or expired.
	SpendToken(ctx context.Context, hash, workerID string) (bool, error)
}

// EnrollmentTokenPrefix marks a one-shot token, telling it apart from the
// fleet's shared secret.
const EnrollmentTokenPrefix = "wet_"

// NewEnrollmentToken mints a one-shot token and the hash to keep of it.
func NewEnrollmentToken() (token, hash string) {
	token = EnrollmentTokenPrefix + randomID(24)
	return token, HashEnrollmentToken(token)
}

func HashEnrollmentToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type pgEnrollments struct{ pool *pgxpool.Pool }

func NewPGEnrollments(pool *pgxpool.Pool) Enrollments { return pgEnrollments{pool: pool} }

func (e pgEnrollments) Enroll(ctx context.Context, id, pubkey, publicBase string) error {
	_, err := e.pool.Exec(ctx, `INSERT INTO workers (id, pubkey, public_base) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET pubkey = excluded.pubkey, public_base = excluded.public_base, enrolled_at = now()`,
		id, pubkey, publicBase)
	return err
}

func (e pgEnrollments) PubKey(ctx context.Context, id string) (string, error) {
	var key string
	err := e.pool.QueryRow(ctx, "SELECT pubkey FROM workers WHERE id = $1", id).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return key, err
}

func (e pgEnrollments) SetPublicBase(ctx context.Context, id, publicBase string) error {
	_, err := e.pool.Exec(ctx, "UPDATE workers SET public_base = $2 WHERE id = $1", id, publicBase)
	return err
}

func (e pgEnrollments) SetCertNotAfter(ctx context.Context, id string, notAfter int64) error {
	_, err := e.pool.Exec(ctx, "UPDATE workers SET cert_not_after = $2 WHERE id = $1", id, notAfter)
	return err
}

func (e pgEnrollments) Forget(ctx context.Context, id string) error {
	_, err := e.pool.Exec(ctx, "DELETE FROM workers WHERE id = $1", id)
	return err
}

func (e pgEnrollments) AddToken(ctx context.Context, hash string, expires time.Time) error {
	_, err := e.pool.Exec(ctx, "INSERT INTO worker_enrollment_tokens (hash, expires_at) VALUES ($1, $2)", hash, expires)
	return err
}

func (e pgEnrollments) SpendToken(ctx context.Context, hash, workerID string) (bool, error) {
	tag, err := e.pool.Exec(ctx, `UPDATE worker_enrollment_tokens SET used_at = now(), used_by = $2
		WHERE hash = $1 AND used_at IS NULL AND expires_at > now()`, hash, workerID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// memoryEnrollments forgets everything on restart: for tests.
type memoryEnrollments struct {
	mu     sync.Mutex
	keys   map[string]string
	tokens map[string]time.Time
}

func NewMemoryEnrollments() Enrollments {
	return &memoryEnrollments{keys: map[string]string{}, tokens: map[string]time.Time{}}
}

func (e *memoryEnrollments) AddToken(_ context.Context, hash string, expires time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tokens[hash] = expires
	return nil
}

func (e *memoryEnrollments) SpendToken(_ context.Context, hash, _ string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	expires, ok := e.tokens[hash]
	delete(e.tokens, hash)
	return ok && time.Now().Before(expires), nil
}

func (e *memoryEnrollments) Enroll(_ context.Context, id, pubkey, _ string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.keys[id] = pubkey
	return nil
}

func (e *memoryEnrollments) PubKey(_ context.Context, id string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.keys[id], nil
}

func (e *memoryEnrollments) SetPublicBase(context.Context, string, string) error { return nil }

func (e *memoryEnrollments) SetCertNotAfter(context.Context, string, int64) error { return nil }

func (e *memoryEnrollments) Forget(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.keys, id)
	return nil
}
