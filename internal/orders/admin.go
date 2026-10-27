package orders

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
)

// The admin's view of orders (TZ 5.3.5): any day's orders and each one's
// history with who did what.

// HistoryEntry is one status change and its author.
type HistoryEntry struct {
	From      Status // empty for the first entry
	To        Status
	ActorType string // guest, staff, system
	ActorName string // staff member or screen; empty for the system
	Reason    string
	At        time.Time
}

// ListDay returns a business day's orders, newest first; no statuses means
// all of them.
func (s *Service) ListDay(ctx context.Context, restaurantID uuid.UUID, day time.Time, statuses []Status) ([]Order, error) {
	sts := make([]string, len(statuses))
	for i, st := range statuses {
		sts[i] = string(st)
	}
	rows, err := s.store.Q().ListOrderViewsForDay(ctx, dbq.ListOrderViewsForDayParams{
		RestaurantID: restaurantID, BusinessDate: day, Statuses: sts,
	})
	if err != nil {
		return nil, fmt.Errorf("orders: list day: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.Order.ID
	}
	items, err := s.store.Q().ListItemsForOrders(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("orders: list day items: %w", err)
	}
	byOrder := map[uuid.UUID][]dbq.OrderItem{}
	for _, it := range items {
		byOrder[it.OrderID] = append(byOrder[it.OrderID], it)
	}
	out := make([]Order, 0, len(rows))
	for _, r := range rows {
		out = append(out, toOrder(r.Order, r.TableNumber, r.TableName, byOrder[r.Order.ID]))
	}
	return out, nil
}

// History returns an order's status changes, oldest first. The order must
// belong to the restaurant.
func (s *Service) History(ctx context.Context, restaurantID, id uuid.UUID) (Order, []HistoryEntry, error) {
	o, err := s.Get(ctx, restaurantID, id)
	if err != nil {
		return Order{}, nil, err
	}
	rows, err := s.store.Q().ListOrderHistoryWithActors(ctx, id)
	if err != nil {
		return Order{}, nil, fmt.Errorf("orders: history: %w", err)
	}
	out := make([]HistoryEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, HistoryEntry{
			From: Status(deref(r.FromStatus)), To: Status(r.ToStatus), ActorType: r.ActorType,
			ActorName: r.ActorName, Reason: deref(r.Reason), At: r.CreatedAt,
		})
	}
	return o, out, nil
}
