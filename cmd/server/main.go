package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sync/errgroup"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/guest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/kitchen"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/config"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/httpx"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/realtime"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := newLogger(cfg)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool)
	clk := clock.System{}

	restaurants := restaurant.NewService(store)
	menuSvc := menu.NewService(store)
	tablesSvc := tables.NewService(store)
	ordersSvc := orders.NewService(store, clk)

	// Committed domain events -> realtime push. The relay and the HTTP
	// server live and stop together.
	g, gctx := errgroup.WithContext(ctx)
	hub := realtime.NewHub(log)
	projector := realtime.NewProjector(hub, ordersSvc, log)
	relay := events.NewRelay(pool.Config().ConnConfig, log)
	relay.Subscribe(projector.Handle)
	relay.OnReconnect(projector.Resync)

	e := httpx.New(log, httpx.Options{
		CORSOrigins:       cfg.CORSOrigins,
		RequestTimeout:    cfg.RequestTimeout,
		NoTimeoutPrefixes: []string{"/api/v1/ws"},
	})
	httpapi.Register(e, httpapi.Deps{
		DB:       store,
		MediaDir: cfg.MediaDir,
		WS:       hub.Handler(gctx, cfg.CORSOrigins),
		Guest: &guest.Handler{
			Restaurants: restaurants,
			Menu:        menuSvc,
			Tables:      tablesSvc,
			Orders:      ordersSvc,
			Clock:       clk,
		},
		Kitchen: &kitchen.Handler{
			Restaurants: restaurants,
			Orders:      ordersSvc,
			Clock:       clk,
		},
	})

	g.Go(func() error { return relay.Run(gctx) })
	g.Go(func() error { return httpx.Serve(gctx, log, cfg.HTTPAddr, e, cfg.ShutdownTimeout) })
	return g.Wait()
}

func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}
