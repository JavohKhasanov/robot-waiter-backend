-- name: InsertAudit :exec
INSERT INTO audit_log (restaurant_id, user_id, device_id, action, object_type, object_id, old_value, new_value, ip)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ListAudit :many
SELECT * FROM audit_log
WHERE restaurant_id = $1
ORDER BY id DESC
LIMIT $2;
