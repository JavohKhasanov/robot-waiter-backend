// Package robots keeps the registry of robots: which driver talks to each,
// their synced map points, their live status, and simple errands (go to the
// kitchen, go home, go to a table).
package robots

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/local"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/fake"
)

const (
	DriverFake          = "fake"
	DriverAutoxingLocal = "autoxing_local"
	// DriverAutoxingLink reaches the robot through our app on it, for a
	// server outside the restaurant (package robotlink).
	DriverAutoxingLink = "autoxing_link"

	statusTTL     = 5 * time.Second
	statusTimeout = 6 * time.Second
)

type Robot struct {
	ID             uuid.UUID
	RestaurantID   uuid.UUID
	Name           string
	Driver         string
	Address        string
	Serial         string
	Trays          int
	MapID          string
	KitchenPointID string
	HomePointID    string
	Active         bool
}

// Linker carries the API of robots driven through their own app.
type Linker interface {
	Transport(robotID uuid.UUID) local.Transport
}

type Service struct {
	store *db.Store
	clock clock.Clock
	// Links reaches autoxing_link robots; set once at startup.
	Links Linker

	mu      sync.Mutex
	drivers map[uuid.UUID]robot.Driver
	status  map[uuid.UUID]robot.Status
}

func NewService(store *db.Store, clk clock.Clock) *Service {
	return &Service{store: store, clock: clk, drivers: map[uuid.UUID]robot.Driver{}, status: map[uuid.UUID]robot.Status{}}
}

func (s *Service) List(ctx context.Context, restaurantID uuid.UUID) ([]Robot, error) {
	rows, err := s.store.Q().ListRobots(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("robots: list: %w", err)
	}
	out := make([]Robot, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, restaurantID, id uuid.UUID) (Robot, error) {
	r, err := s.store.Q().GetRobot(ctx, dbq.GetRobotParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Robot{}, apperr.NotFound("robot_not_found", "robot not found")
	}
	if err != nil {
		return Robot{}, fmt.Errorf("robots: get %s: %w", id, err)
	}
	return fromRow(r), nil
}

// Driver returns the driver for a robot, building it on first use. A fake
// robot keeps its simulated position for the life of the process.
func (s *Service) Driver(r Robot) (robot.Driver, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.drivers[r.ID]; ok {
		return d, nil
	}
	var (
		d   robot.Driver
		err error
	)
	switch r.Driver {
	case DriverFake:
		d = fake.New(s.clock, fake.DemoPoints(14))
	case DriverAutoxingLocal:
		if r.Address == "" {
			return nil, fmt.Errorf("robots: %s has no address", r.Name)
		}
		d, err = local.NewDriver(r.Address)
	case DriverAutoxingLink:
		if s.Links == nil {
			return nil, errors.New("robots: robot links are not set up")
		}
		d = local.NewDriverVia(s.Links.Transport(r.ID), "via the robot's app")
	default:
		err = fmt.Errorf("robots: unknown driver %q", r.Driver)
	}
	if err != nil {
		return nil, err
	}
	s.drivers[r.ID] = d
	return d, nil
}

// Status returns the robot's live status, cached for a few seconds so
// screens polling the board do not flood the robot.
func (s *Service) Status(ctx context.Context, r Robot) robot.Status {
	s.mu.Lock()
	cached, ok := s.status[r.ID]
	s.mu.Unlock()
	if ok && s.clock.Now().Sub(cached.CheckedAt) < statusTTL {
		return cached
	}
	return s.refresh(ctx, r)
}

// LastStatus returns the most recent check without contacting the robot;
// Monitor keeps it fresh.
func (s *Service) LastStatus(r Robot) robot.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.status[r.ID]; ok {
		return st
	}
	return robot.Status{BatteryPct: -1, Detail: "not checked yet"}
}

// Monitor checks every active robot until ctx ends, so status reads never
// wait on a robot that is slow or gone.
func (s *Service) Monitor(ctx context.Context, log *slog.Logger) error {
	t := time.NewTicker(statusTTL)
	defer t.Stop()
	for {
		rows, err := s.store.Q().ListAllActiveRobots(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error("robots: list for monitor", "err", err)
		}
		var wg sync.WaitGroup
		for _, row := range rows {
			wg.Go(func() {
				r := fromRow(row)
				before := s.LastStatus(r)
				st := s.refresh(ctx, r)
				if ctx.Err() != nil {
					return
				}
				if st.Online != before.Online {
					log.Info("robots: connectivity changed", "robot", r.Name, "online", st.Online, "detail", st.Detail)
				}
				if e, ok := statusChange(r, before, st); ok {
					if err := journal.Record(ctx, s.store.Q(), r.RestaurantID, e); err != nil {
						log.Error("robots: journal", "robot", r.Name, "err", err)
					}
				}
			})
		}
		wg.Wait()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// statusChange is the journal entry for a robot that just went offline or
// started reporting a fault. A robot found offline on the first check after
// a start counts as gone offline.
func statusChange(r Robot, before, now robot.Status) (journal.Error, bool) {
	firstCheck := before.CheckedAt.IsZero()
	switch {
	case !now.Online && (before.Online || firstCheck):
		return journal.Error{Source: journal.SourceRobot, Code: "robot_offline", Message: r.Name + ": " + now.Detail, RobotID: &r.ID}, true
	case now.Online && len(now.Faults) > 0 && faultKey(now.Faults) != faultKey(before.Faults):
		msgs := make([]string, 0, len(now.Faults))
		for _, f := range now.Faults {
			msgs = append(msgs, f.String())
		}
		return journal.Error{Source: journal.SourceRobot, Code: "robot_fault", Message: r.Name + ": " + strings.Join(msgs, "; "), RobotID: &r.ID}, true
	}
	return journal.Error{}, false
}

func faultKey(fs []robot.Fault) string {
	codes := make([]string, 0, len(fs))
	for _, f := range fs {
		codes = append(codes, string(f.Code))
	}
	return strings.Join(codes, ",")
}

func (s *Service) refresh(ctx context.Context, r Robot) robot.Status {
	st := robot.Status{BatteryPct: -1}
	d, err := s.Driver(r)
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, statusTimeout)
		st, err = d.Status(cctx)
		cancel()
	}
	if err != nil {
		st = robot.Status{BatteryPct: -1, Detail: err.Error()}
	}
	st.CheckedAt = s.clock.Now()
	s.mu.Lock()
	s.status[r.ID] = st
	s.mu.Unlock()
	return st
}

// SyncPoints copies the points of the robot's current map into the
// database, replacing the previous set.
func (s *Service) SyncPoints(ctx context.Context, r Robot) ([]robot.Point, error) {
	d, err := s.Driver(r)
	if err != nil {
		return nil, err
	}
	m, points, err := d.Points(ctx)
	if err != nil {
		return nil, fmt.Errorf("robots: read points of %s: %w", r.Name, err)
	}
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		if err := q.DeleteRobotPoints(ctx, r.ID); err != nil {
			return fmt.Errorf("robots: clear points: %w", err)
		}
		for _, p := range points {
			if err := q.InsertRobotPoint(ctx, dbq.InsertRobotPointParams{
				RobotID: r.ID, PointID: p.ID, Name: p.Name, Kind: string(p.Kind), VendorType: int32(p.VendorType),
				MapID: m.ID, X: p.Pose.X, Y: p.Pose.Y, Yaw: p.Pose.Yaw,
			}); err != nil {
				return fmt.Errorf("robots: save point %s: %w", p.Name, err)
			}
		}
		return q.SetRobotMap(ctx, dbq.SetRobotMapParams{ID: r.ID, MapID: &m.ID})
	})
	return points, err
}

// Points returns the synced points of a robot, keyed by point id.
func (s *Service) Points(ctx context.Context, robotID uuid.UUID) (map[string]robot.Point, error) {
	rows, err := s.store.Q().ListRobotPoints(ctx, robotID)
	if err != nil {
		return nil, fmt.Errorf("robots: points: %w", err)
	}
	out := make(map[string]robot.Point, len(rows))
	for _, p := range rows {
		out[p.PointID] = robot.Point{
			ID: p.PointID, Name: p.Name, Kind: robot.PointKind(p.Kind), VendorType: int(p.VendorType), MapID: p.MapID,
			Pose: robot.Pose{X: p.X, Y: p.Y, Yaw: p.Yaw},
		}
	}
	return out, nil
}

// Errand sends an idle robot to one point (the kitchen, home, a table).
// Robots on a trip refuse: the trip owns them.
func (s *Service) Errand(ctx context.Context, r Robot, pointID string) (robot.Move, error) {
	if _, err := s.store.Q().GetActiveTripForRobot(ctx, r.ID); err == nil {
		return robot.Move{}, apperr.Conflict("robot_busy", "the robot is on a trip")
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return robot.Move{}, fmt.Errorf("robots: check trip: %w", err)
	}
	points, err := s.Points(ctx, r.ID)
	if err != nil {
		return robot.Move{}, err
	}
	p, ok := points[pointID]
	if !ok {
		return robot.Move{}, apperr.Validation(map[string]string{"point": "unknown point; sync the robot's points"})
	}
	if err := s.CheckCanMove(ctx, r); err != nil {
		return robot.Move{}, err
	}
	d, err := s.Driver(r)
	if err != nil {
		return robot.Move{}, err
	}
	mv, err := d.StartMove(ctx, robot.MoveRequest{Point: p, Dock: p.Kind == robot.PointCharger, Key: "errand:" + pointID})
	if err != nil {
		return robot.Move{}, fmt.Errorf("robots: send %s to %s: %w", r.Name, p.Name, err)
	}
	return mv, nil
}

// CheckCanMove refuses to send a robot that reports a fault: it would take
// the move and stand still (docs/03, field test). An unreachable robot is
// not refused here; callers that wait for it decide.
func (s *Service) CheckCanMove(ctx context.Context, r Robot) error {
	st := s.Status(ctx, r)
	if len(st.Faults) == 0 {
		return nil
	}
	msgs := make([]string, 0, len(st.Faults))
	for _, f := range st.Faults {
		msgs = append(msgs, f.String())
	}
	return apperr.Conflict("robot_fault", "the robot cannot drive now: "+strings.Join(msgs, "; "))
}

func fromRow(r dbq.Robot) Robot {
	return Robot{
		ID: r.ID, RestaurantID: r.RestaurantID, Name: r.Name, Driver: r.Driver, Address: deref(r.Address), Serial: deref(r.Serial), Trays: int(r.Trays),
		MapID: deref(r.MapID), KitchenPointID: deref(r.KitchenPointID), HomePointID: deref(r.HomePointID),
		Active: r.IsActive,
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
