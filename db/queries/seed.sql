-- Demo data loader (cmd/seed). Upserts by id so seeding is repeatable.

-- name: UpsertRestaurant :exec
INSERT INTO restaurants (id, name, currency, timezone, default_locale, locales, settings)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (id) DO UPDATE SET
  name = EXCLUDED.name,
  currency = EXCLUDED.currency,
  timezone = EXCLUDED.timezone,
  default_locale = EXCLUDED.default_locale,
  locales = EXCLUDED.locales,
  settings = EXCLUDED.settings,
  updated_at = now();

-- name: UpsertCategory :exec
INSERT INTO menu_categories (id, restaurant_id, name, sort_order, is_active)
VALUES ($1, $2, $3, $4, true)
ON CONFLICT (id) DO UPDATE SET
  name = EXCLUDED.name,
  sort_order = EXCLUDED.sort_order,
  is_active = true,
  updated_at = now();

-- name: DeactivateCategoriesExcept :exec
UPDATE menu_categories SET is_active = false, updated_at = now()
WHERE restaurant_id = $1 AND NOT (id = ANY (sqlc.arg(keep_ids)::uuid[]));

-- name: UpsertDish :exec
INSERT INTO dishes (id, restaurant_id, category_id, name, description, price,
                    prep_minutes, image_path, tags, is_available, is_active, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, true, $11)
ON CONFLICT (id) DO UPDATE SET
  category_id = EXCLUDED.category_id,
  name = EXCLUDED.name,
  description = EXCLUDED.description,
  price = EXCLUDED.price,
  prep_minutes = EXCLUDED.prep_minutes,
  image_path = EXCLUDED.image_path,
  tags = EXCLUDED.tags,
  is_available = EXCLUDED.is_available,
  is_active = true,
  sort_order = EXCLUDED.sort_order,
  updated_at = now();

-- name: DeactivateDishesExcept :exec
UPDATE dishes SET is_active = false, updated_at = now()
WHERE restaurant_id = $1 AND NOT (id = ANY (sqlc.arg(keep_ids)::uuid[]));

-- name: UpsertTable :exec
INSERT INTO dining_tables (id, restaurant_id, number, name, seats, is_active)
VALUES ($1, $2, $3, $4, $5, true)
ON CONFLICT (id) DO UPDATE SET
  number = EXCLUDED.number,
  name = EXCLUDED.name,
  seats = EXCLUDED.seats,
  is_active = true,
  updated_at = now();

-- name: DeactivateTablesExcept :exec
UPDATE dining_tables SET is_active = false, updated_at = now()
WHERE restaurant_id = $1 AND NOT (id = ANY (sqlc.arg(keep_ids)::uuid[]));

-- name: DeleteDomainEvents :exec
DELETE FROM domain_events WHERE restaurant_id = $1;

-- name: DeleteOrderStatusHistory :exec
DELETE FROM order_status_history h USING orders o
WHERE h.order_id = o.id AND o.restaurant_id = $1;

-- name: DeleteOrderItems :exec
DELETE FROM order_items i USING orders o
WHERE i.order_id = o.id AND o.restaurant_id = $1;

-- name: DeleteOrders :exec
DELETE FROM orders WHERE restaurant_id = $1;

-- name: DeleteOrderCounters :exec
DELETE FROM order_number_counters WHERE restaurant_id = $1;

-- name: DeleteHandovers :exec
DELETE FROM handover_log WHERE restaurant_id = $1;

-- name: DeleteTripSlots :exec
DELETE FROM trip_slots s USING trips t
WHERE s.trip_id = t.id AND t.restaurant_id = $1;

-- name: DeleteTripStops :exec
DELETE FROM trip_stops s USING trips t
WHERE s.trip_id = t.id AND t.restaurant_id = $1;

-- name: DeleteTrips :exec
DELETE FROM trips WHERE restaurant_id = $1;

-- name: SetTablePointIfUnset :exec
-- The demo robot's points never replace a mapping made for a real robot.
UPDATE dining_tables SET robot_point_id = $3, updated_at = now()
WHERE restaurant_id = $1 AND number = $2 AND robot_point_id IS NULL;
