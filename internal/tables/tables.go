// Package tables manages dining tables.
package tables

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

type Table struct {
	ID     uuid.UUID
	Number int
	Name   i18n.Text // area or label, e.g. "Terrace"
	Seats  *int
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

func (s *Service) ListActive(ctx context.Context, restaurantID uuid.UUID) ([]Table, error) {
	rows, err := s.store.Q().ListActiveTables(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("tables: list: %w", err)
	}
	out := make([]Table, 0, len(rows))
	for _, r := range rows {
		t := Table{ID: r.ID, Number: int(r.Number), Name: r.Name}
		if r.Seats != nil {
			v := int(*r.Seats)
			t.Seats = &v
		}
		out = append(out, t)
	}
	return out, nil
}
