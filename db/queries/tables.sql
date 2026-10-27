-- name: ListActiveTables :many
SELECT id, number, name, seats
FROM dining_tables
WHERE restaurant_id = $1 AND is_active
ORDER BY number;

-- name: GetActiveTable :one
SELECT id, number, name
FROM dining_tables
WHERE restaurant_id = $1 AND id = $2 AND is_active;

-- name: ListAllTables :many
SELECT * FROM dining_tables WHERE restaurant_id = $1 ORDER BY number;

-- name: GetTable :one
SELECT * FROM dining_tables WHERE restaurant_id = $1 AND id = $2;

-- name: InsertTable :one
INSERT INTO dining_tables (id, restaurant_id, number, name, seats, robot_point_id, is_active)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: UpdateTable :one
UPDATE dining_tables SET
  number = $3, name = $4, seats = $5, robot_point_id = $6, is_active = $7, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: RobotPointExists :one
-- Whether any robot of the restaurant has the point on its synced map.
SELECT EXISTS (
  SELECT 1 FROM robot_points p JOIN robots r ON r.id = p.robot_id
  WHERE r.restaurant_id = $1 AND p.point_id = $2
);

-- name: ListRestaurantPoints :many
-- Every synced point of every robot; tables go on points of robots in
-- service, and the rest still name the points tables already have.
SELECT r.id AS robot_id, r.name AS robot_name, r.is_active AS robot_active, p.point_id, p.name, p.kind
FROM robot_points p JOIN robots r ON r.id = p.robot_id
WHERE r.restaurant_id = $1
ORDER BY r.is_active DESC, r.name, p.name;
