package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/config"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
)

// fleetCommands register robots in the database and map their points:
//
//	rwctl robot add -name Mars -addr 192.168.100.192 [-trays 4] [-driver fake]
//	rwctl robot sync -name Mars                 re-read the robot's map points
//	rwctl robot route -name Mars -kitchen A -home S
//	rwctl robot table -name Mars -table 3 -point B
//	rwctl robot remove -name Sim                leave the fleet; history stays
//	rwctl robot list
var fleetCommands = map[string]bool{"add": true, "sync": true, "route": true, "table": true, "remove": true, "list": true}

func runFleet(cmd string, args []string) error {
	fs := flag.NewFlagSet("robot "+cmd, flag.ContinueOnError)
	name := fs.String("name", "", "robot name, e.g. Mars")
	driver := fs.String("driver", robots.DriverAutoxingLocal, "autoxing_local or fake")
	addr := fs.String("addr", os.Getenv("ROBOT_ADDR"), "robot LAN address (add)")
	serial := fs.String("serial", os.Getenv("ROBOT_ID"), "robot serial number (add)")
	trays := fs.Int("trays", 4, "number of trays (add)")
	kitchen := fs.String("kitchen", "", "point where the kitchen loads the robot (route)")
	home := fs.String("home", "", "point where the robot waits, e.g. its charger (route)")
	table := fs.Int("table", 0, "table number (table)")
	point := fs.String("point", "", "point name or id; empty clears the table's point (table)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if cmd != "list" && strings.TrimSpace(*name) == "" {
		return errors.New("-name is required")
	}

	cfg, err := config.LoadTools()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool)
	rest, err := restaurant.NewService(store).Current(ctx)
	if err != nil {
		return err
	}
	svc := robots.NewService(store, clock.System{})

	if cmd == "list" {
		return listFleet(ctx, store, svc, rest.ID)
	}
	if cmd == "add" {
		return addRobot(ctx, store, svc, rest.ID, strings.TrimSpace(*name), *driver, *addr, *serial, *trays)
	}

	row, err := store.Q().GetRobotByName(ctx, dbq.GetRobotByNameParams{RestaurantID: rest.ID, Name: *name})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("no robot %q; add it first", *name)
	}
	if err != nil {
		return err
	}
	r, err := svc.Get(ctx, rest.ID, row.ID)
	if err != nil {
		return err
	}
	switch cmd {
	case "sync":
		return syncRobot(ctx, svc, r)
	case "remove":
		if _, err := store.Q().GetActiveTripForRobot(ctx, r.ID); err == nil {
			return fmt.Errorf("%s is on a trip; finish or cancel it first", r.Name)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		n, err := store.Q().DeactivateRobot(ctx, dbq.DeactivateRobotParams{RestaurantID: rest.ID, ID: r.ID})
		if err != nil {
			return err
		}
		if n == 0 {
			fmt.Printf("%s is not in the fleet\n", r.Name)
			return nil
		}
		fmt.Printf("%s left the fleet; its trips stay. `rwctl robot add -name %q …` brings it back.\n", r.Name, r.Name)
		return nil
	case "route":
		k, err := findPoint(ctx, svc, r, *kitchen)
		if err != nil {
			return fmt.Errorf("-kitchen: %w", err)
		}
		h, err := findPoint(ctx, svc, r, *home)
		if err != nil {
			return fmt.Errorf("-home: %w", err)
		}
		if err := store.Q().SetRobotRoutePoints(ctx, dbq.SetRobotRoutePointsParams{RestaurantID: rest.ID, ID: r.ID, KitchenPointID: &k.ID, HomePointID: &h.ID}); err != nil {
			return err
		}
		fmt.Printf("%s: kitchen %s, home %s (%s)\n", r.Name, k.Name, h.Name, h.Kind)
		return nil
	case "table":
		if *table < 1 {
			return errors.New("-table is required")
		}
		var pointID *string
		label := "none"
		if *point != "" {
			p, err := findPoint(ctx, svc, r, *point)
			if err != nil {
				return fmt.Errorf("-point: %w", err)
			}
			pointID, label = &p.ID, p.Name
		}
		n, err := store.Q().SetTablePoint(ctx, dbq.SetTablePointParams{RestaurantID: rest.ID, Number: int32(*table), RobotPointID: pointID})
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("no table %d", *table)
		}
		fmt.Printf("table %d -> point %s\n", *table, label)
		return nil
	}
	return errors.New(usage)
}

func addRobot(ctx context.Context, store *db.Store, svc *robots.Service, restaurantID uuid.UUID, name, driver, addr, serial string, trays int) error {
	if driver != robots.DriverAutoxingLocal && driver != robots.DriverFake {
		return errors.New("-driver must be autoxing_local or fake")
	}
	if driver == robots.DriverFake {
		addr = "" // a simulated robot has no address
	}
	if driver == robots.DriverAutoxingLocal && addr == "" {
		return errors.New("set ROBOT_ADDR in .env or pass -addr 192.168.x.x")
	}
	if trays < 1 || trays > 8 {
		return errors.New("-trays must be 1-8")
	}
	row, err := store.Q().UpsertRobot(ctx, dbq.UpsertRobotParams{
		ID: uuid.Must(uuid.NewV7()), RestaurantID: restaurantID, Name: name, Driver: driver,
		Address: optional(addr), Serial: optional(serial), Trays: int32(trays),
	})
	if err != nil {
		return fmt.Errorf("save robot: %w", err)
	}
	fmt.Printf("saved robot %s (%s, %d trays)\n", row.Name, row.Driver, row.Trays)
	r, err := svc.Get(ctx, restaurantID, row.ID)
	if err != nil {
		return err
	}
	if err := syncRobot(ctx, svc, r); err != nil {
		fmt.Printf("points not synced yet (%v); run: rwctl robot sync -name %s\n", err, name)
	}
	return nil
}

func syncRobot(ctx context.Context, svc *robots.Service, r robots.Robot) error {
	points, err := svc.SyncPoints(ctx, r)
	if err != nil {
		return err
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Name < points[j].Name })
	fmt.Printf("%s: %d points synced\n", r.Name, len(points))
	for _, p := range points {
		fmt.Printf("  %-12s %-8s id=%s\n", p.Name, p.Kind, p.ID)
	}
	return nil
}

// findPoint matches a synced point by id, then by name ignoring case.
func findPoint(ctx context.Context, svc *robots.Service, r robots.Robot, ref string) (robot.Point, error) {
	if ref == "" {
		return robot.Point{}, errors.New("point is required")
	}
	points, err := svc.Points(ctx, r.ID)
	if err != nil {
		return robot.Point{}, err
	}
	if p, ok := points[ref]; ok {
		return p, nil
	}
	var found []robot.Point
	for _, p := range points {
		if strings.EqualFold(p.Name, ref) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return robot.Point{}, fmt.Errorf("no point %q on %s's map; run sync or use the id", ref, r.Name)
	default:
		return robot.Point{}, fmt.Errorf("%d points named %q; use the id", len(found), ref)
	}
}

func listFleet(ctx context.Context, store *db.Store, svc *robots.Service, restaurantID uuid.UUID) error {
	list, err := svc.List(ctx, restaurantID)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("no robots; add one with: rwctl robot add -name NAME -addr ADDRESS")
	}
	names := map[string]string{}
	for _, r := range list {
		points, err := svc.Points(ctx, r.ID)
		if err != nil {
			return err
		}
		for id, p := range points {
			names[id] = p.Name
		}
		fmt.Printf("%s  driver=%s addr=%s trays=%d map=%s points=%d kitchen=%s home=%s\n",
			r.Name, r.Driver, orDash(r.Address), r.Trays, orDash(r.MapID), len(points),
			orDash(names[r.KitchenPointID]), orDash(names[r.HomePointID]))
	}
	tables, err := store.Q().ListTablePoints(ctx, restaurantID)
	if err != nil {
		return err
	}
	fmt.Println("tables:")
	for _, t := range tables {
		label := "-"
		if t.RobotPointID != nil {
			label = names[*t.RobotPointID]
			if label == "" {
				label = "unknown point " + *t.RobotPointID
			}
		}
		fmt.Printf("  %3d -> %s\n", t.Number, label)
	}
	return nil
}

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
