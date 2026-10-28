// Package hall tells what each table is waiting for, for the kitchen's
// hall view and the screens' table picker: colours instead of order lists.
package hall

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

// Status of a table, most urgent first: a table shows the most urgent of
// what applies to it.
type Status string

const (
	Problem    Status = "problem"    // an order was not received
	Delivering Status = "delivering" // its order is on a robot, or a robot is there
	Called     Status = "called"     // a guest called a robot to the table
	Ready      Status = "ready"      // an order waits for a robot
	Ordered    Status = "ordered"    // an order is being made
	Served     Status = "served"     // delivered within ServedFor
	Free       Status = "free"
)

var urgency = []Status{Problem, Delivering, Called, Ready, Ordered, Served, Free}

// ServedFor is how long a table shows "served" after its last delivery.
const ServedFor = 30 * time.Minute

type Order struct {
	ID     uuid.UUID
	Number int
	Status string
}

type Table struct {
	ID     uuid.UUID
	Number int
	Name   i18n.Text
	Seats  *int
	Status Status
	// Since is when the table took its status; zero for a free table.
	Since  time.Time
	Orders []Order
	// Robot is the robot on its way to the table or standing at it.
	Robot string
	// Call is the robot call open for the table, if any (package calls).
	Call *Call
}

type Call struct {
	ID     uuid.UUID
	Status string
}

type Service struct {
	store       *db.Store
	restaurants *restaurant.Service
	clock       clock.Clock
}

func NewService(store *db.Store, restaurants *restaurant.Service, clk clock.Clock) *Service {
	return &Service{store: store, restaurants: restaurants, clock: clk}
}

// Tables returns every active table with its status, by number.
func (s *Service) Tables(ctx context.Context, restaurantID uuid.UUID) ([]Table, error) {
	rest, err := s.restaurants.Get(ctx, restaurantID)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	q := s.store.Q()
	tables, err := q.ListActiveTables(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("hall: tables: %w", err)
	}
	orders, err := q.ListHallOrders(ctx, dbq.ListHallOrdersParams{
		RestaurantID: restaurantID, BusinessDate: rest.BusinessDate(now), ServedSince: now.Add(-ServedFor),
	})
	if err != nil {
		return nil, fmt.Errorf("hall: orders: %w", err)
	}
	stops, err := q.ListHallStops(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("hall: stops: %w", err)
	}

	byTable := map[uuid.UUID]*Table{}
	out := make([]Table, len(tables))
	for i, t := range tables {
		out[i] = Table{ID: t.ID, Number: int(t.Number), Name: t.Name, Status: Free, Orders: []Order{}}
		if t.Seats != nil {
			v := int(*t.Seats)
			out[i].Seats = &v
		}
		byTable[t.ID] = &out[i]
	}
	for _, o := range orders {
		t := byTable[o.TableID]
		if t == nil {
			continue // a table taken out of service keeps its history only
		}
		st := statusOf(o.Status)
		if st != Served && st != Problem {
			t.Orders = append(t.Orders, Order{ID: o.ID, Number: int(o.Number), Status: o.Status})
		}
		t.raise(st, o.UpdatedAt)
	}
	called, err := q.ListHallCalls(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("hall: calls: %w", err)
	}
	for _, c := range called {
		if t := byTable[c.TableID]; t != nil {
			if c.RobotName != "" {
				t.Robot = c.RobotName
			}
			t.Call = &Call{ID: c.ID, Status: c.Status}
			t.raise(Called, c.CreatedAt)
		}
	}
	for _, st := range stops {
		if t := byTable[st.TableID]; t != nil {
			t.Robot = st.RobotName
			if st.Status == "moving" || st.Status == "arrived" {
				t.raise(Delivering, time.Time{})
			}
		}
	}
	return out, nil
}

// raise moves the table to st if st is more urgent, keeping the latest
// time among events of its status.
func (t *Table) raise(st Status, at time.Time) {
	switch cur, next := slices.Index(urgency, t.Status), slices.Index(urgency, st); {
	case next < cur:
		t.Status, t.Since = st, at
	case next == cur && at.After(t.Since):
		t.Since = at
	}
}

func statusOf(order string) Status {
	switch order {
	case "not_received":
		return Problem
	case "loaded", "delivering", "at_table":
		return Delivering
	case "ready":
		return Ready
	case "delivered", "closed":
		return Served
	default: // new, accepted, cooking
		return Ordered
	}
}
