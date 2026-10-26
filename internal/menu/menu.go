// Package menu serves categories and dishes.
package menu

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

type Category struct {
	ID   uuid.UUID
	Name i18n.Text
}

type Dish struct {
	ID          uuid.UUID
	CategoryID  uuid.UUID
	Name        i18n.Text
	Description i18n.Text
	Price       int64 // minor units
	PrepMinutes *int
	ImagePath   string // relative to the media dir; empty when none
	Tags        []string
	Available   bool
}

type Menu struct {
	Categories []Category
	Dishes     []Dish
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// GuestMenu returns what a guest may see, in display order. Unavailable
// dishes are included so the screen can show them as "not available now".
func (s *Service) GuestMenu(ctx context.Context, restaurantID uuid.UUID) (Menu, error) {
	cats, err := s.store.Q().ListActiveCategories(ctx, restaurantID)
	if err != nil {
		return Menu{}, fmt.Errorf("menu: list categories: %w", err)
	}
	rows, err := s.store.Q().ListMenuDishes(ctx, restaurantID)
	if err != nil {
		return Menu{}, fmt.Errorf("menu: list dishes: %w", err)
	}

	m := Menu{
		Categories: make([]Category, 0, len(cats)),
		Dishes:     make([]Dish, 0, len(rows)),
	}
	for _, c := range cats {
		m.Categories = append(m.Categories, Category{ID: c.ID, Name: c.Name})
	}
	for _, r := range rows {
		d := Dish{
			ID:          r.ID,
			CategoryID:  r.CategoryID,
			Name:        r.Name,
			Description: r.Description,
			Price:       r.Price,
			Tags:        r.Tags,
			Available:   r.IsAvailable,
		}
		if r.PrepMinutes != nil {
			v := int(*r.PrepMinutes)
			d.PrepMinutes = &v
		}
		if r.ImagePath != nil {
			d.ImagePath = *r.ImagePath
		}
		m.Dishes = append(m.Dishes, d)
	}
	return m, nil
}
