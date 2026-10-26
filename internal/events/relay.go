package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
)

// Stored is a committed event as read back from the database.
type Stored struct {
	ID               int64
	RestaurantID     uuid.UUID
	Type             string
	AggregateType    string
	AggregateID      uuid.UUID
	AggregateVersion int32
	Payload          json.RawMessage
	OccurredAt       time.Time
}

// Handler consumes events. Handlers run one at a time in commit order and
// must not block for long; slow work belongs in the handler's own goroutine.
type Handler func(ctx context.Context, e Stored)

// Relay listens for committed events (LISTEN/NOTIFY) and hands them to
// handlers. Notifications are best effort: while the relay reconnects some
// may be missed, so OnReconnect hooks let consumers ask clients to resync.
// Durable consumers (inventory, POS) will track delivery per event instead.
type Relay struct {
	connConfig  *pgx.ConnConfig
	log         *slog.Logger
	handlers    []Handler
	onReconnect []func()
	listening   chan struct{}
	once        sync.Once
}

// NewRelay uses its own connection, outside the pool, because a LISTEN
// connection is held for the life of the process.
func NewRelay(connConfig *pgx.ConnConfig, log *slog.Logger) *Relay {
	return &Relay{connConfig: connConfig, log: log, listening: make(chan struct{})}
}

// Listening is closed once the relay first starts listening.
func (r *Relay) Listening() <-chan struct{} { return r.listening }

// Subscribe and OnReconnect must be called before Run.
func (r *Relay) Subscribe(h Handler)   { r.handlers = append(r.handlers, h) }
func (r *Relay) OnReconnect(fn func()) { r.onReconnect = append(r.onReconnect, fn) }

// Run blocks until ctx ends, reconnecting with backoff on failures.
func (r *Relay) Run(ctx context.Context) error {
	const maxBackoff = 10 * time.Second
	backoff := 500 * time.Millisecond
	for attempt := 0; ; attempt++ {
		connected, err := r.listen(ctx, attempt > 0)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = 500 * time.Millisecond
		}
		r.log.Warn("events relay: connection lost, reconnecting", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (r *Relay) listen(ctx context.Context, reconnect bool) (connected bool, err error) {
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, err := pgx.ConnectConfig(connectCtx, r.connConfig)
	cancel()
	if err != nil {
		return false, fmt.Errorf("connect: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if cerr := conn.Close(closeCtx); cerr != nil {
			r.log.Debug("events relay: close connection", "err", cerr)
		}
	}()

	q := dbq.New(conn)
	if err := q.ListenDomainEvents(ctx); err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	r.log.Info("events relay: listening")
	r.once.Do(func() { close(r.listening) })
	if reconnect {
		for _, fn := range r.onReconnect {
			fn()
		}
	}

	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return true, fmt.Errorf("wait: %w", err)
		}
		id, err := strconv.ParseInt(n.Payload, 10, 64)
		if err != nil {
			r.log.Error("events relay: bad notification payload", "payload", n.Payload)
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		row, err := q.GetDomainEvent(readCtx, id)
		cancel()
		if errors.Is(err, pgx.ErrNoRows) {
			r.log.Debug("events relay: event already gone", "id", id) // e.g. demo reset
			continue
		}
		if err != nil {
			return true, fmt.Errorf("read event %d: %w", id, err)
		}
		r.dispatch(ctx, Stored{
			ID:               row.ID,
			RestaurantID:     row.RestaurantID,
			Type:             row.Type,
			AggregateType:    row.AggregateType,
			AggregateID:      row.AggregateID,
			AggregateVersion: row.AggregateVersion,
			Payload:          row.Payload,
			OccurredAt:       row.OccurredAt,
		})
	}
}

func (r *Relay) dispatch(ctx context.Context, e Stored) {
	for _, h := range r.handlers {
		func() {
			defer func() {
				if p := recover(); p != nil {
					r.log.Error("events relay: handler panicked", "event", e.Type, "id", e.ID, "panic", p)
				}
			}()
			h(ctx, e)
		}()
	}
}
