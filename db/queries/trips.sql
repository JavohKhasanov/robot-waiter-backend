-- name: InsertTrip :exec
INSERT INTO trips (id, restaurant_id, robot_id, status, created_by)
VALUES ($1, $2, $3, 'loading', $4);

-- name: GetTrip :one
SELECT * FROM trips WHERE restaurant_id = $1 AND id = $2;

-- name: GetTripForUpdate :one
SELECT * FROM trips WHERE restaurant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetActiveTripForRobot :one
SELECT * FROM trips
WHERE robot_id = $1 AND status IN ('loading', 'delivering', 'returning');

-- name: ListActiveTrips :many
SELECT * FROM trips
WHERE restaurant_id = $1 AND status IN ('loading', 'delivering', 'returning')
ORDER BY created_at;

-- name: ListRecentTrips :many
-- Active trips plus those finished since a time the service picks on its
-- own clock, for the kitchen board.
SELECT * FROM trips
WHERE restaurant_id = sqlc.arg(restaurant_id)
  AND (status IN ('loading', 'delivering', 'returning') OR finished_at > sqlc.arg(since))
ORDER BY created_at;

-- name: ListRunningTrips :many
-- Trips the runner drives, across restaurants.
SELECT * FROM trips WHERE status IN ('delivering', 'returning') ORDER BY created_at;

-- name: UpdateTrip :exec
-- One call per changing transaction: bumps version exactly once.
UPDATE trips SET
  status        = sqlc.arg(status),
  current_stop  = sqlc.narg(current_stop),
  home_move_ref = sqlc.narg(home_move_ref),
  failure       = COALESCE(sqlc.narg(failure), failure),
  loaded_by     = COALESCE(sqlc.narg(loaded_by), loaded_by),
  loaded_at     = COALESCE(sqlc.narg(loaded_at), loaded_at),
  dispatched_at = COALESCE(sqlc.narg(dispatched_at), dispatched_at),
  finished_at   = COALESCE(sqlc.narg(finished_at), finished_at),
  version       = version + 1,
  updated_at    = now()
WHERE id = sqlc.arg(id);

-- name: InsertTripStop :exec
INSERT INTO trip_stops (id, trip_id, position, table_id, point_id, status)
VALUES ($1, $2, $3, $4, $5, 'pending');

-- name: ListTripStops :many
SELECT * FROM trip_stops WHERE trip_id = $1 ORDER BY position;

-- name: UpdateTripStop :execrows
-- Guarded by the expected status, so a stale decision changes nothing.
UPDATE trip_stops SET
  status     = sqlc.arg(status),
  move_ref   = COALESCE(sqlc.narg(move_ref), move_ref),
  attempts   = COALESCE(sqlc.narg(attempts), attempts),
  arrived_at = COALESCE(sqlc.narg(arrived_at), arrived_at),
  done_at    = COALESCE(sqlc.narg(done_at), done_at)
WHERE id = sqlc.arg(id) AND status = sqlc.arg(expected_status);

-- name: InsertTripSlot :exec
INSERT INTO trip_slots (trip_id, tray, order_id, stop_id) VALUES ($1, $2, $3, $4);

-- name: ListTripSlots :many
SELECT s.trip_id, s.tray, s.order_id, s.stop_id, o.number AS order_number, o.status AS order_status
FROM trip_slots s
JOIN orders o ON o.id = s.order_id
WHERE s.trip_id = $1
ORDER BY s.tray;

-- name: InsertHandover :exec
INSERT INTO handover_log (restaurant_id, trip_id, stop_id, table_id, order_id, tray, result, device_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: CountHandovers :many
SELECT result, count(*)::int AS n FROM handover_log WHERE trip_id = $1 GROUP BY result;

-- name: GetOrderForTrip :one
-- Lock an order that is being put on a robot.
SELECT o.id, o.status, o.number, o.table_id, t.number AS table_number, t.robot_point_id
FROM orders o
JOIN dining_tables t ON t.id = o.table_id
WHERE o.restaurant_id = $1 AND o.id = $2
FOR UPDATE OF o;

-- name: ListOrderDeliveries :many
-- Every trip an order rode on: robot, tray and how its table stop went.
SELECT t.id AS trip_id, t.status AS trip_status, t.failure, t.dispatched_at, t.finished_at,
       r.name AS robot_name, s.tray, st.status AS stop_status, st.attempts, st.arrived_at, st.done_at
FROM trip_slots s
JOIN trips t ON t.id = s.trip_id
JOIN robots r ON r.id = t.robot_id
JOIN trip_stops st ON st.id = s.stop_id
WHERE t.restaurant_id = $1 AND s.order_id = $2
ORDER BY t.created_at;

-- name: ListOrderHandovers :many
-- Handover attempts for an order, and the table timeouts of its stops.
SELECT h.* FROM handover_log h
WHERE h.restaurant_id = sqlc.arg(restaurant_id)
  AND (h.order_id = sqlc.arg(order_id)
       OR h.stop_id IN (SELECT s.stop_id FROM trip_slots s WHERE s.order_id = sqlc.arg(order_id)))
ORDER BY h.id;

-- name: SetTripStopPosition :exec
UPDATE trip_stops SET position = $3 WHERE trip_id = $1 AND id = $2;
