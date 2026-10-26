-- name: GetUserByLogin :one
SELECT * FROM users WHERE restaurant_id = $1 AND login = $2;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: UpsertUser :one
-- Used by seed and the admin CLI: creates or resets a user by login.
INSERT INTO users (id, restaurant_id, name, login, password_hash, role, is_active)
VALUES ($1, $2, $3, $4, $5, $6, true)
ON CONFLICT (restaurant_id, login) DO UPDATE SET
  name = EXCLUDED.name,
  password_hash = EXCLUDED.password_hash,
  role = EXCLUDED.role,
  is_active = true,
  updated_at = now()
RETURNING *;

-- name: SetUserActive :execrows
UPDATE users SET is_active = $3, updated_at = now()
WHERE restaurant_id = $1 AND login = $2;

-- name: TouchUserLogin :exec
UPDATE users SET last_login_at = now() WHERE id = $1;
