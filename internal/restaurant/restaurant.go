// Package restaurant owns restaurant-wide settings: currency, timezone,
// languages and operating thresholds.
package restaurant

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/money"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

type Restaurant struct {
	ID               uuid.UUID
	Name             string
	Currency         string
	CurrencyExponent int
	Location         *time.Location
	DefaultLocale    string
	Locales          []string
	Settings         Settings
}

// Settings are operating parameters stored as jsonb. Missing keys take the
// defaults below, so new settings need no migration.
type Settings struct {
	// DayStartsAt ("HH:MM", restaurant local time) splits business days.
	// Orders before it count toward the previous day's numbering.
	DayStartsAt        string `json:"day_starts_at"`
	KitchenWarnMinutes int    `json:"kitchen_warn_minutes"`
	KitchenLateMinutes int    `json:"kitchen_late_minutes"`
	GuestIdleSeconds   int    `json:"guest_idle_seconds"`
}

func DefaultSettings() Settings {
	return Settings{
		DayStartsAt:        "04:00",
		KitchenWarnMinutes: 10,
		KitchenLateMinutes: 20,
		GuestIdleSeconds:   120,
	}
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// Current returns the restaurant this installation serves. Each install
// serves one restaurant (TZ 1.3); a multi-restaurant install will resolve
// it per request instead, and callers already pass the id down explicitly.
func (s *Service) Current(ctx context.Context) (Restaurant, error) {
	rows, err := s.store.Q().ListRestaurants(ctx, 2)
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: list: %w", err)
	}
	switch len(rows) {
	case 0:
		return Restaurant{}, apperr.NotFound("restaurant_not_configured", "no restaurant is configured; run the seed or setup")
	case 1:
	default:
		return Restaurant{}, fmt.Errorf("restaurant: %d restaurants found, single-restaurant mode expects one", len(rows))
	}
	r := rows[0]

	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: timezone %q: %w", r.Timezone, err)
	}
	exp, err := money.Exponent(r.Currency)
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: %w", err)
	}
	settings := DefaultSettings()
	if err := json.Unmarshal(r.Settings, &settings); err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: settings: %w", err)
	}

	return Restaurant{
		ID:               r.ID,
		Name:             r.Name,
		Currency:         r.Currency,
		CurrencyExponent: exp,
		Location:         loc,
		DefaultLocale:    r.DefaultLocale,
		Locales:          r.Locales,
		Settings:         settings,
	}, nil
}
