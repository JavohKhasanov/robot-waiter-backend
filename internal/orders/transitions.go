package orders

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

// plan is what a kitchen action decided after looking at the locked order.
// A plan without events changes nothing: no version bump, no history, no
// notification. Two cooks tapping the same button produce one event.
type plan struct {
	to     Status
	reason *string
	events []planEvent
}

type planEvent struct {
	typ     string
	payload map[string]any
}

func (p plan) noop() bool { return len(p.events) == 0 }

// Accept: the kitchen has seen the order.
func (s *Service) Accept(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (Order, error) {
	return s.mutate(ctx, restaurantID, id, actor, func(_ *dbq.Queries, cur dbq.Order, _ []dbq.OrderItem) (plan, error) {
		return advance(Status(cur.Status), StatusAccepted, events.OrderAccepted, "accept")
	})
}

// StartCooking: work on the order has begun. On a new order it is the
// board's one tap that accepts it too; both steps go into the history.
func (s *Service) StartCooking(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (Order, error) {
	return s.mutate(ctx, restaurantID, id, actor, func(_ *dbq.Queries, cur dbq.Order, _ []dbq.OrderItem) (plan, error) {
		from := Status(cur.Status)
		if from == StatusNew {
			return plan{to: StatusCooking, events: startEvents(from)}, nil
		}
		return advance(from, StatusCooking, events.OrderCookingStarted, "start cooking")
	})
}

// MarkItemReady marks one dish done. The first one accepts the order and
// starts cooking if the cook skipped those steps; the last one makes the
// order ready.
func (s *Service) MarkItemReady(ctx context.Context, restaurantID, id, itemID uuid.UUID, actor events.Actor) (Order, error) {
	return s.mutate(ctx, restaurantID, id, actor, func(q *dbq.Queries, cur dbq.Order, items []dbq.OrderItem) (plan, error) {
		from := Status(cur.Status)
		item, err := findItem(items, itemID)
		if err != nil {
			return plan{}, err
		}
		if item.ReadyAt != nil {
			return plan{to: from}, nil
		}
		if from != StatusNew && from != StatusAccepted && from != StatusCooking {
			return plan{}, transitionConflict(from, "mark an item ready")
		}

		now := s.clock.Now()
		if _, err := q.SetItemReadyAt(ctx, dbq.SetItemReadyAtParams{ReadyAt: &now, OrderID: cur.ID, ID: itemID}); err != nil {
			return plan{}, fmt.Errorf("orders: set item ready: %w", err)
		}

		p := plan{to: StatusCooking, events: startEvents(from)}
		p.events = append(p.events, itemEvent(events.OrderItemReady, item))
		if allReady(items, itemID) {
			p.events = append(p.events, statusEvent(events.OrderReady, p.to, StatusReady))
			p.to = StatusReady
		}
		return p, nil
	})
}

// UnmarkItemReady undoes a mistaken tap. A ready order goes back to cooking.
func (s *Service) UnmarkItemReady(ctx context.Context, restaurantID, id, itemID uuid.UUID, actor events.Actor) (Order, error) {
	return s.mutate(ctx, restaurantID, id, actor, func(q *dbq.Queries, cur dbq.Order, items []dbq.OrderItem) (plan, error) {
		from := Status(cur.Status)
		item, err := findItem(items, itemID)
		if err != nil {
			return plan{}, err
		}
		if item.ReadyAt == nil {
			return plan{to: from}, nil
		}
		if from != StatusCooking && from != StatusReady {
			return plan{}, transitionConflict(from, "undo a ready item")
		}

		if _, err := q.SetItemReadyAt(ctx, dbq.SetItemReadyAtParams{ReadyAt: nil, OrderID: cur.ID, ID: itemID}); err != nil {
			return plan{}, fmt.Errorf("orders: clear item ready: %w", err)
		}
		p := plan{to: from, events: []planEvent{itemEvent(events.OrderItemUnready, item)}}
		if from == StatusReady {
			p.to = StatusCooking
			reason := "item marked not ready"
			p.reason = &reason
		}
		return p, nil
	})
}

// MarkReady marks every remaining dish done at once.
func (s *Service) MarkReady(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (Order, error) {
	return s.mutate(ctx, restaurantID, id, actor, func(q *dbq.Queries, cur dbq.Order, items []dbq.OrderItem) (plan, error) {
		from := Status(cur.Status)
		if from.Reached(StatusReady) {
			return plan{to: from}, nil
		}
		if from != StatusNew && from != StatusAccepted && from != StatusCooking {
			return plan{}, transitionConflict(from, "mark the order ready")
		}

		if _, err := q.SetAllItemsReady(ctx, dbq.SetAllItemsReadyParams{OrderID: cur.ID, ReadyAt: ptr(s.clock.Now())}); err != nil {
			return plan{}, fmt.Errorf("orders: set all items ready: %w", err)
		}
		p := plan{to: StatusReady, events: startEvents(from)}
		from = StatusCooking
		// One event per dish, so consumers such as inventory see every dish.
		for _, it := range items {
			if it.ReadyAt == nil {
				p.events = append(p.events, itemEvent(events.OrderItemReady, it))
			}
		}
		p.events = append(p.events, statusEvent(events.OrderReady, from, StatusReady))
		return p, nil
	})
}

// Cancel stops an order before cooking finishes. A reason is required.
func (s *Service) Cancel(ctx context.Context, restaurantID, id uuid.UUID, reason string, actor events.Actor) (Order, error) {
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return Order{}, apperr.Validation(map[string]string{"reason": "required"})
	case utf8.RuneCountInString(reason) > maxReason:
		return Order{}, apperr.Validation(map[string]string{"reason": fmt.Sprintf("at most %d characters", maxReason)})
	}
	return s.mutate(ctx, restaurantID, id, actor, func(_ *dbq.Queries, cur dbq.Order, _ []dbq.OrderItem) (plan, error) {
		from := Status(cur.Status)
		if from == StatusCancelled {
			return plan{to: from}, nil
		}
		if !CanTransition(from, StatusCancelled) {
			return plan{}, transitionConflict(from, "cancel")
		}
		ev := statusEvent(events.OrderCancelled, from, StatusCancelled)
		ev.payload["reason"] = reason
		return plan{to: StatusCancelled, reason: &reason, events: []planEvent{ev}}, nil
	})
}

// TransitionInTx moves an order to `to` inside the caller's transaction, so
// trips change orders and themselves atomically. A target the order has
// already reached is a no-op; a step the state machine forbids is a conflict.
func (s *Service) TransitionInTx(ctx context.Context, q *dbq.Queries, restaurantID, id uuid.UUID, to Status, eventType string, actor events.Actor, reason string) error {
	cur, err := q.GetOrderForUpdate(ctx, dbq.GetOrderForUpdateParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return apperr.NotFound("order_not_found", "order not found")
	}
	if err != nil {
		return fmt.Errorf("orders: lock %s: %w", id, err)
	}
	from := Status(cur.Status)
	if from == to {
		return nil
	}
	if !CanTransition(from, to) {
		if from.Reached(to) && progress[to] > progress[StatusReady] {
			return nil // a later step already happened
		}
		return transitionConflict(from, "move to "+string(to))
	}
	p := plan{to: to, events: []planEvent{statusEvent(eventType, from, to)}}
	if reason != "" {
		p.reason = &reason
		p.events[0].payload["reason"] = reason
	}
	return s.apply(ctx, q, restaurantID, cur, p, actor)
}

type decideFunc func(q *dbq.Queries, cur dbq.Order, items []dbq.OrderItem) (plan, error)

// mutate is the single write path for existing orders: lock the row,
// decide, and when something changed bump the version once, append
// history and record events, all in one transaction.
func (s *Service) mutate(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor, decide decideFunc) (Order, error) {
	var out Order
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		cur, err := q.GetOrderForUpdate(ctx, dbq.GetOrderForUpdateParams{RestaurantID: restaurantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("order_not_found", "order not found")
		}
		if err != nil {
			return fmt.Errorf("orders: lock %s: %w", id, err)
		}
		items, err := q.ListOrderItems(ctx, id)
		if err != nil {
			return fmt.Errorf("orders: items of %s: %w", id, err)
		}

		p, err := decide(q, cur, items)
		if err != nil {
			return err
		}
		if !p.noop() {
			if err := s.apply(ctx, q, restaurantID, cur, p, actor); err != nil {
				return err
			}
		}
		out, err = load(ctx, q, restaurantID, id)
		return err
	})
	return out, err
}

func (s *Service) apply(ctx context.Context, q *dbq.Queries, restaurantID uuid.UUID, cur dbq.Order, p plan, actor events.Actor) error {
	from := Status(cur.Status)
	var cancelReason *string
	if p.to == StatusCancelled {
		cancelReason = p.reason
	}
	if err := q.UpdateOrderState(ctx, dbq.UpdateOrderStateParams{
		Status: string(p.to), CancelReason: cancelReason, RestaurantID: restaurantID, ID: cur.ID,
	}); err != nil {
		return fmt.Errorf("orders: update %s: %w", cur.ID, err)
	}
	if p.to != from {
		if err := q.InsertStatusHistory(ctx, dbq.InsertStatusHistoryParams{
			OrderID:    cur.ID,
			FromStatus: ptr(string(from)),
			ToStatus:   string(p.to),
			ActorType:  string(actor.Type),
			ActorID:    actor.ID,
			Reason:     p.reason,
		}); err != nil {
			return fmt.Errorf("orders: history %s: %w", cur.ID, err)
		}
	}
	for _, e := range p.events {
		if _, err := events.Record(ctx, q, events.Event{
			RestaurantID:     restaurantID,
			Type:             e.typ,
			AggregateType:    events.AggregateOrder,
			AggregateID:      cur.ID,
			AggregateVersion: cur.Version + 1,
			Payload:          e.payload,
			Actor:            actor,
		}); err != nil {
			return err
		}
	}
	return nil
}

// advance handles a plain forward step: no-op if already there, conflict
// if the step is not allowed from the current status.
func advance(from, to Status, eventType, action string) (plan, error) {
	if from.Reached(to) {
		return plan{to: from}, nil
	}
	if !CanTransition(from, to) {
		return plan{}, transitionConflict(from, action)
	}
	return plan{to: to, events: []planEvent{statusEvent(eventType, from, to)}}, nil
}

// startEvents brings a new or accepted order to cooking one recorded step
// at a time, so skipping a tap on the board leaves no gap in the history.
func startEvents(from Status) []planEvent {
	var evs []planEvent
	if from == StatusNew {
		evs = append(evs, statusEvent(events.OrderAccepted, StatusNew, StatusAccepted))
		from = StatusAccepted
	}
	if from == StatusAccepted {
		evs = append(evs, statusEvent(events.OrderCookingStarted, StatusAccepted, StatusCooking))
	}
	return evs
}

func statusEvent(typ string, from, to Status) planEvent {
	return planEvent{typ: typ, payload: map[string]any{"from": from, "to": to}}
}

func itemEvent(typ string, it dbq.OrderItem) planEvent {
	return planEvent{typ: typ, payload: map[string]any{
		"item_id":  it.ID,
		"dish_id":  it.DishID,
		"quantity": it.Quantity,
	}}
}

func findItem(items []dbq.OrderItem, id uuid.UUID) (dbq.OrderItem, error) {
	for _, it := range items {
		if it.ID == id {
			return it, nil
		}
	}
	return dbq.OrderItem{}, apperr.NotFound("order_item_not_found", "item not found in this order")
}

// allReady reports whether every item is ready once justReady is.
func allReady(items []dbq.OrderItem, justReady uuid.UUID) bool {
	for _, it := range items {
		if it.ID != justReady && it.ReadyAt == nil {
			return false
		}
	}
	return true
}

func transitionConflict(from Status, action string) error {
	return apperr.Conflict("invalid_transition", fmt.Sprintf("cannot %s: order is %s", action, from))
}

func ptr[T any](v T) *T { return &v }
