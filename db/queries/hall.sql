-- name: ListHallOrders :many
-- Orders of the business day that say something about their table: open
-- ones, and those delivered or not received since served_since.
SELECT o.id, o.table_id, o.number, o.status, o.updated_at
FROM orders o
WHERE o.restaurant_id = sqlc.arg(restaurant_id) AND o.business_date = sqlc.arg(business_date)
  AND (o.status NOT IN ('delivered', 'not_received', 'closed', 'cancelled')
       OR (o.status IN ('delivered', 'not_received') AND o.updated_at >= sqlc.arg(served_since)))
ORDER BY o.created_at;

-- name: ListHallStops :many
-- Tables a robot is heading to or standing at on an active trip.
SELECT s.table_id, s.status, r.name AS robot_name
FROM trip_stops s
JOIN trips t ON t.id = s.trip_id
JOIN robots r ON r.id = t.robot_id
WHERE t.restaurant_id = $1 AND t.status IN ('loading', 'delivering')
  AND s.status IN ('pending', 'starting', 'moving', 'arrived');

-- name: ListHallCalls :many
-- Tables a robot was called to and has not left yet.
SELECT c.id, c.table_id, c.status, c.created_at, COALESCE(r.name, '') AS robot_name
FROM table_calls c
LEFT JOIN robots r ON r.id = c.robot_id
WHERE c.restaurant_id = $1 AND c.status IN ('waiting', 'sent', 'arrived');
