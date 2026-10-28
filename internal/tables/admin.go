package tables

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

// The admin edits tables himself when the hall changes (TZ 5.3.2): number,
// label, seats, and which point of the robot's map stands at the table.

const (
	maxNumber   = 999
	maxSeats    = 50
	maxLabelLen = 60
)

type AdminTable struct {
	ID      uuid.UUID
	Number  int
	Name    i18n.Text
	Seats   *int
	PointID string // empty: the robot cannot deliver here yet
	Active  bool
	// CallToken is the secret in the table's QR code (package calls).
	CallToken string
}

type Input struct {
	Number  int
	Name    i18n.Text
	Seats   *int
	PointID string
	Active  bool
}

// Point is a robot map point a table can stand at.
type Point struct {
	RobotID     uuid.UUID
	RobotName   string
	RobotActive bool // false: the robot is out of the fleet
	ID          string
	Name        string
	Kind        string
}

func (s *Service) ListAll(ctx context.Context, restaurantID uuid.UUID) ([]AdminTable, error) {
	rows, err := s.store.Q().ListAllTables(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("tables: list all: %w", err)
	}
	out := make([]AdminTable, 0, len(rows))
	for _, r := range rows {
		out = append(out, adminTable(r))
	}
	return out, nil
}

// Points lists the points of every robot's map, as read when it was last
// synced.
func (s *Service) Points(ctx context.Context, restaurantID uuid.UUID) ([]Point, error) {
	rows, err := s.store.Q().ListRestaurantPoints(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("tables: points: %w", err)
	}
	out := make([]Point, 0, len(rows))
	for _, r := range rows {
		out = append(out, Point{RobotID: r.RobotID, RobotName: r.RobotName, RobotActive: r.RobotActive, ID: r.PointID, Name: r.Name, Kind: r.Kind})
	}
	return out, nil
}

// Save creates a table (id nil) or changes one.
func (s *Service) Save(ctx context.Context, by audit.By, r restaurant.Restaurant, id *uuid.UUID, in Input) (AdminTable, error) {
	in.Name = in.Name.Clean(r.Locales)
	problems := map[string]string{}
	if in.Number < 1 || in.Number > maxNumber {
		problems["number"] = fmt.Sprintf("must be 1-%d", maxNumber)
	}
	if in.Seats != nil && (*in.Seats < 1 || *in.Seats > maxSeats) {
		problems["seats"] = fmt.Sprintf("must be 1-%d", maxSeats)
	}
	for l, v := range in.Name {
		if len([]rune(v)) > maxLabelLen {
			problems["name"] = fmt.Sprintf("%s: at most %d characters", l, maxLabelLen)
		}
	}
	if len(problems) > 0 {
		return AdminTable{}, apperr.Validation(problems)
	}

	var out AdminTable
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		var point *string
		if in.PointID != "" {
			ok, err := q.RobotPointExists(ctx, dbq.RobotPointExistsParams{RestaurantID: r.ID, PointID: in.PointID})
			if err != nil {
				return fmt.Errorf("tables: check point: %w", err)
			}
			if !ok {
				return apperr.Validation(map[string]string{"point_id": "not a point of any robot's map; sync the robot"})
			}
			point = &in.PointID
		}
		var seats *int32
		if in.Seats != nil {
			v := int32(*in.Seats)
			seats = &v
		}
		var (
			old any
			row dbq.DiningTable
			err error
		)
		if id == nil {
			row, err = q.InsertTable(ctx, dbq.InsertTableParams{
				ID: uuid.Must(uuid.NewV7()), RestaurantID: r.ID, Number: int32(in.Number), Name: in.Name,
				Seats: seats, RobotPointID: point, IsActive: in.Active,
			})
		} else {
			prev, gerr := q.GetTable(ctx, dbq.GetTableParams{RestaurantID: r.ID, ID: *id})
			if errors.Is(gerr, pgx.ErrNoRows) {
				return apperr.NotFound("table_not_found", "table not found")
			}
			if gerr != nil {
				return fmt.Errorf("tables: get: %w", gerr)
			}
			old = adminTable(prev)
			row, err = q.UpdateTable(ctx, dbq.UpdateTableParams{
				RestaurantID: r.ID, ID: *id, Number: int32(in.Number), Name: in.Name,
				Seats: seats, RobotPointID: point, IsActive: in.Active,
			})
		}
		if db.IsUnique(err, "dining_tables_restaurant_id_number_key") {
			return apperr.Conflict("table_number_taken", fmt.Sprintf("table %d already exists", in.Number))
		}
		if err != nil {
			return fmt.Errorf("tables: save: %w", err)
		}
		out = adminTable(row)
		return audit.Record(ctx, q, by.Entry(audit.TableSaved, "table", row.ID.String(), old, out))
	})
	return out, err
}

func adminTable(r dbq.DiningTable) AdminTable {
	t := AdminTable{ID: r.ID, Number: int(r.Number), Name: r.Name, Active: r.IsActive}
	if r.Seats != nil {
		v := int(*r.Seats)
		t.Seats = &v
	}
	if r.RobotPointID != nil {
		t.PointID = *r.RobotPointID
	}
	if r.CallToken != nil {
		t.CallToken = *r.CallToken
	}
	if t.Name == nil {
		t.Name = i18n.Text{}
	}
	return t
}

// EnsureCallTokens gives every table that has none a QR code secret.
func (s *Service) EnsureCallTokens(ctx context.Context, restaurantID uuid.UUID) error {
	ids, err := s.store.Q().ListTablesWithoutCallToken(ctx, restaurantID)
	if err != nil {
		return fmt.Errorf("tables: without call token: %w", err)
	}
	for _, id := range ids {
		token := calls.NewToken()
		if _, err := s.store.Q().SetTableCallToken(ctx, dbq.SetTableCallTokenParams{RestaurantID: restaurantID, ID: id, CallToken: &token}); err != nil {
			return fmt.Errorf("tables: set call token: %w", err)
		}
	}
	return nil
}

// NewCallToken replaces a table's QR code secret: the printed code stops
// working, for a code that was copied or taken home.
func (s *Service) NewCallToken(ctx context.Context, by audit.By, id uuid.UUID) (AdminTable, error) {
	token := calls.NewToken()
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		n, err := q.SetTableCallToken(ctx, dbq.SetTableCallTokenParams{RestaurantID: by.RestaurantID, ID: id, CallToken: &token})
		if err != nil {
			return fmt.Errorf("tables: set call token: %w", err)
		}
		if n == 0 {
			return apperr.NotFound("table_not_found", "table not found")
		}
		return audit.Record(ctx, q, by.Entry(audit.TableCallCode, "table", id.String(), nil, nil))
	})
	if err != nil {
		return AdminTable{}, err
	}
	row, err := s.store.Q().GetTable(ctx, dbq.GetTableParams{RestaurantID: by.RestaurantID, ID: id})
	if err != nil {
		return AdminTable{}, fmt.Errorf("tables: get: %w", err)
	}
	return adminTable(row), nil
}
