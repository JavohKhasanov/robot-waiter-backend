package view

import (
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/hall"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
)

// HallTable is a table with what it is waiting for (package hall).
type HallTable struct {
	ID     uuid.UUID   `json:"id"`
	Number int         `json:"number"`
	Name   i18n.Text   `json:"name"`
	Seats  *int        `json:"seats"`
	Status hall.Status `json:"status"`
	Since  *time.Time  `json:"since"`
	Orders []HallOrder `json:"orders"`
	Robot  string      `json:"robot,omitempty"`
	Call   *HallCall   `json:"call"`
}

// HallCall is the robot call open for a table.
type HallCall struct {
	ID     uuid.UUID `json:"id"`
	Status string    `json:"status"`
}

type HallOrder struct {
	ID     uuid.UUID `json:"id"`
	Number int       `json:"number"`
	Status string    `json:"status"`
}

func FromHall(ts []hall.Table) []HallTable {
	out := make([]HallTable, 0, len(ts))
	for _, t := range ts {
		v := HallTable{ID: t.ID, Number: t.Number, Name: t.Name, Seats: t.Seats, Status: t.Status, Orders: make([]HallOrder, 0, len(t.Orders)), Robot: t.Robot}
		if t.Call != nil {
			v.Call = &HallCall{ID: t.Call.ID, Status: t.Call.Status}
		}
		if !t.Since.IsZero() {
			since := t.Since
			v.Since = &since
		}
		for _, o := range t.Orders {
			v.Orders = append(v.Orders, HallOrder{ID: o.ID, Number: o.Number, Status: o.Status})
		}
		out = append(out, v)
	}
	return out
}
