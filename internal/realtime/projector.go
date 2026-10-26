package realtime

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

type OrderLoader interface {
	Get(ctx context.Context, restaurantID, id uuid.UUID) (orders.Order, error)
}

// Projector turns committed order events into messages carrying the
// order's full current state. Clients replace their copy by id and ignore
// older versions, so duplicates and reordering are harmless.
type Projector struct {
	hub    *Hub
	orders OrderLoader
	log    *slog.Logger
}

func NewProjector(hub *Hub, orders OrderLoader, log *slog.Logger) *Projector {
	return &Projector{hub: hub, orders: orders, log: log}
}

func (p *Projector) Handle(ctx context.Context, e events.Stored) {
	if e.AggregateType != events.AggregateOrder {
		return
	}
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

// Resync tells every client to reload, e.g. after the relay reconnected
// and may have missed events.
func (p *Projector) Resync() {
	p.hub.Broadcast(Message{Type: MessageResync})
}

func jsonMessage(m Message) ([]byte, error) { return json.Marshal(m) }
