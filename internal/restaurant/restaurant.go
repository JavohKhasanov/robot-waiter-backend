// Package restaurant owns restaurant-wide settings: currency, timezone,
// languages and operating thresholds.
package restaurant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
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
	dayStart         time.Duration
}

// BusinessDate returns the business day t belongs to, as a UTC midnight
// date. A restaurant open past midnight keeps one day until DayStartsAt.
func (r Restaurant) BusinessDate(t time.Time) time.Time {
	y, m, d := t.In(r.Location).Add(-r.dayStart).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// DayStart is the moment business day d (a date) begins, in the
// restaurant's time zone.
func (r Restaurant) DayStart(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, r.Location).Add(r.dayStart)
}

// Locale returns l if the restaurant offers it, otherwise the default.
func (r Restaurant) Locale(l string) string {
	for _, have := range r.Locales {
		if have == l {
			return l
		}
	}
	return r.DefaultLocale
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
	// HandoverTimeoutSeconds is how long a robot waits at a table for the
	// guest to take the order before marking it not received.
	HandoverTimeoutSeconds int `json:"handover_timeout_seconds"`
	// KitchenSound turns the board's new-order chime on.
	KitchenSound bool `json:"kitchen_sound"`
}

func DefaultSettings() Settings {
	return Settings{
		DayStartsAt:        "04:00",
		KitchenWarnMinutes: 10,
		KitchenLateMinutes: 20,
		GuestIdleSeconds:   120,
		// One table's wait; the guest may be away or busy.
		HandoverTimeoutSeconds: 120,
		KitchenSound:           true,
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
	return fromRow(rows[0])
}

// Get returns the restaurant a signed-in user or paired device belongs to.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Restaurant, error) {
	row, err := s.store.Q().GetRestaurant(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Restaurant{}, apperr.NotFound("restaurant_not_found", "restaurant not found")
	}
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: get %s: %w", id, err)
	}
	return fromRow(row)
}

func fromRow(r dbq.Restaurant) (Restaurant, error) {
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
	dayStart, err := parseClock(settings.DayStartsAt)
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: day_starts_at: %w", err)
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
		dayStart:         dayStart,
	}, nil
}

// parseClock reads "HH:MM" as a duration since midnight.
func parseClock(s string) (time.Duration, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("want HH:MM, got %q", s)
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, nil
}

// UpdateSettings renames the restaurant and replaces its operating
// settings (TZ 5.3.7).
func (s *Service) UpdateSettings(ctx context.Context, by audit.By, name string, in Settings) (Restaurant, error) {
	name = strings.TrimSpace(name)
	problems := map[string]string{}
	if name == "" || utf8.RuneCountInString(name) > 80 {
		problems["name"] = "1-80 characters"
	}
	if _, err := parseClock(in.DayStartsAt); err != nil {
		problems["day_starts_at"] = "HH:MM"
	}
	between := func(field string, v, lo, hi int) {
		if v < lo || v > hi {
			problems[field] = fmt.Sprintf("must be %d-%d", lo, hi)
		}
	}
	between("kitchen_warn_minutes", in.KitchenWarnMinutes, 1, 120)
	between("kitchen_late_minutes", in.KitchenLateMinutes, 2, 240)
	if in.KitchenLateMinutes <= in.KitchenWarnMinutes {
		problems["kitchen_late_minutes"] = "must be more than the warning time"
	}
	between("guest_idle_seconds", in.GuestIdleSeconds, 30, 1800)
	between("handover_timeout_seconds", in.HandoverTimeoutSeconds, 30, 900)
	if len(problems) > 0 {
		return Restaurant{}, apperr.Validation(problems)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return Restaurant{}, fmt.Errorf("restaurant: encode settings: %w", err)
	}
	var out Restaurant
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		prev, err := q.GetRestaurant(ctx, by.RestaurantID)
		if err != nil {
			return fmt.Errorf("restaurant: get: %w", err)
		}
		old, err := fromRow(prev)
		if err != nil {
			return err
		}
		row, err := q.UpdateRestaurant(ctx, dbq.UpdateRestaurantParams{ID: by.RestaurantID, Name: name, Settings: raw})
		if err != nil {
			return fmt.Errorf("restaurant: update: %w", err)
		}
		if out, err = fromRow(row); err != nil {
			return err
		}
		return audit.Record(ctx, q, by.Entry(audit.SettingsSaved, "restaurant", by.RestaurantID.String(),
			map[string]any{"name": old.Name, "settings": old.Settings}, map[string]any{"name": name, "settings": in}))
	})
	return out, err
}
