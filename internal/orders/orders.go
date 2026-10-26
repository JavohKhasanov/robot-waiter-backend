// Package orders owns the order lifecycle: creation from the guest screen,
// kitchen progress and the status history. Every change runs in one
// transaction that also writes status history and domain events.
package orders

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

const (
	maxLines       = 50
	maxQuantity    = 99
	maxItemNote    = 200
	maxOrderNote   = 500
	maxReason      = 300
	idempotencyKey = "orders_restaurant_id_idempotency_key_key"
)

var keyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)

type Order struct {
	ID           uuid.UUID
	Number       int
	BusinessDate time.Time
	Status       Status
	Version      int
	Table        TableRef
	Currency     string
	Total        int64
	GuestLocale  string
	Note         string
	CancelReason string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	ClosedAt     *time.Time
	Items        []Item
}

type TableRef struct {
	ID     uuid.UUID
	Number int
	Name   i18n.Text
}

type Item struct {
	ID        uuid.UUID
	DishID    uuid.UUID
	Position  int
	Name      i18n.Text // snapshot at order time
	UnitPrice int64     // snapshot at order time, minor units
	Quantity  int
	Note      string
	ReadyAt   *time.Time
}

type CreateInput struct {
	TableID        uuid.UUID
	Locale         string
	Note           string
	Items          []CreateItem
	IdempotencyKey string
	// Actor placed the order; for robot screens the paired device.
	Actor events.Actor
}

type CreateItem struct {
	DishID   uuid.UUID `json:"d"`
	Quantity int       `json:"q"`
	Note     string    `json:"n"`
}

type Service struct {
	store *db.Store
	clock clock.Clock
}

func NewService(store *db.Store, clk clock.Clock) *Service {
	return &Service{store: store, clock: clk}
}

// Create places a guest order. It is idempotent on in.IdempotencyKey: a
// repeated request with the same body returns the first order and
// replayed=true; the same key with a different body is refused.
func (s *Service) Create(ctx context.Context, r restaurant.Restaurant, in CreateInput) (o Order, replayed bool, err error) {
	in, err = normalize(in)
	if err != nil {
		return Order{}, false, err
	}
	in.Locale = r.Locale(in.Locale)
	hash := requestHash(in)

	if o, found, err := s.replay(ctx, r.ID, in.IdempotencyKey, hash); err != nil || found {
		return o, found, err
	}

	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		var txErr error
		o, txErr = s.insert(ctx, q, r, in, hash)
		return txErr
	})
	if isUniqueViolation(err, idempotencyKey) {
		// A concurrent request with the same key won the race; its
		// transaction rolled ours back, including the order number.
		o, found, rerr := s.replay(ctx, r.ID, in.IdempotencyKey, hash)
		if rerr != nil {
			return Order{}, false, rerr
		}
		if found {
			return o, true, nil
		}
	}
	if err != nil {
		return Order{}, false, err
	}
	return o, false, nil
}

func (s *Service) replay(ctx context.Context, restaurantID uuid.UUID, key string, hash []byte) (Order, bool, error) {
	existing, err := s.store.Q().GetOrderByIdempotencyKey(ctx, dbq.GetOrderByIdempotencyKeyParams{
		RestaurantID: restaurantID, IdempotencyKey: key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, false, nil
	}
	if err != nil {
		return Order{}, false, fmt.Errorf("orders: lookup idempotency key: %w", err)
	}
	if string(existing.RequestHash) != string(hash) {
		return Order{}, false, apperr.Unprocessable("idempotency_key_reused",
			"this Idempotency-Key was already used for a different order")
	}
	o, err := s.Get(ctx, restaurantID, existing.ID)
	return o, true, err
}

func (s *Service) insert(ctx context.Context, q *dbq.Queries, r restaurant.Restaurant, in CreateInput, hash []byte) (Order, error) {
	table, err := q.GetActiveTable(ctx, dbq.GetActiveTableParams{RestaurantID: r.ID, ID: in.TableID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, apperr.Validation(map[string]string{"table_id": "unknown or inactive table"})
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: load table: %w", err)
	}

	dishIDs := make([]uuid.UUID, 0, len(in.Items))
	for _, it := range in.Items {
		dishIDs = append(dishIDs, it.DishID)
	}
	rows, err := q.ListDishesForOrder(ctx, dbq.ListDishesForOrderParams{RestaurantID: r.ID, Ids: dishIDs})
	if err != nil {
		return Order{}, fmt.Errorf("orders: load dishes: %w", err)
	}
	dishes := make(map[uuid.UUID]dbq.ListDishesForOrderRow, len(rows))
	for _, d := range rows {
		dishes[d.ID] = d
	}

	// Prices come from the menu now, never from the client.
	var total int64
	problems := map[string]string{}
	for i, it := range in.Items {
		d, ok := dishes[it.DishID]
		switch {
		case !ok || !d.IsActive:
			problems[fmt.Sprintf("items[%d].dish_id", i)] = "dish is not on the menu"
		case !d.IsAvailable:
			problems[fmt.Sprintf("items[%d].dish_id", i)] = "dish is not available now"
		default:
			total += d.Price * int64(it.Quantity)
		}
	}
	if len(problems) > 0 {
		e := apperr.Validation(problems)
		e.Code = "items_unavailable"
		return Order{}, e
	}

	now := s.clock.Now()
	businessDate := r.BusinessDate(now)
	number, err := q.NextOrderNumber(ctx, dbq.NextOrderNumberParams{RestaurantID: r.ID, BusinessDate: businessDate})
	if err != nil {
		return Order{}, fmt.Errorf("orders: next number: %w", err)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Order{}, fmt.Errorf("orders: new id: %w", err)
	}
	if err := q.InsertOrder(ctx, dbq.InsertOrderParams{
		ID:             id,
		RestaurantID:   r.ID,
		BusinessDate:   businessDate,
		Number:         number,
		TableID:        table.ID,
		Currency:       r.Currency,
		Total:          total,
		GuestLocale:    in.Locale,
		Note:           emptyToNil(in.Note),
		IdempotencyKey: in.IdempotencyKey,
		RequestHash:    hash,
	}); err != nil {
		return Order{}, fmt.Errorf("orders: insert order: %w", err)
	}

	for i, it := range in.Items {
		itemID, err := uuid.NewV7()
		if err != nil {
			return Order{}, fmt.Errorf("orders: new item id: %w", err)
		}
		d := dishes[it.DishID]
		if err := q.InsertOrderItem(ctx, dbq.InsertOrderItemParams{
			ID:           itemID,
			OrderID:      id,
			DishID:       d.ID,
			Position:     int32(i),
			NameSnapshot: d.Name,
			UnitPrice:    d.Price,
			Quantity:     int32(it.Quantity),
			Note:         emptyToNil(it.Note),
		}); err != nil {
			return Order{}, fmt.Errorf("orders: insert item %d: %w", i, err)
		}
	}

	actor := in.Actor
	if actor.Type == "" {
		actor.Type = events.ActorGuest
	}
	if err := q.InsertStatusHistory(ctx, dbq.InsertStatusHistoryParams{
		OrderID: id, ToStatus: string(StatusNew), ActorType: string(actor.Type), ActorID: actor.ID,
	}); err != nil {
		return Order{}, fmt.Errorf("orders: insert history: %w", err)
	}
	if _, err := events.Record(ctx, q, events.Event{
		RestaurantID:     r.ID,
		Type:             events.OrderCreated,
		AggregateType:    events.AggregateOrder,
		AggregateID:      id,
		AggregateVersion: 1,
		Payload: map[string]any{
			"number":       number,
			"table_number": table.Number,
			"total":        total,
			"currency":     r.Currency,
			"lines":        len(in.Items),
		},
		Actor: actor,
	}); err != nil {
		return Order{}, err
	}

	return load(ctx, q, r.ID, id)
}

// Get returns one order with its table and items.
func (s *Service) Get(ctx context.Context, restaurantID, id uuid.UUID) (Order, error) {
	return load(ctx, s.store.Q(), restaurantID, id)
}

// ListKitchen returns the orders on the kitchen board, oldest first.
func (s *Service) ListKitchen(ctx context.Context, restaurantID uuid.UUID) ([]Order, error) {
	statuses := make([]string, len(KitchenStatuses))
	for i, st := range KitchenStatuses {
		statuses[i] = string(st)
	}
	rows, err := s.store.Q().ListOrderViewsByStatus(ctx, dbq.ListOrderViewsByStatusParams{
		RestaurantID: restaurantID, Statuses: statuses,
	})
	if err != nil {
		return nil, fmt.Errorf("orders: list kitchen: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.Order.ID
	}
	items, err := s.store.Q().ListItemsForOrders(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("orders: list kitchen items: %w", err)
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

func load(ctx context.Context, q *dbq.Queries, restaurantID, id uuid.UUID) (Order, error) {
	row, err := q.GetOrderView(ctx, dbq.GetOrderViewParams{RestaurantID: restaurantID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, apperr.NotFound("order_not_found", "order not found")
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: load %s: %w", id, err)
	}
	items, err := q.ListOrderItems(ctx, id)
	if err != nil {
		return Order{}, fmt.Errorf("orders: load items of %s: %w", id, err)
	}
	return toOrder(row.Order, row.TableNumber, row.TableName, items), nil
}

func toOrder(o dbq.Order, tableNumber int32, tableName i18n.Text, items []dbq.OrderItem) Order {
	out := Order{
		ID:           o.ID,
		Number:       int(o.Number),
		BusinessDate: o.BusinessDate,
		Status:       Status(o.Status),
		Version:      int(o.Version),
		Table:        TableRef{ID: o.TableID, Number: int(tableNumber), Name: tableName},
		Currency:     o.Currency,
		Total:        o.Total,
		GuestLocale:  o.GuestLocale,
		Note:         deref(o.Note),
		CancelReason: deref(o.CancelReason),
		CreatedAt:    o.CreatedAt,
		UpdatedAt:    o.UpdatedAt,
		ClosedAt:     o.ClosedAt,
		Items:        make([]Item, 0, len(items)),
	}
	for _, it := range items {
		out.Items = append(out.Items, Item{
			ID:        it.ID,
			DishID:    it.DishID,
			Position:  int(it.Position),
			Name:      it.NameSnapshot,
			UnitPrice: it.UnitPrice,
			Quantity:  int(it.Quantity),
			Note:      deref(it.Note),
			ReadyAt:   it.ReadyAt,
		})
	}
	return out
}

// normalize trims and validates input; all problems are reported at once.
func normalize(in CreateInput) (CreateInput, error) {
	problems := map[string]string{}
	in.IdempotencyKey = strings.TrimSpace(in.IdempotencyKey)
	if !keyRe.MatchString(in.IdempotencyKey) {
		problems["idempotency_key"] = "Idempotency-Key header must be 8-100 characters of letters, digits, - or _"
	}
	if in.TableID == uuid.Nil {
		problems["table_id"] = "required"
	}
	in.Locale = strings.TrimSpace(in.Locale)
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > maxOrderNote {
		problems["note"] = fmt.Sprintf("at most %d characters", maxOrderNote)
	}
	switch {
	case len(in.Items) == 0:
		problems["items"] = "order has no items"
	case len(in.Items) > maxLines:
		problems["items"] = fmt.Sprintf("at most %d lines", maxLines)
	}
	for i := range in.Items {
		it := &in.Items[i]
		it.Note = strings.TrimSpace(it.Note)
		if it.DishID == uuid.Nil {
			problems[fmt.Sprintf("items[%d].dish_id", i)] = "required"
		}
		if it.Quantity < 1 || it.Quantity > maxQuantity {
			problems[fmt.Sprintf("items[%d].quantity", i)] = fmt.Sprintf("must be 1-%d", maxQuantity)
		}
		if utf8.RuneCountInString(it.Note) > maxItemNote {
			problems[fmt.Sprintf("items[%d].note", i)] = fmt.Sprintf("at most %d characters", maxItemNote)
		}
	}
	if len(problems) > 0 {
		return in, apperr.Validation(problems)
	}
	return in, nil
}

// requestHash fingerprints what the guest asked for, so a reused
// idempotency key with a different order is caught.
func requestHash(in CreateInput) []byte {
	b, err := json.Marshal(struct {
		Table  uuid.UUID    `json:"t"`
		Locale string       `json:"l"`
		Note   string       `json:"n"`
		Items  []CreateItem `json:"i"`
	}{in.TableID, in.Locale, in.Note, in.Items})
	if err != nil {
		// Marshalling these plain types cannot fail.
		panic(fmt.Sprintf("orders: request hash: %v", err))
	}
	sum := sha256.Sum256(b)
	return sum[:]
}

func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

func emptyToNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
