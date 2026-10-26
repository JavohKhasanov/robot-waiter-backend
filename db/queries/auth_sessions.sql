-- name: InsertSession :exec
INSERT INTO auth_sessions (id, user_id, family_id, refresh_hash, expires_at, ip, user_agent)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetSessionByHashForUpdate :one
SELECT * FROM auth_sessions WHERE refresh_hash = $1 FOR UPDATE;

-- Times come from the service clock so expiry and the rotation grace
-- window are measured on one clock.

-- name: RevokeSession :exec
UPDATE auth_sessions SET revoked_at = sqlc.arg(revoked_at), replaced_by = sqlc.narg(replaced_by)
WHERE id = sqlc.arg(id) AND revoked_at IS NULL;

-- name: RevokeSessionFamily :execrows
UPDATE auth_sessions SET revoked_at = sqlc.arg(revoked_at)
WHERE family_id = sqlc.arg(family_id) AND revoked_at IS NULL;

-- name: RevokeUserSessions :execrows
UPDATE auth_sessions SET revoked_at = now()
WHERE user_id = $1 AND revoked_at IS NULL;
