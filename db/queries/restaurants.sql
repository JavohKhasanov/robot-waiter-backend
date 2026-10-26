-- name: ListRestaurants :many
SELECT * FROM restaurants
ORDER BY created_at
LIMIT $1;
