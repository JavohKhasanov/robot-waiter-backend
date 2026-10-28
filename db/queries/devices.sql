-- name: InsertDevice :exec
INSERT INTO devices (id, restaurant_id, name, kind, key_hash, key_prefix, paired_by, robot_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: RevokeRobotDevices :many
UPDATE devices SET revoked_at = now()
WHERE restaurant_id = $1 AND robot_id = $2 AND kind = $3 AND revoked_at IS NULL
RETURNING id;

-- name: GetActiveDeviceByKeyHash :one
SELECT id, restaurant_id, name, kind, robot_id, last_seen_at
FROM devices
WHERE key_hash = $1 AND revoked_at IS NULL;

-- name: TouchDevice :exec
UPDATE devices SET last_seen_at = now() WHERE id = $1;

-- name: RevokeDevice :execrows
UPDATE devices SET revoked_at = now()
WHERE restaurant_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: ListDevices :many
SELECT d.id, d.name, d.kind, d.key_prefix, d.robot_id, r.name AS robot_name,
       d.last_seen_at, d.revoked_at, d.created_at
FROM devices d LEFT JOIN robots r ON r.id = d.robot_id
WHERE d.restaurant_id = $1
ORDER BY d.revoked_at IS NOT NULL, d.created_at DESC;
