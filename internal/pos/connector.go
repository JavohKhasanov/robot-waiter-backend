// Package pos is the boundary to external point-of-sale systems.
//
// Order code never calls a Connector. A consumer of domain events pushes
// orders out, and bill-closed notifications come back in through the orders
// service like any other actor. Real connectors live in their own
// subpackages and implement Connector; the system runs standalone with Noop.
package pos

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type Connector interface {
	// Name identifies the connector in logs and settings, e.g. "noop".
	Name() string

	// PushOrder sends an order to the external system and returns its id
	// there. Must be idempotent on o.ID: a repeated push returns the same ref.
	PushOrder(ctx context.Context, o Order) (ExternalRef, error)

	// PullMenu reads the external menu. Connectors whose POS does not own
	// the menu return ErrNotSupported.
	PullMenu(ctx context.Context) (Menu, error)

	// Run delivers bill-closed notifications to sink until ctx ends. Polling
	// connectors poll here; webhook connectors wait for their handler.
	Run(ctx context.Context, sink BillClosedSink) error
}

type BillClosedSink interface {
	BillClosed(ctx context.Context, ev BillClosed) error
}

type ExternalRef string

type Order struct {
	ID          uuid.UUID
	Number      int
	TableNumber int
	Currency    string
	Total       int64 // minor units
	Items       []OrderItem
	CreatedAt   time.Time
}

type OrderItem struct {
	DishID    uuid.UUID
	Name      string
	UnitPrice int64
	Quantity  int
	Note      string
}

type Menu struct {
	Currency string
	Items    []MenuItem
}

type MenuItem struct {
	ExternalID string
	Category   string
	Name       map[string]string // locale -> text
	Price      int64
	Available  bool
}

type BillClosed struct {
	OrderRef ExternalRef
	ClosedAt time.Time
	Total    int64
	Currency string
}

var ErrNotSupported = errors.New("pos: not supported by connector")
