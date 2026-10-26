package dbtest

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

// Prices of the seeded dishes, in minor units.
const (
	PlovPrice = int64(6_500_000)
	TeaPrice  = int64(1_200_000)
)

// Fixture is a minimal restaurant: one table (number 7), two available
// dishes and one sold out.
type Fixture struct {
	RestaurantID uuid.UUID
	Table        uuid.UUID
	Plov, Tea    uuid.UUID
	SoldOut      uuid.UUID
}

// Seed loads the fixture into store (Asia/Tashkent, UZS, day starts 04:00).
func Seed(t *testing.T, store *db.Store) Fixture {
	t.Helper()
	ctx := context.Background()
	f := Fixture{RestaurantID: uuid.New(), Table: uuid.New(), Plov: uuid.New(), Tea: uuid.New(), SoldOut: uuid.New()}
	cat := uuid.New()
	err := store.InTx(ctx, func(q *dbq.Queries) error {
		if err := q.UpsertRestaurant(ctx, dbq.UpsertRestaurantParams{
			ID: f.RestaurantID, Name: "Test", Currency: "UZS", Timezone: "Asia/Tashkent",
			DefaultLocale: "uz", Locales: []string{"uz", "ru"}, Settings: []byte(`{"day_starts_at":"04:00"}`),
		}); err != nil {
			return err
		}
		if err := q.UpsertCategory(ctx, dbq.UpsertCategoryParams{ID: cat, RestaurantID: f.RestaurantID, Name: i18n.Text{"uz": "Taomlar"}}); err != nil {
			return err
		}
		for _, d := range []struct {
			id        uuid.UUID
			name      string
			price     int64
			available bool
		}{{f.Plov, "Osh", PlovPrice, true}, {f.Tea, "Choy", TeaPrice, true}, {f.SoldOut, "Dimlama", 5_500_000, false}} {
			if err := q.UpsertDish(ctx, dbq.UpsertDishParams{
				ID: d.id, RestaurantID: f.RestaurantID, CategoryID: cat, Name: i18n.Text{"uz": d.name},
				Price: d.price, Tags: []string{}, IsAvailable: d.available,
			}); err != nil {
				return err
			}
		}
		return q.UpsertTable(ctx, dbq.UpsertTableParams{ID: f.Table, RestaurantID: f.RestaurantID, Number: 7, Name: i18n.Text{"uz": "Zal"}})
	})
	if err != nil {
		t.Fatalf("dbtest: seed: %v", err)
	}
	return f
}

// SeedUser adds a staff account and returns its id.
func SeedUser(t *testing.T, store *db.Store, restaurantID uuid.UUID, login, role, password string) uuid.UUID {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatalf("dbtest: hash: %v", err)
	}
	u, err := store.Q().UpsertUser(context.Background(), dbq.UpsertUserParams{
		ID: uuid.New(), RestaurantID: restaurantID, Name: login, Login: login, PasswordHash: hash, Role: role,
	})
	if err != nil {
		t.Fatalf("dbtest: seed user: %v", err)
	}
	return u.ID
}
