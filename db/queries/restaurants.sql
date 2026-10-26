-- name: ListRestaurants :many
SELECT * FROM restaurants
ORDER BY created_at
LIMIT $1;

-- name: GetRestaurant :one
SELECT * FROM restaurants WHERE id = $1;
