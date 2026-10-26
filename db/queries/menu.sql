-- name: ListActiveCategories :many
SELECT id, name, sort_order
FROM menu_categories
WHERE restaurant_id = $1 AND is_active
ORDER BY sort_order, id;

-- name: ListMenuDishes :many
-- Dishes guests can see: active dishes in active categories, including
-- ones that are temporarily unavailable.
SELECT d.id, d.category_id, d.name, d.description, d.price, d.prep_minutes,
       d.image_path, d.tags, d.is_available
FROM dishes d
JOIN menu_categories c ON c.id = d.category_id
WHERE d.restaurant_id = $1 AND d.is_active AND c.is_active
ORDER BY c.sort_order, d.sort_order, d.id;

-- name: ListDishesForOrder :many
SELECT id, name, price, is_available, is_active
FROM dishes
WHERE restaurant_id = $1 AND id = ANY (sqlc.arg(ids)::uuid[]);
