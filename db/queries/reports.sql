-- Reports for the admin panel (TZ 5.3.5). Days are business days.

-- name: ReportDays :many
-- Per day: orders by outcome, takings, and the average time from order to
-- ready (cooking) and from ready to handed over (delivery).
SELECT o.business_date,
       count(*)::int AS orders,
       count(*) FILTER (WHERE o.status = 'cancelled')::int AS cancelled,
       count(*) FILTER (WHERE o.status IN ('delivered', 'closed'))::int AS delivered,
       count(*) FILTER (WHERE o.status = 'not_received')::int AS not_received,
       COALESCE(sum(o.total) FILTER (WHERE o.status <> 'cancelled'), 0)::bigint AS revenue,
       -- Averages are 0 when nothing was timed; the counts say how many were.
       count(rd.at)::int AS cooked,
       COALESCE(avg(EXTRACT(EPOCH FROM (rd.at - o.created_at))), 0)::float8 AS avg_cook_seconds,
       count(dl.at)::int AS handed_over,
       COALESCE(avg(EXTRACT(EPOCH FROM (dl.at - rd.at))), 0)::float8 AS avg_delivery_seconds
FROM orders o
LEFT JOIN LATERAL (
  SELECT min(h.created_at) AS at FROM order_status_history h WHERE h.order_id = o.id AND h.to_status = 'ready'
) rd ON true
LEFT JOIN LATERAL (
  SELECT min(h.created_at) AS at FROM order_status_history h WHERE h.order_id = o.id AND h.to_status = 'delivered'
) dl ON true
WHERE o.restaurant_id = sqlc.arg(restaurant_id)
  AND o.business_date BETWEEN sqlc.arg(date_from) AND sqlc.arg(date_to)
GROUP BY o.business_date
ORDER BY o.business_date;

-- name: ReportTopDishes :many
SELECT d.id, d.name, sum(i.quantity)::int AS quantity, sum(i.quantity * i.unit_price)::bigint AS revenue
FROM order_items i
JOIN orders o ON o.id = i.order_id
JOIN dishes d ON d.id = i.dish_id
WHERE o.restaurant_id = sqlc.arg(restaurant_id)
  AND o.business_date BETWEEN sqlc.arg(date_from) AND sqlc.arg(date_to)
  AND o.status <> 'cancelled'
GROUP BY d.id, d.name
ORDER BY quantity DESC, revenue DESC
LIMIT sqlc.arg(max_rows);

-- name: ReportRobots :many
-- Trips started in [since, until): outcomes, orders carried and the time
-- the robot spent out on them.
SELECT r.id, r.name,
       count(t.id)::int AS trips,
       count(t.id) FILTER (WHERE t.status = 'completed')::int AS completed,
       count(t.id) FILTER (WHERE t.status IN ('failed', 'cancelled'))::int AS failed,
       COALESCE((SELECT count(*) FROM trip_slots s JOIN trips tt ON tt.id = s.trip_id
                 WHERE tt.robot_id = r.id AND tt.created_at >= sqlc.arg(since) AND tt.created_at < sqlc.arg(until)), 0)::int AS orders,
       COALESCE(sum(EXTRACT(EPOCH FROM (t.finished_at - t.dispatched_at)))
                FILTER (WHERE t.finished_at IS NOT NULL AND t.dispatched_at IS NOT NULL), 0)::float8 AS busy_seconds
FROM robots r
LEFT JOIN trips t ON t.robot_id = r.id AND t.created_at >= sqlc.arg(since) AND t.created_at < sqlc.arg(until)
WHERE r.restaurant_id = sqlc.arg(restaurant_id)
GROUP BY r.id, r.name
ORDER BY r.name;
