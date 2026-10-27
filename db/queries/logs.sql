-- Journals for the admin panel (TZ 5.3.6). Each list pages backwards from
-- an id, newest first.

-- name: InsertError :exec
INSERT INTO error_log (restaurant_id, source, code, message, robot_id, trip_id, order_id)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListErrors :many
SELECT e.*, COALESCE(r.name, '')::text AS robot_name
FROM error_log e
LEFT JOIN robots r ON r.id = e.robot_id
WHERE e.restaurant_id = sqlc.arg(restaurant_id)
  AND (sqlc.narg(before)::bigint IS NULL OR e.id < sqlc.narg(before))
ORDER BY e.id DESC
LIMIT sqlc.arg(max_rows);

-- name: ListAuditEntries :many
SELECT a.*, COALESCE(u.name, d.name, '')::text AS actor_name
FROM audit_log a
LEFT JOIN users u ON u.id = a.user_id
LEFT JOIN devices d ON d.id = a.device_id
WHERE a.restaurant_id = sqlc.arg(restaurant_id)
  AND (sqlc.narg(before)::bigint IS NULL OR a.id < sqlc.narg(before))
ORDER BY a.id DESC
LIMIT sqlc.arg(max_rows);

-- name: ListHandoverEntries :many
SELECT h.id, h.result, h.tray, h.created_at, h.order_id, t.number AS table_number,
       o.number AS order_number, COALESCE(dv.name, '')::text AS device_name, r.name AS robot_name
FROM handover_log h
JOIN dining_tables t ON t.id = h.table_id
JOIN trips tr ON tr.id = h.trip_id
JOIN robots r ON r.id = tr.robot_id
LEFT JOIN orders o ON o.id = h.order_id
LEFT JOIN devices dv ON dv.id = h.device_id
WHERE h.restaurant_id = sqlc.arg(restaurant_id)
  AND (sqlc.narg(before)::bigint IS NULL OR h.id < sqlc.narg(before))
ORDER BY h.id DESC
LIMIT sqlc.arg(max_rows);
