// Package journal keeps the admin's journals (TZ 5.3.6): the error log it
// writes itself, and reads of the audit and handover logs written by the
// services that own them.
package journal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

// Sources of errors.
const (
	SourceRobot  = "robot"
	SourceTrip   = "trip"
	SourceServer = "server"
)

// PageSize is how many entries one page of a journal holds.
const PageSize = 100

const maxMessage = 1000

// Error is one entry of the error journal.
type Error struct {
	ID        int64
	Source    string
	Code      string
	Message   string
	RobotID   *uuid.UUID
	RobotName string
	TripID    *uuid.UUID
	OrderID   *uuid.UUID
	At        time.Time
}

// Record writes an error with the caller's queries handle, so it commits
// with the change that found it.
func Record(ctx context.Context, q *dbq.Queries, restaurantID uuid.UUID, e Error) error {
	msg := e.Message
	if utf8.RuneCountInString(msg) > maxMessage {
		msg = string([]rune(msg)[:maxMessage]) + "…"
	}
	if err := q.InsertError(ctx, dbq.InsertErrorParams{
		RestaurantID: restaurantID, Source: e.Source, Code: e.Code, Message: msg,
		RobotID: e.RobotID, TripID: e.TripID, OrderID: e.OrderID,
	}); err != nil {
		return fmt.Errorf("journal: record %s: %w", e.Code, err)
	}
	return nil
}

type Action struct {
	ID         int64
	ActorName  string
	Action     string
	ObjectType string
	ObjectID   string
	Old, New   json.RawMessage
	IP         string
	At         time.Time
}

type Handover struct {
	ID          int64
	Result      string
	Tray        *int
	TableNumber int
	OrderID     *uuid.UUID
	OrderNumber *int
	Robot       string
	Screen      string
	At          time.Time
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// Errors returns a page of errors older than before (0: the newest).
func (s *Service) Errors(ctx context.Context, restaurantID uuid.UUID, before int64) ([]Error, error) {
	rows, err := s.store.Q().ListErrors(ctx, dbq.ListErrorsParams{RestaurantID: restaurantID, Before: cursor(before), MaxRows: PageSize})
	if err != nil {
		return nil, fmt.Errorf("journal: errors: %w", err)
	}
	out := make([]Error, 0, len(rows))
	for _, r := range rows {
		out = append(out, Error{
			ID: r.ID, Source: r.Source, Code: r.Code, Message: r.Message, RobotID: r.RobotID, RobotName: r.RobotName,
			TripID: r.TripID, OrderID: r.OrderID, At: r.CreatedAt,
		})
	}
	return out, nil
}

// Actions returns a page of the audit log: who did what, old and new.
func (s *Service) Actions(ctx context.Context, restaurantID uuid.UUID, before int64) ([]Action, error) {
	rows, err := s.store.Q().ListAuditEntries(ctx, dbq.ListAuditEntriesParams{RestaurantID: restaurantID, Before: cursor(before), MaxRows: PageSize})
	if err != nil {
		return nil, fmt.Errorf("journal: actions: %w", err)
	}
	out := make([]Action, 0, len(rows))
	for _, r := range rows {
		out = append(out, Action{
			ID: r.ID, ActorName: r.ActorName, Action: r.Action, ObjectType: deref(r.ObjectType), ObjectID: deref(r.ObjectID),
			Old: r.OldValue, New: r.NewValue, IP: deref(r.Ip), At: r.CreatedAt,
		})
	}
	return out, nil
}

// Handovers returns a page of handover attempts at tables.
func (s *Service) Handovers(ctx context.Context, restaurantID uuid.UUID, before int64) ([]Handover, error) {
	rows, err := s.store.Q().ListHandoverEntries(ctx, dbq.ListHandoverEntriesParams{RestaurantID: restaurantID, Before: cursor(before), MaxRows: PageSize})
	if err != nil {
		return nil, fmt.Errorf("journal: handovers: %w", err)
	}
	out := make([]Handover, 0, len(rows))
	for _, r := range rows {
		h := Handover{
			ID: r.ID, Result: r.Result, TableNumber: int(r.TableNumber), OrderID: r.OrderID,
			Robot: r.RobotName, Screen: r.DeviceName, At: r.CreatedAt,
		}
		if r.Tray != nil {
			v := int(*r.Tray)
			h.Tray = &v
		}
		if r.OrderNumber != nil {
			v := int(*r.OrderNumber)
			h.OrderNumber = &v
		}
		out = append(out, h)
	}
	return out, nil
}

func cursor(before int64) *int64 {
	if before <= 0 {
		return nil
	}
	return &before
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
