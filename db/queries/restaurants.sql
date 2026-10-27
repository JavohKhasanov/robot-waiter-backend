-- name: ListRestaurants :many
SELECT * FROM restaurants
ORDER BY created_at
LIMIT $1;

-- name: GetRestaurant :one
SELECT * FROM restaurants WHERE id = $1;

-- name: UpdateRestaurant :one
UPDATE restaurants SET name = $2, settings = $3, updated_at = now()
WHERE id = $1
RETURNING *;
