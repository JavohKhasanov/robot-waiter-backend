// Package events records domain facts. A service writes events in the same
// transaction as the change they describe, so an event exists if and only if
// the change committed. Consumers (realtime push now, inventory and POS
// later) read them without touching the code that produced them.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
)

// Event types. Names are part of the contract with consumers: add new
// ones, never rename.
const (
	OrderCreated        = "order.created"
	OrderAccepted       = "order.accepted"
	OrderCookingStarted = "order.cooking_started"
	OrderItemReady      = "order.item_ready"
	OrderItemUnready    = "order.item_unready"
	OrderReady          = "order.ready"
	OrderCancelled      = "order.cancelled"
	OrderClosed         = "order.closed"
	OrderLoaded         = "order.loaded"
	OrderUnloaded       = "order.unloaded"
	OrderDelivering     = "order.delivering"
	OrderAtTable        = "order.at_table"
	OrderDelivered      = "order.delivered"
	OrderNotReceived    = "order.not_received"

	TripCreated    = "trip.created"
	TripLoaded     = "trip.loaded"
	TripReordered  = "trip.reordered"
	TripDispatched = "trip.dispatched"
	TripMoving     = "trip.moving"
	TripArrived    = "trip.arrived"
	TripWrongTray  = "trip.wrong_tray"
	TripHandover   = "trip.handover"
	TripReturning  = "trip.returning"
	TripCompleted  = "trip.completed"
	TripCancelled  = "trip.cancelled"
	TripFailed     = "trip.failed"
	TripProblem    = "trip.problem"

	CallCreated   = "call.created"
	CallSent      = "call.sent"
	CallArrived   = "call.arrived"
	CallDone      = "call.done"
	CallCancelled = "call.cancelled"
	CallFailed    = "call.failed"
)

const (
	AggregateOrder = "order"
	AggregateTrip  = "trip"
	AggregateCall  = "call"
)

// ActorType says who caused a change.
type ActorType string

const (
	ActorGuest  ActorType = "guest"
	ActorStaff  ActorType = "staff"
	ActorSystem ActorType = "system"
)

type Actor struct {
	Type ActorType
	ID   *uuid.UUID // user id once staff authenticate; nil for guests and the system
}

type Event struct {
	RestaurantID     uuid.UUID
	Type             string
	AggregateType    string
	AggregateID      uuid.UUID
	AggregateVersion int32
	Payload          any // marshalled to jsonb
	Actor            Actor
}

// Record inserts e using q, which must be bound to the caller's
// transaction, and queues a notification that Postgres delivers on commit.
func Record(ctx context.Context, q *dbq.Queries, e Event) (int64, error) {
	payload, err := json.Marshal(e.Payload)
	if err != nil {
		return 0, fmt.Errorf("events: marshal %s payload: %w", e.Type, err)
	}
	id, err := q.InsertDomainEvent(ctx, dbq.InsertDomainEventParams{
		RestaurantID:     e.RestaurantID,
		Type:             e.Type,
		AggregateType:    e.AggregateType,
		AggregateID:      e.AggregateID,
		AggregateVersion: e.AggregateVersion,
		Payload:          payload,
		ActorType:        string(e.Actor.Type),
		ActorID:          e.Actor.ID,
	})
	if err != nil {
		return 0, fmt.Errorf("events: insert %s: %w", e.Type, err)
	}
	if err := q.NotifyDomainEvent(ctx, strconv.FormatInt(id, 10)); err != nil {
		return 0, fmt.Errorf("events: notify %s: %w", e.Type, err)
	}
	return id, nil
}
