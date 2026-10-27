-- name: UpsertRobot :one
INSERT INTO robots (id, restaurant_id, name, driver, address, serial, trays)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (restaurant_id, name) DO UPDATE SET
  driver = EXCLUDED.driver,
  address = EXCLUDED.address,
  serial = EXCLUDED.serial,
  trays = EXCLUDED.trays,
  is_active = true,
  updated_at = now()
RETURNING *;

-- name: ListRobots :many
SELECT * FROM robots WHERE restaurant_id = $1 AND is_active ORDER BY name;

-- name: ListAllActiveRobots :many
SELECT * FROM robots WHERE is_active ORDER BY created_at;

-- name: GetRobot :one
SELECT * FROM robots WHERE restaurant_id = $1 AND id = $2;

-- name: GetRobotByName :one
SELECT * FROM robots WHERE restaurant_id = $1 AND name = $2;

-- name: SetRobotRoutePoints :exec
UPDATE robots SET kitchen_point_id = $3, home_point_id = $4, updated_at = now()
WHERE restaurant_id = $1 AND id = $2;

-- name: DeactivateRobot :execrows
-- The robot leaves the fleet; its trips stay. UpsertRobot brings it back.
UPDATE robots SET is_active = false, updated_at = now()
WHERE restaurant_id = $1 AND id = $2 AND is_active;

-- name: SetRobotMap :exec
UPDATE robots SET map_id = $2, updated_at = now() WHERE id = $1;

-- name: DeleteRobotPoints :exec
DELETE FROM robot_points WHERE robot_id = $1;

-- name: InsertRobotPoint :exec
INSERT INTO robot_points (robot_id, point_id, name, kind, vendor_type, map_id, x, y, yaw)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: ListRobotPoints :many
SELECT * FROM robot_points WHERE robot_id = $1 ORDER BY kind, name;

-- name: SetTablePoint :execrows
UPDATE dining_tables SET robot_point_id = $3, updated_at = now()
WHERE restaurant_id = $1 AND number = $2;

-- name: SetDeviceRobot :exec
UPDATE devices SET robot_id = $3 WHERE restaurant_id = $1 AND id = $2;

-- name: ListTablePoints :many
SELECT number, robot_point_id FROM dining_tables
WHERE restaurant_id = $1 AND is_active
ORDER BY number;

-- name: UpdateRobot :one
UPDATE robots SET name = $3, address = $4, trays = $5, kitchen_point_id = $6, home_point_id = $7,
                  is_active = $8, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: ListAllRobots :many
-- The admin sees robots taken out of the fleet too.
SELECT * FROM robots WHERE restaurant_id = $1 ORDER BY is_active DESC, name;
