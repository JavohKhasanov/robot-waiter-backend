package realtime

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

type OrderLoader interface {
	Get(ctx context.Context, restaurantID, id uuid.UUID) (orders.Order, error)
}

type TripLoader interface {
	Get(ctx context.Context, restaurantID, id uuid.UUID) (trips.Trip, error)
}

type RobotLoader interface {
	Get(ctx context.Context, restaurantID, id uuid.UUID) (robots.Robot, error)
}

// Projector turns committed events into messages carrying the aggregate's
// full current state. Clients replace their copy by id and ignore older
// versions, so duplicates and reordering are harmless.
type Projector struct {
	hub    *Hub
	orders OrderLoader
	trips  TripLoader
	robots RobotLoader
	log    *slog.Logger
	// Calls loads robot calls; nil leaves their events unpublished.
	Calls CallLoader
}

type CallLoader interface {
	Get(ctx context.Context, restaurantID, id uuid.UUID) (calls.Call, error)
}

func NewProjector(hub *Hub, orders OrderLoader, trips TripLoader, robots RobotLoader, log *slog.Logger) *Projector {
	return &Projector{hub: hub, orders: orders, trips: trips, robots: robots, log: log}
}

func (p *Projector) Handle(ctx context.Context, e events.Stored) {
	switch e.AggregateType {
	case events.AggregateOrder:
		p.order(ctx, e)
	case events.AggregateTrip:
		p.trip(ctx, e)
	case events.AggregateCall:
		p.call(ctx, e)
	}
}

// call goes to the kitchen's hall view and to the robot's screen, which
// shows the table it was called to.
func (p *Projector) call(ctx context.Context, e events.Stored) {
	if p.Calls == nil {
		return
	}
	c, err := p.Calls.Get(ctx, e.RestaurantID, e.AggregateID)
	if err != nil {
		p.log.Error("realtime: load call for event", "event", e.Type, "id", e.ID, "err", err)
		return
	}
	v := view.FromCall(c)
	p.hub.Publish(Message{Type: e.Type, Channel: ChannelKitchen, EventID: e.ID, Data: v})
	if c.RobotID != nil {
		p.hub.Publish(Message{Type: e.Type, Channel: RobotChannel(*c.RobotID), EventID: e.ID, Data: v})
	}
}

func (p *Projector) order(ctx context.Context, e events.Stored) {
	o, err := p.orders.Get(ctx, e.RestaurantID, e.AggregateID)
	if ae, ok := apperr.As(err); ok && ae.Kind == apperr.KindNotFound {
		return // deleted since (demo reset)
	}
	if err != nil {
		p.log.Error("realtime: load order for event", "event", e.Type, "id", e.ID, "err", err)
		return
	}
	data := view.FromOrder(o)
	for _, ch := range []string{ChannelKitchen, GuestChannel(o.ID)} {
		p.hub.Publish(Message{Type: e.Type, Channel: ch, EventID: e.ID, Data: data})
	}
}

// trip goes to the kitchen in full and to the robot's own screen as the
// guest-safe view.
func (p *Projector) trip(ctx context.Context, e events.Stored) {
	t, err := p.trips.Get(ctx, e.RestaurantID, e.AggregateID)
	if ae, ok := apperr.As(err); ok && ae.Kind == apperr.KindNotFound {
		return
	}
	if err != nil {
		p.log.Error("realtime: load trip for event", "event", e.Type, "id", e.ID, "err", err)
		return
	}
	r, err := p.robots.Get(ctx, e.RestaurantID, t.RobotID)
	if err != nil {
		p.log.Error("realtime: load robot for event", "event", e.Type, "id", e.ID, "err", err)
		return
	}
	p.hub.Publish(Message{Type: e.Type, Channel: ChannelKitchen, EventID: e.ID, Data: view.FromTrip(t), Detail: e.Payload})
	p.hub.Publish(Message{Type: e.Type, Channel: RobotChannel(t.RobotID), EventID: e.ID, Data: view.FromRobotTrip(t, r.Trays)})
}

// Resync tells every client to reload, e.g. after the relay reconnected
// and may have missed events.
func (p *Projector) Resync() {
	p.hub.Broadcast(Message{Type: MessageResync})
}

func jsonMessage(m Message) ([]byte, error) { return json.Marshal(m) }
