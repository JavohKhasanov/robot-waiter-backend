// Command seed loads demo data: one restaurant, a menu with photos and
// named tables. It is repeatable: rows get deterministic ids and are
// upserted, items removed from the data file are deactivated.
//
// With -reset it first deletes every order, trip and domain event of the
// restaurant, for a clean board before a demo.
//
// It also registers "Demo robot", a simulated robot that drives to tables
// T1..T14, so deliveries can be shown without hardware.
//
// The photos are stock demo images and must be replaced in a real install;
// see seed/images/CREDITS.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/media"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/money"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/config"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/fake"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

// idNamespace makes seed ids stable across runs (UUID v5 of "kind:key").
var idNamespace = uuid.MustParse("6f1d2c8e-4b7a-4f0e-9d3c-2a5b8e7f1c40")

func seedID(kind, key string) uuid.UUID {
	return uuid.NewSHA1(idNamespace, []byte(kind+":"+key))
}

type seedFile struct {
	Notice     string         `json:"notice"`
	Restaurant seedRestaurant `json:"restaurant"`
	Categories []seedCategory `json:"categories"`
	Tables     []seedTable    `json:"tables"`
}

type seedRestaurant struct {
	Key           string          `json:"key"`
	Name          string          `json:"name"`
	Currency      string          `json:"currency"`
	Timezone      string          `json:"timezone"`
	DefaultLocale string          `json:"default_locale"`
	Locales       []string        `json:"locales"`
	Settings      json.RawMessage `json:"settings"`
}

type seedCategory struct {
	Key    string     `json:"key"`
	Name   i18n.Text  `json:"name"`
	Dishes []seedDish `json:"dishes"`
}

type seedDish struct {
	Key         string    `json:"key"`
	Name        i18n.Text `json:"name"`
	Description i18n.Text `json:"description"`
	Price       int64     `json:"price"` // major units; converted with the currency exponent
	PrepMinutes *int32    `json:"prep_minutes"`
	Tags        []string  `json:"tags"`
	Available   *bool     `json:"available"` // default true
}

type seedTable struct {
	Number int32     `json:"number"`
	Seats  *int32    `json:"seats"`
	Name   i18n.Text `json:"name"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("seed failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	dataPath := flag.String("data", "seed/demo.json", "seed data file")
	imagesDir := flag.String("images", "seed/images", "directory with dishes/<key>.jpg photos")
	reset := flag.Bool("reset", false, "delete all orders and events before seeding")
	flag.Parse()

	cfg, err := config.LoadTools()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	raw, err := os.ReadFile(*dataPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", *dataPath, err)
	}
	var data seedFile
	if err := json.Unmarshal(raw, &data); err != nil {
		return fmt.Errorf("parse %s: %w", *dataPath, err)
	}
	exp, err := validate(data)
	if err != nil {
		return fmt.Errorf("invalid seed data: %w", err)
	}

	images, err := copyImages(data, *imagesDir, cfg.MediaDir)
	if err != nil {
		return err
	}
	users, password, err := demoUsers()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool)

	restaurantID := seedID("restaurant", data.Restaurant.Key)
	err = store.InTx(ctx, func(q *dbq.Queries) error {
		if *reset {
			if err := resetOrders(ctx, q, restaurantID); err != nil {
				return err
			}
		}
		if err := load(ctx, q, restaurantID, data, exp, images); err != nil {
			return err
		}
		for _, u := range users {
			u.RestaurantID = restaurantID
			if _, err := q.UpsertUser(ctx, u); err != nil {
				return fmt.Errorf("upsert user %s: %w", u.Login, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	dishes := 0
	for _, c := range data.Categories {
		dishes += len(c.Dishes)
	}
	slog.Info("seed complete", "restaurant", data.Restaurant.Name, "categories", len(data.Categories),
		"dishes", dishes, "photos", len(images), "tables", len(data.Tables), "reset", *reset)
	slog.Info("demo staff accounts: admin (administrator), menejer (manager), oshpaz (cook)", "password", password)
	slog.Warn(data.Notice)
	return nil
}

// demoUsers builds the three demo accounts. Their password comes from
// DEMO_PASSWORD; without it a random one is generated and printed, so no
// credential lives in the repository.
func demoUsers() ([]dbq.UpsertUserParams, string, error) {
	password := os.Getenv("DEMO_PASSWORD")
	if password == "" {
		secret, _, err := auth.NewSecret("")
		if err != nil {
			return nil, "", err
		}
		password = secret[:12]
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return nil, "", fmt.Errorf("DEMO_PASSWORD: %w", err)
	}
	var out []dbq.UpsertUserParams
	for _, u := range []struct{ login, name, role string }{
		{"admin", "Administrator", string(auth.RoleAdmin)},
		{"menejer", "Zal menejeri", string(auth.RoleManager)},
		{"oshpaz", "Oshpaz", string(auth.RoleCook)},
	} {
		out = append(out, dbq.UpsertUserParams{
			ID: seedID("user", u.login), Name: u.name, Login: u.login, PasswordHash: hash, Role: u.role,
		})
	}
	return out, password, nil
}

func validate(d seedFile) (exponent int, err error) {
	r := d.Restaurant
	exponent, err = money.Exponent(r.Currency)
	if err != nil {
		return 0, err
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return 0, fmt.Errorf("timezone: %w", err)
	}
	var errs []error
	for _, l := range r.Locales {
		if !i18n.ValidLocale(l) {
			errs = append(errs, fmt.Errorf("invalid locale %q", l))
		}
	}
	for _, c := range d.Categories {
		if !c.Name.Has(r.DefaultLocale) {
			errs = append(errs, fmt.Errorf("category %s: missing %s name", c.Key, r.DefaultLocale))
		}
		for _, dish := range c.Dishes {
			if !dish.Name.Has(r.DefaultLocale) {
				errs = append(errs, fmt.Errorf("dish %s: missing %s name", dish.Key, r.DefaultLocale))
			}
			if dish.Price <= 0 {
				errs = append(errs, fmt.Errorf("dish %s: price must be positive", dish.Key))
			}
		}
	}
	return exponent, errors.Join(errs...)
}

// copyImages copies dishes/<key>.jpg and its thumbnail into the media dir.
// Returns stored paths by dish key; dishes without a photo are left out.
func copyImages(d seedFile, srcDir, mediaDir string) (map[string]string, error) {
	out := map[string]string{}
	for _, c := range d.Categories {
		for _, dish := range c.Dishes {
			rel := filepath.ToSlash(filepath.Join("dishes", dish.Key+".jpg"))
			src := filepath.Join(srcDir, rel)
			if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
				slog.Warn("no photo for dish, it will show a placeholder", "dish", dish.Key)
				continue
			}
			for _, p := range []string{rel, media.ThumbPath(rel)} {
				if err := copyFile(filepath.Join(srcDir, p), filepath.Join(mediaDir, p)); err != nil {
					return nil, err
				}
			}
			out[dish.Key] = rel
		}
	}
	return out, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(dst), err)
	}
	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // the copy error is the one worth reporting
		return fmt.Errorf("copy %s: %w", src, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close %s: %w", dst, err)
	}
	return nil
}

func resetOrders(ctx context.Context, q *dbq.Queries, restaurantID uuid.UUID) error {
	steps := []struct {
		name string
		fn   func(context.Context, uuid.UUID) error
	}{
		{"domain events", q.DeleteDomainEvents},
		{"handover log", q.DeleteHandovers},
		{"trip slots", q.DeleteTripSlots},
		{"trip stops", q.DeleteTripStops},
		{"trips", q.DeleteTrips},
		{"order status history", q.DeleteOrderStatusHistory},
		{"order items", q.DeleteOrderItems},
		{"orders", q.DeleteOrders},
		{"order counters", q.DeleteOrderCounters},
	}
	for _, s := range steps {
		if err := s.fn(ctx, restaurantID); err != nil {
			return fmt.Errorf("reset %s: %w", s.name, err)
		}
	}
	return nil
}

func load(ctx context.Context, q *dbq.Queries, restaurantID uuid.UUID, d seedFile, exponent int, images map[string]string) error {
	r := d.Restaurant
	settings := r.Settings
	if len(settings) == 0 {
		settings = json.RawMessage("{}")
	}
	if err := q.UpsertRestaurant(ctx, dbq.UpsertRestaurantParams{
		ID:            restaurantID,
		Name:          r.Name,
		Currency:      r.Currency,
		Timezone:      r.Timezone,
		DefaultLocale: r.DefaultLocale,
		Locales:       r.Locales,
		Settings:      settings,
	}); err != nil {
		return fmt.Errorf("upsert restaurant: %w", err)
	}

	scale := int64(math.Pow10(exponent))
	var categoryIDs, dishIDs []uuid.UUID
	for ci, c := range d.Categories {
		catID := seedID("category", c.Key)
		categoryIDs = append(categoryIDs, catID)
		if err := q.UpsertCategory(ctx, dbq.UpsertCategoryParams{
			ID: catID, RestaurantID: restaurantID, Name: c.Name, SortOrder: int32(ci),
		}); err != nil {
			return fmt.Errorf("upsert category %s: %w", c.Key, err)
		}

		for di, dish := range c.Dishes {
			dishID := seedID("dish", dish.Key)
			dishIDs = append(dishIDs, dishID)
			available := dish.Available == nil || *dish.Available
			var imagePath *string
			if p, ok := images[dish.Key]; ok {
				imagePath = &p
			}
			if err := q.UpsertDish(ctx, dbq.UpsertDishParams{
				ID:           dishID,
				RestaurantID: restaurantID,
				CategoryID:   catID,
				Name:         dish.Name,
				Description:  dish.Description,
				Price:        dish.Price * scale,
				PrepMinutes:  dish.PrepMinutes,
				ImagePath:    imagePath,
				Tags:         dish.Tags,
				IsAvailable:  available,
				SortOrder:    int32(di),
			}); err != nil {
				return fmt.Errorf("upsert dish %s: %w", dish.Key, err)
			}
		}
	}

	var tableIDs []uuid.UUID
	for _, t := range d.Tables {
		id := seedID("table", fmt.Sprint(t.Number))
		tableIDs = append(tableIDs, id)
		if err := q.UpsertTable(ctx, dbq.UpsertTableParams{
			ID: id, RestaurantID: restaurantID, Number: t.Number, Name: t.Name, Seats: t.Seats,
		}); err != nil {
			return fmt.Errorf("upsert table %d: %w", t.Number, err)
		}
	}

	if err := loadDemoRobot(ctx, q, restaurantID, d.Tables); err != nil {
		return err
	}

	if err := q.DeactivateDishesExcept(ctx, dbq.DeactivateDishesExceptParams{RestaurantID: restaurantID, KeepIds: dishIDs}); err != nil {
		return fmt.Errorf("deactivate removed dishes: %w", err)
	}
	if err := q.DeactivateCategoriesExcept(ctx, dbq.DeactivateCategoriesExceptParams{RestaurantID: restaurantID, KeepIds: categoryIDs}); err != nil {
		return fmt.Errorf("deactivate removed categories: %w", err)
	}
	if err := q.DeactivateTablesExcept(ctx, dbq.DeactivateTablesExceptParams{RestaurantID: restaurantID, KeepIds: tableIDs}); err != nil {
		return fmt.Errorf("deactivate removed tables: %w", err)
	}
	return nil
}

// loadDemoRobot registers the simulated robot with its points; tables get
// its points only where no real robot's point is set.
func loadDemoRobot(ctx context.Context, q *dbq.Queries, restaurantID uuid.UUID, tables []seedTable) error {
	r, err := q.UpsertRobot(ctx, dbq.UpsertRobotParams{
		ID: seedID("robot", "demo"), RestaurantID: restaurantID, Name: "Demo robot", Driver: robots.DriverFake, Trays: 4,
	})
	if err != nil {
		return fmt.Errorf("upsert demo robot: %w", err)
	}
	if err := q.DeleteRobotPoints(ctx, r.ID); err != nil {
		return fmt.Errorf("clear demo robot points: %w", err)
	}
	points := fake.DemoPoints(len(tables))
	for _, p := range points {
		if err := q.InsertRobotPoint(ctx, dbq.InsertRobotPointParams{
			RobotID: r.ID, PointID: p.ID, Name: p.Name, Kind: string(p.Kind), VendorType: int32(p.VendorType), MapID: p.MapID,
			X: p.Pose.X, Y: p.Pose.Y, Yaw: p.Pose.Yaw,
		}); err != nil {
			return fmt.Errorf("save demo point %s: %w", p.Name, err)
		}
	}
	kitchen, home := fake.KitchenPointID, fake.ChargerPointID
	if err := q.SetRobotRoutePoints(ctx, dbq.SetRobotRoutePointsParams{RestaurantID: restaurantID, ID: r.ID, KitchenPointID: &kitchen, HomePointID: &home}); err != nil {
		return fmt.Errorf("demo robot route: %w", err)
	}
	for i, t := range tables {
		id := fake.TablePointID(i + 1)
		if err := q.SetTablePointIfUnset(ctx, dbq.SetTablePointIfUnsetParams{RestaurantID: restaurantID, Number: t.Number, RobotPointID: &id}); err != nil {
			return fmt.Errorf("demo point for table %d: %w", t.Number, err)
		}
	}
	return nil
}
