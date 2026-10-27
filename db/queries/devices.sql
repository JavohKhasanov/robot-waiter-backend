-- name: InsertDevice :exec
INSERT INTO devices (id, restaurant_id, name, kind, key_hash, key_prefix, paired_by)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: GetActiveDeviceByKeyHash :one
SELECT id, restaurant_id, name, kind, robot_id, last_seen_at
FROM devices
WHERE key_hash = $1 AND revoked_at IS NULL;

-- name: TouchDevice :exec
UPDATE devices SET last_seen_at = now() WHERE id = $1;

-- name: RevokeDevice :execrows
UPDATE devices SET revoked_at = now()
WHERE restaurant_id = $1 AND id = $2 AND revoked_at IS NULL;
