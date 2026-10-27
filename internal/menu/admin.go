package menu

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

// The admin side of the menu (TZ 5.3.1): every category and dish, removed
// ones included, and the changes to them. Nothing is deleted: a removed
// dish stays for the orders that name it.

// Tags the guest screen knows how to show.
var KnownTags = []string{"signature", "spicy", "vegetarian", "new"}

const (
	maxNameLen        = 80
	maxDescriptionLen = 400
	maxPrice          = 1_000_000_000_000 // minor units; far above any dish
	maxPrepMinutes    = 240
)

type AdminCategory struct {
	ID        uuid.UUID
	Name      i18n.Text
	SortOrder int
	Active    bool
}

type AdminDish struct {
	ID          uuid.UUID
	CategoryID  uuid.UUID
	Name        i18n.Text
	Description i18n.Text
	Price       int64
	PrepMinutes *int
	ImagePath   string
	Tags        []string
	Available   bool
	Active      bool
	SortOrder   int
}

type CategoryInput struct {
	Name   i18n.Text
	Active bool
}

type DishInput struct {
	CategoryID  uuid.UUID
	Name        i18n.Text
	Description i18n.Text
	Price       int64
	PrepMinutes *int
	Tags        []string
	Available   bool
	Active      bool
}

func (s *Service) AdminMenu(ctx context.Context, restaurantID uuid.UUID) ([]AdminCategory, []AdminDish, error) {
	cats, err := s.store.Q().ListAllCategories(ctx, restaurantID)
	if err != nil {
		return nil, nil, fmt.Errorf("menu: list categories: %w", err)
	}
	dishes, err := s.store.Q().ListAllDishes(ctx, restaurantID)
	if err != nil {
		return nil, nil, fmt.Errorf("menu: list dishes: %w", err)
	}
	outC := make([]AdminCategory, 0, len(cats))
	for _, c := range cats {
		outC = append(outC, adminCategory(c))
	}
	outD := make([]AdminDish, 0, len(dishes))
	for _, d := range dishes {
		outD = append(outD, adminDish(d))
	}
	return outC, outD, nil
}

// SaveCategory creates a category (id nil) or changes one.
func (s *Service) SaveCategory(ctx context.Context, by audit.By, r restaurant.Restaurant, id *uuid.UUID, in CategoryInput) (AdminCategory, error) {
	in.Name = in.Name.Clean(r.Locales)
	if msg := checkText(in.Name, r.DefaultLocale, maxNameLen, true); msg != "" {
		return AdminCategory{}, apperr.Validation(map[string]string{"name": msg})
	}
	var out AdminCategory
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		var (
			old any
			row dbq.MenuCategory
			err error
		)
		if id == nil {
			row, err = q.InsertCategory(ctx, dbq.InsertCategoryParams{ID: uuid.Must(uuid.NewV7()), RestaurantID: r.ID, Name: in.Name, IsActive: in.Active})
		} else {
			prev, gerr := q.GetCategory(ctx, dbq.GetCategoryParams{RestaurantID: r.ID, ID: *id})
			if errors.Is(gerr, pgx.ErrNoRows) {
				return apperr.NotFound("category_not_found", "category not found")
			}
			if gerr != nil {
				return fmt.Errorf("menu: get category: %w", gerr)
			}
			old = adminCategory(prev)
			row, err = q.UpdateCategory(ctx, dbq.UpdateCategoryParams{RestaurantID: r.ID, ID: *id, Name: in.Name, IsActive: in.Active})
		}
		if err != nil {
			return fmt.Errorf("menu: save category: %w", err)
		}
		out = adminCategory(row)
		return audit.Record(ctx, q, by.Entry(audit.CategorySaved, "category", row.ID.String(), old, out))
	})
	return out, err
}

// SaveDish creates a dish (id nil) or changes one.
func (s *Service) SaveDish(ctx context.Context, by audit.By, r restaurant.Restaurant, id *uuid.UUID, in DishInput) (AdminDish, error) {
	in.Name = in.Name.Clean(r.Locales)
	in.Description = in.Description.Clean(r.Locales)
	in.Tags = cleanTags(in.Tags)
	problems := map[string]string{}
	if msg := checkText(in.Name, r.DefaultLocale, maxNameLen, true); msg != "" {
		problems["name"] = msg
	}
	if msg := checkText(in.Description, r.DefaultLocale, maxDescriptionLen, false); msg != "" {
		problems["description"] = msg
	}
	if in.Price < 0 || in.Price > maxPrice {
		problems["price"] = "must be zero or more"
	}
	if in.PrepMinutes != nil && (*in.PrepMinutes < 0 || *in.PrepMinutes > maxPrepMinutes) {
		problems["prep_minutes"] = fmt.Sprintf("must be 0-%d", maxPrepMinutes)
	}
	for _, t := range in.Tags {
		if !slices.Contains(KnownTags, t) {
			problems["tags"] = "unknown tag " + t
		}
	}
	if len(problems) > 0 {
		return AdminDish{}, apperr.Validation(problems)
	}

	var out AdminDish
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		if _, err := q.GetCategory(ctx, dbq.GetCategoryParams{RestaurantID: r.ID, ID: in.CategoryID}); errors.Is(err, pgx.ErrNoRows) {
			return apperr.Validation(map[string]string{"category_id": "unknown category"})
		} else if err != nil {
			return fmt.Errorf("menu: get category: %w", err)
		}
		var prep *int32
		if in.PrepMinutes != nil {
			v := int32(*in.PrepMinutes)
			prep = &v
		}
		var (
			old any
			row dbq.Dish
			err error
		)
		if id == nil {
			row, err = q.InsertDish(ctx, dbq.InsertDishParams{
				ID: uuid.Must(uuid.NewV7()), RestaurantID: r.ID, CategoryID: in.CategoryID, Name: in.Name,
				Description: in.Description, Price: in.Price, PrepMinutes: prep, Tags: in.Tags,
				IsAvailable: in.Available, IsActive: in.Active,
			})
		} else {
			prev, gerr := q.GetDish(ctx, dbq.GetDishParams{RestaurantID: r.ID, ID: *id})
			if errors.Is(gerr, pgx.ErrNoRows) {
				return apperr.NotFound("dish_not_found", "dish not found")
			}
			if gerr != nil {
				return fmt.Errorf("menu: get dish: %w", gerr)
			}
			old = adminDish(prev)
			row, err = q.UpdateDish(ctx, dbq.UpdateDishParams{
				RestaurantID: r.ID, ID: *id, CategoryID: in.CategoryID, Name: in.Name,
				Description: in.Description, Price: in.Price, PrepMinutes: prep, Tags: in.Tags,
				IsAvailable: in.Available, IsActive: in.Active,
			})
		}
		if err != nil {
			return fmt.Errorf("menu: save dish: %w", err)
		}
		out = adminDish(row)
		return audit.Record(ctx, q, by.Entry(audit.DishSaved, "dish", row.ID.String(), old, out))
	})
	return out, err
}

// SetAvailable marks a dish "not available now" or back. The guest screen
// still shows it, greyed out.
func (s *Service) SetAvailable(ctx context.Context, by audit.By, restaurantID, id uuid.UUID, available bool) (AdminDish, error) {
	var out AdminDish
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		row, err := q.SetDishAvailable(ctx, dbq.SetDishAvailableParams{RestaurantID: restaurantID, ID: id, IsAvailable: available})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("dish_not_found", "dish not found")
		}
		if err != nil {
			return fmt.Errorf("menu: set available: %w", err)
		}
		out = adminDish(row)
		return audit.Record(ctx, q, by.Entry(audit.DishAvailable, "dish", id.String(), nil, map[string]bool{"available": available}))
	})
	return out, err
}

// SetImage points a dish at a stored image and returns the path it had,
// so the caller can remove the old files.
func (s *Service) SetImage(ctx context.Context, by audit.By, restaurantID, id uuid.UUID, path string) (AdminDish, string, error) {
	var (
		out AdminDish
		old string
	)
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		prev, err := q.GetDish(ctx, dbq.GetDishParams{RestaurantID: restaurantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("dish_not_found", "dish not found")
		}
		if err != nil {
			return fmt.Errorf("menu: get dish: %w", err)
		}
		if prev.ImagePath != nil {
			old = *prev.ImagePath
		}
		row, err := q.SetDishImage(ctx, dbq.SetDishImageParams{RestaurantID: restaurantID, ID: id, ImagePath: &path})
		if err != nil {
			return fmt.Errorf("menu: set image: %w", err)
		}
		out = adminDish(row)
		return audit.Record(ctx, q, by.Entry(audit.DishImageSet, "dish", id.String(), map[string]string{"image": old}, map[string]string{"image": path}))
	})
	return out, old, err
}

// Reorder sets the display order of categories or of the dishes of one
// category: ids first to last.
func (s *Service) Reorder(ctx context.Context, by audit.By, restaurantID uuid.UUID, kind string, ids []uuid.UUID) error {
	if len(ids) == 0 || len(ids) > 500 {
		return apperr.Validation(map[string]string{"ids": "give 1-500 ids"})
	}
	return s.store.InTx(ctx, func(q *dbq.Queries) error {
		for i, id := range ids {
			var (
				n   int64
				err error
			)
			order := int32((i + 1) * 10)
			switch kind {
			case "categories":
				n, err = q.SetCategorySortOrder(ctx, dbq.SetCategorySortOrderParams{RestaurantID: restaurantID, ID: id, SortOrder: order})
			case "dishes":
				n, err = q.SetDishSortOrder(ctx, dbq.SetDishSortOrderParams{RestaurantID: restaurantID, ID: id, SortOrder: order})
			default:
				return apperr.Validation(map[string]string{"kind": "categories or dishes"})
			}
			if err != nil {
				return fmt.Errorf("menu: reorder: %w", err)
			}
			if n == 0 {
				return apperr.Validation(map[string]string{"ids": "unknown id " + id.String()})
			}
		}
		return audit.Record(ctx, q, by.Entry(audit.MenuReordered, kind, "", nil, ids))
	})
}

// checkText requires the default language when required and caps the
// length of every language.
func checkText(t i18n.Text, defaultLocale string, max int, required bool) string {
	if required && !t.Has(defaultLocale) {
		return "required in " + defaultLocale
	}
	for l, v := range t {
		if utf8.RuneCountInString(v) > max {
			return fmt.Sprintf("%s: at most %d characters", l, max)
		}
	}
	return ""
}

func cleanTags(tags []string) []string {
	out := []string{}
	for _, t := range tags {
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func adminCategory(c dbq.MenuCategory) AdminCategory {
	return AdminCategory{ID: c.ID, Name: c.Name, SortOrder: int(c.SortOrder), Active: c.IsActive}
}

func adminDish(d dbq.Dish) AdminDish {
	out := AdminDish{
		ID: d.ID, CategoryID: d.CategoryID, Name: d.Name, Description: d.Description, Price: d.Price,
		Tags: d.Tags, Available: d.IsAvailable, Active: d.IsActive, SortOrder: int(d.SortOrder),
	}
	if d.PrepMinutes != nil {
		v := int(*d.PrepMinutes)
		out.PrepMinutes = &v
	}
	if d.ImagePath != nil {
		out.ImagePath = *d.ImagePath
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	return out
}
