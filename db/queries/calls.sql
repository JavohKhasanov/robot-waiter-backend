-- name: GetTableByCallToken :one
SELECT id, restaurant_id, number, name, robot_point_id
FROM dining_tables
WHERE call_token = $1 AND is_active;

-- name: SetTableCallToken :execrows
UPDATE dining_tables SET call_token = sqlc.arg(call_token), updated_at = now()
WHERE restaurant_id = sqlc.arg(restaurant_id) AND id = sqlc.arg(id);

-- name: ListTablesWithoutCallToken :many
SELECT id FROM dining_tables WHERE restaurant_id = $1 AND call_token IS NULL;

-- name: InsertCall :exec
-- created_at comes from the service's clock, like every time the
-- dispatcher compares it with.
INSERT INTO table_calls (id, restaurant_id, table_id, source, status, robot_id, move_ref, created_by, sent_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetCall :one
SELECT c.*, t.number AS table_number, t.name AS table_name, t.robot_point_id, r.name AS robot_name
FROM table_calls c
JOIN dining_tables t ON t.id = c.table_id
LEFT JOIN robots r ON r.id = c.robot_id
WHERE c.restaurant_id = $1 AND c.id = $2;

-- name: LockCall :one
SELECT * FROM table_calls WHERE restaurant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetOpenCallIDForTable :one
SELECT id FROM table_calls WHERE table_id = $1 AND status IN ('waiting', 'sent', 'arrived');

-- name: GetOpenCallIDForRobot :one
SELECT id FROM table_calls WHERE robot_id = $1 AND status IN ('sent', 'arrived');

-- name: GetLastCallForTable :one
SELECT id, source, status, finished_at, created_at FROM table_calls WHERE table_id = $1 ORDER BY created_at DESC LIMIT 1;

-- name: ListOpenCalls :many
-- Open calls of every restaurant, oldest first: the dispatcher's work.
SELECT c.id, c.restaurant_id FROM table_calls c
WHERE c.status IN ('waiting', 'sent', 'arrived')
ORDER BY c.created_at;

-- name: ListRestaurantOpenCalls :many
SELECT c.id FROM table_calls c
WHERE c.restaurant_id = $1 AND c.status IN ('waiting', 'sent', 'arrived')
ORDER BY c.created_at;

-- name: UpdateCall :exec
UPDATE table_calls SET status = $3, version = version + 1, robot_id = $4, move_ref = $5, leave_at = $6,
  failure = $7, sent_at = $8, arrived_at = $9, finished_at = $10
WHERE restaurant_id = $1 AND id = $2;
