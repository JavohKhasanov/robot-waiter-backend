package robots

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
)

// Registering and configuring robots, from the admin panel (TZ 5.3.3) and
// rwctl alike.

type AddInput struct {
	Name    string
	Driver  string
	Address string // LAN address; ignored for the fake driver
	Serial  string // vendor serial, the cloud robotId
	Trays   int
}

type UpdateInput struct {
	Name           string
	Address        string
	Trays          int
	KitchenPointID string
	HomePointID    string
	Active         bool
}

// ListAll includes robots taken out of the fleet.
func (s *Service) ListAll(ctx context.Context, restaurantID uuid.UUID) ([]Robot, error) {
	rows, err := s.store.Q().ListAllRobots(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("robots: list all: %w", err)
	}
	out := make([]Robot, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Add registers a robot, or brings back one of that name. Its points are
// not read here: the robot may not be reachable yet (see Sync).
func (s *Service) Add(ctx context.Context, by audit.By, in AddInput) (Robot, error) {
	in.Name, in.Address, in.Serial = strings.TrimSpace(in.Name), strings.TrimSpace(in.Address), strings.TrimSpace(in.Serial)
	if in.Driver == DriverFake || in.Driver == DriverAutoxingLink {
		in.Address = "" // simulated, or reached through its own app
	}
	problems := checkRobot(in.Name, in.Address, in.Trays)
	switch in.Driver {
	case DriverAutoxingLocal:
		if in.Address == "" {
			problems["address"] = "the robot's LAN address, e.g. 192.168.100.192"
		}
	case DriverFake, DriverAutoxingLink:
	default:
		problems["driver"] = "autoxing_local, autoxing_link or fake"
	}
	if len(problems) > 0 {
		return Robot{}, apperr.Validation(problems)
	}
	var out Robot
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		row, err := q.UpsertRobot(ctx, dbq.UpsertRobotParams{
			ID: uuid.Must(uuid.NewV7()), RestaurantID: by.RestaurantID, Name: in.Name, Driver: in.Driver,
			Address: optional(in.Address), Serial: optional(in.Serial), Trays: int32(in.Trays),
		})
		if err != nil {
			return fmt.Errorf("robots: save: %w", err)
		}
		out = fromRow(row)
		return audit.Record(ctx, q, by.Entry(audit.RobotSaved, "robot", row.ID.String(), nil, out))
	})
	if err == nil {
		s.dropDriver(out.ID)
	}
	return out, err
}

// Update changes a robot's settings. Its kitchen and home must be points
// of its own map; taking it out of the fleet waits for its trip to end.
func (s *Service) Update(ctx context.Context, by audit.By, id uuid.UUID, in UpdateInput) (Robot, error) {
	in.Name, in.Address = strings.TrimSpace(in.Name), strings.TrimSpace(in.Address)
	var out Robot
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		prev, err := q.GetRobot(ctx, dbq.GetRobotParams{RestaurantID: by.RestaurantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("robot_not_found", "robot not found")
		}
		if err != nil {
			return fmt.Errorf("robots: get: %w", err)
		}
		if prev.Driver == DriverFake || prev.Driver == DriverAutoxingLink {
			in.Address = ""
		}
		problems := checkRobot(in.Name, in.Address, in.Trays)
		if prev.Driver == DriverAutoxingLocal && in.Address == "" {
			problems["address"] = "required"
		}
		points, err := q.ListRobotPoints(ctx, id)
		if err != nil {
			return fmt.Errorf("robots: points: %w", err)
		}
		known := map[string]bool{}
		for _, p := range points {
			known[p.PointID] = true
		}
		for field, p := range map[string]string{"kitchen_point_id": in.KitchenPointID, "home_point_id": in.HomePointID} {
			if p != "" && !known[p] {
				problems[field] = "not a point of this robot's map; sync it"
			}
		}
		if len(problems) > 0 {
			return apperr.Validation(problems)
		}
		if prev.IsActive && !in.Active {
			if _, err := q.GetActiveTripForRobot(ctx, id); err == nil {
				return apperr.Conflict("robot_busy", "the robot is on a trip")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("robots: check trip: %w", err)
			}
		}
		row, err := q.UpdateRobot(ctx, dbq.UpdateRobotParams{
			RestaurantID: by.RestaurantID, ID: id, Name: in.Name, Address: optional(in.Address), Trays: int32(in.Trays),
			KitchenPointID: optional(in.KitchenPointID), HomePointID: optional(in.HomePointID), IsActive: in.Active,
		})
		if db.IsUnique(err, "robots_restaurant_id_name_key") {
			return apperr.Conflict("robot_name_taken", "another robot has this name")
		}
		if err != nil {
			return fmt.Errorf("robots: update: %w", err)
		}
		out = fromRow(row)
		return audit.Record(ctx, q, by.Entry(audit.RobotSaved, "robot", id.String(), fromRow(prev), out))
	})
	if err == nil {
		s.dropDriver(id) // the address may have changed
	}
	return out, err
}

// Sync reads the robot's map points now and records who asked.
func (s *Service) Sync(ctx context.Context, by audit.By, r Robot) ([]robot.Point, error) {
	points, err := s.SyncPoints(ctx, r)
	if err != nil {
		return nil, err
	}
	return points, audit.Record(ctx, s.store.Q(), by.Entry(audit.RobotPointsSync, "robot", r.ID.String(), nil, map[string]int{"points": len(points)}))
}

// Check asks the robot for its status now, ignoring the cache: the admin's
// "test connection" button.
func (s *Service) Check(ctx context.Context, r Robot) robot.Status {
	return s.refresh(ctx, r)
}

func (s *Service) dropDriver(id uuid.UUID) {
	s.mu.Lock()
	delete(s.drivers, id)
	delete(s.status, id)
	s.mu.Unlock()
}

func checkRobot(name, address string, trays int) map[string]string {
	problems := map[string]string{}
	if name == "" || utf8.RuneCountInString(name) > 40 {
		problems["name"] = "1-40 characters"
	}
	if trays < 1 || trays > 8 {
		problems["trays"] = "1-8"
	}
	if address != "" {
		host := address
		if u, err := url.Parse(address); err == nil && u.Host != "" {
			host = u.Hostname()
		} else if h, _, err := net.SplitHostPort(address); err == nil {
			host = h
		}
		if strings.ContainsAny(host, "/ ") || host == "" {
			problems["address"] = "an IP or host name, optionally with :port"
		}
	}
	return problems
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
