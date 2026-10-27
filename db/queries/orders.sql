-- name: GetOrderByIdempotencyKey :one
SELECT * FROM orders
WHERE restaurant_id = $1 AND idempotency_key = $2;

-- name: GetOrderForUpdate :one
-- Row lock: every change to an order goes through this inside a transaction.
SELECT * FROM orders
WHERE restaurant_id = $1 AND id = $2
FOR UPDATE;

-- name: GetOrderView :one
SELECT sqlc.embed(o), t.number AS table_number, t.name AS table_name
FROM orders o
JOIN dining_tables t ON t.id = o.table_id
WHERE o.restaurant_id = $1 AND o.id = $2;

-- name: ListOrderViewsByStatus :many
SELECT sqlc.embed(o), t.number AS table_number, t.name AS table_name
FROM orders o
JOIN dining_tables t ON t.id = o.table_id
WHERE o.restaurant_id = $1 AND o.status = ANY (sqlc.arg(statuses)::text[])
ORDER BY o.created_at, o.number;

-- name: NextOrderNumber :one
INSERT INTO order_number_counters (restaurant_id, business_date, last_number)
VALUES ($1, $2, 1)
ON CONFLICT (restaurant_id, business_date)
DO UPDATE SET last_number = order_number_counters.last_number + 1
RETURNING last_number;

-- name: InsertOrder :exec
INSERT INTO orders (id, restaurant_id, business_date, number, table_id, status,
                    currency, total, guest_locale, note, idempotency_key, request_hash)
VALUES ($1, $2, $3, $4, $5, 'new', $6, $7, $8, $9, $10, $11);

-- name: InsertOrderItem :exec
INSERT INTO order_items (id, order_id, dish_id, position, name_snapshot, unit_price, quantity, note)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: UpdateOrderState :exec
-- One call per changing transaction: bumps version exactly once.
UPDATE orders SET
  status = sqlc.arg(status),
  version = version + 1,
  cancel_reason = COALESCE(sqlc.narg(cancel_reason), cancel_reason),
  closed_at = CASE WHEN sqlc.arg(status) IN ('closed', 'cancelled') THEN now() ELSE closed_at END,
  updated_at = now()
WHERE restaurant_id = sqlc.arg(restaurant_id) AND id = sqlc.arg(id);

-- name: InsertStatusHistory :exec
INSERT INTO order_status_history (order_id, from_status, to_status, actor_type, actor_id, reason)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListOrderStatusHistory :many
SELECT * FROM order_status_history WHERE order_id = $1 ORDER BY id;

-- name: ListOrderItems :many
SELECT * FROM order_items WHERE order_id = $1 ORDER BY position;

-- name: ListItemsForOrders :many
SELECT * FROM order_items
WHERE order_id = ANY (sqlc.arg(order_ids)::uuid[])
ORDER BY order_id, position;

-- name: SetItemReadyAt :execrows
-- Only touches items whose state actually changes; 0 rows means no-op.
UPDATE order_items SET ready_at = sqlc.narg(ready_at)
WHERE order_id = sqlc.arg(order_id) AND id = sqlc.arg(id)
  AND (ready_at IS NULL) = (sqlc.narg(ready_at)::timestamptz IS NOT NULL);

-- name: SetAllItemsReady :execrows
UPDATE order_items SET ready_at = $2
WHERE order_id = $1 AND ready_at IS NULL;

-- name: ListOrderViewsForDay :many
-- One business day's orders for the admin, newest first; no statuses
-- means all of them.
SELECT sqlc.embed(o), t.number AS table_number, t.name AS table_name
FROM orders o
JOIN dining_tables t ON t.id = o.table_id
WHERE o.restaurant_id = sqlc.arg(restaurant_id) AND o.business_date = sqlc.arg(business_date)
  AND (cardinality(sqlc.arg(statuses)::text[]) = 0 OR o.status = ANY (sqlc.arg(statuses)::text[]))
ORDER BY o.number DESC;

-- name: ListOrderHistoryWithActors :many
-- Status history with the name of whoever made each change.
SELECT h.id, h.from_status, h.to_status, h.actor_type, h.actor_id, h.reason, h.created_at,
       COALESCE(u.name, d.name, '')::text AS actor_name
FROM order_status_history h
LEFT JOIN users u ON h.actor_type = 'staff' AND u.id = h.actor_id
LEFT JOIN devices d ON h.actor_type = 'guest' AND d.id = h.actor_id
WHERE h.order_id = $1
ORDER BY h.id;
