-- name: ListActiveTables :many
SELECT id, number, name, seats
FROM dining_tables
WHERE restaurant_id = $1 AND is_active
ORDER BY number;
