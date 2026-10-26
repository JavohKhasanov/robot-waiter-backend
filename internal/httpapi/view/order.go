// Package view is the JSON shape of domain objects shared by REST
// responses and realtime messages, so both always agree.
package view

import (
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
)

type Order struct {
	ID           uuid.UUID  `json:"id"`
	Number       int        `json:"number"`
	Status       string     `json:"status"`
	Version      int        `json:"version"`
	Table        Table      `json:"table"`
	Currency     string     `json:"currency"`
	Total        int64      `json:"total"`
	GuestLocale  string     `json:"guest_locale"`
	Note         string     `json:"note,omitempty"`
	CancelReason string     `json:"cancel_reason,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	Items        []Item     `json:"items"`
}

type Table struct {
	ID     uuid.UUID `json:"id"`
	Number int       `json:"number"`
	Name   i18n.Text `json:"name"`
}

type Item struct {
	ID        uuid.UUID  `json:"id"`
	DishID    uuid.UUID  `json:"dish_id"`
	Name      i18n.Text  `json:"name"`
	UnitPrice int64      `json:"unit_price"`
	Quantity  int        `json:"quantity"`
	Note      string     `json:"note,omitempty"`
	ReadyAt   *time.Time `json:"ready_at"`
}

func FromOrder(o orders.Order) Order {
	v := Order{
		ID:           o.ID,
		Number:       o.Number,
		Status:       string(o.Status),
		Version:      o.Version,
		Table:        Table{ID: o.Table.ID, Number: o.Table.Number, Name: o.Table.Name},
		Currency:     o.Currency,
		Total:        o.Total,
		GuestLocale:  o.GuestLocale,
		Note:         o.Note,
		CancelReason: o.CancelReason,
		CreatedAt:    o.CreatedAt,
		UpdatedAt:    o.UpdatedAt,
		ClosedAt:     o.ClosedAt,
		Items:        make([]Item, 0, len(o.Items)),
	}
	for _, it := range o.Items {
		v.Items = append(v.Items, Item{
			ID:        it.ID,
			DishID:    it.DishID,
			Name:      it.Name,
			UnitPrice: it.UnitPrice,
			Quantity:  it.Quantity,
			Note:      it.Note,
			ReadyAt:   it.ReadyAt,
		})
	}
	return v
}
