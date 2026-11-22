-- One-shot enrollment tokens, minted by cmd/worker-token. Only the hash is
-- kept; a token enrolls one worker once, before it expires.
CREATE TABLE worker_enrollment_tokens (
    hash       text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    used_by    text
);
