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

-- name: ListAllCategories :many
-- The admin sees every category, including removed ones.
SELECT * FROM menu_categories
WHERE restaurant_id = $1
ORDER BY sort_order, id;

-- name: ListAllDishes :many
SELECT * FROM dishes
WHERE restaurant_id = $1
ORDER BY sort_order, id;

-- name: GetCategory :one
SELECT * FROM menu_categories WHERE restaurant_id = $1 AND id = $2;

-- name: InsertCategory :one
-- New categories go last.
INSERT INTO menu_categories (id, restaurant_id, name, sort_order, is_active)
VALUES ($1, $2, $3,
        (SELECT COALESCE(max(sort_order), 0) + 10 FROM menu_categories WHERE restaurant_id = $2),
        $4)
RETURNING *;

-- name: UpdateCategory :one
UPDATE menu_categories SET name = $3, is_active = $4, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: SetCategorySortOrder :execrows
UPDATE menu_categories SET sort_order = $3, updated_at = now()
WHERE restaurant_id = $1 AND id = $2;

-- name: GetDish :one
SELECT * FROM dishes WHERE restaurant_id = $1 AND id = $2;

-- name: InsertDish :one
-- New dishes go last in their category.
INSERT INTO dishes (id, restaurant_id, category_id, name, description, price, prep_minutes, tags,
                    is_available, is_active, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
        (SELECT COALESCE(max(sort_order), 0) + 10 FROM dishes WHERE restaurant_id = $2 AND category_id = $3))
RETURNING *;

-- name: UpdateDish :one
UPDATE dishes SET
  category_id = $3, name = $4, description = $5, price = $6, prep_minutes = $7, tags = $8,
  is_available = $9, is_active = $10, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: SetDishAvailable :one
UPDATE dishes SET is_available = $3, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: SetDishImage :one
UPDATE dishes SET image_path = $3, updated_at = now()
WHERE restaurant_id = $1 AND id = $2
RETURNING *;

-- name: SetDishSortOrder :execrows
UPDATE dishes SET sort_order = $3, updated_at = now()
WHERE restaurant_id = $1 AND id = $2;
