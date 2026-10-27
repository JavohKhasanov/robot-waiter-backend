// Package db owns the Postgres pool. Services get a *Store and open
// transactions only through Store.InTx so boundaries stay explicit.
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
)

// Store gives services query access and the single way to open a
// transaction.
type Store struct {
	pool *pgxpool.Pool
	q    *dbq.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: dbq.New(pool)}
}

// Q runs queries outside a transaction. Use it for single-statement reads.
func (s *Store) Q() *dbq.Queries { return s.q }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// ConnConfig returns a copy of the connection settings, for components
// that need a dedicated connection (LISTEN).
func (s *Store) ConnConfig() *pgx.ConnConfig { return s.pool.Config().ConnConfig }

// InTx runs fn in one transaction. It commits when fn returns nil and rolls
// back otherwise, including on panic.
func (s *Store) InTx(ctx context.Context, fn func(q *dbq.Queries) error) (err error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("db: begin: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx)) // re-panicking; the panic carries the cause
			panic(p)
		}
		if err != nil {
			if rbErr := tx.Rollback(context.WithoutCancel(ctx)); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
				err = errors.Join(err, fmt.Errorf("db: rollback: %w", rbErr))
			}
		}
	}()

	if err = fn(s.q.WithTx(tx)); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: commit: %w", err)
	}
	return nil
}

// Open creates a pool with server-side timeouts so a stuck query or an
// abandoned transaction cannot hold connections forever.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: parse url: %w", err)
	}
	cfg.MaxConns = 10
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	rp := cfg.ConnConfig.RuntimeParams
	rp["application_name"] = "robot-waiter"
	rp["statement_timeout"] = "5000"                    // ms
	rp["idle_in_transaction_session_timeout"] = "15000" // ms
	rp["timezone"] = "UTC"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: create pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}

// IsUnique reports whether err is a unique violation of constraint.
func IsUnique(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
