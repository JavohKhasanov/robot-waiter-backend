package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/hall"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/admin"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/guest"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/kitchen"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/linkapi"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/public"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/journal"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/menu"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/config"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/httpx"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/realtime"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/reports"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robotlink"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/staff"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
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

	tokens, err := auth.NewTokens(cfg.JWTSecret, cfg.AccessTTL, clk)
	if err != nil {
		return err
	}
	// 5 failed sign-ins per login and IP within 15 minutes (TZ 10).
	authSvc := auth.NewService(store, tokens, clk, cfg.RefreshTTL, auth.NewLimiter(5, 15*time.Minute))
	devicesSvc := devices.NewService(store, authSvc, clk)
	robotsSvc := robots.NewService(store, clk)
	hallSvc := hall.NewService(store, restaurants, clk)
	callsSvc := calls.NewService(store, robotsSvc, clk, log)
	// Robots the server cannot reach on a LAN dial in through their app.
	linkHub := robotlink.NewHub(clk, log)
	robotsSvc.Links = linkHub
	links := robotlink.NewService(store, linkHub, devicesSvc, clk)
	tripsSvc := trips.NewService(store, ordersSvc, robotsSvc, restaurants, clk)

	// Committed domain events -> realtime push. The relay, the robot
	// workers and the HTTP server live and stop together.
	g, gctx := errgroup.WithContext(ctx)
	hub := realtime.NewHub(log)
	projector := realtime.NewProjector(hub, ordersSvc, tripsSvc, robotsSvc, log)
	projector.Calls = callsSvc
	relay := events.NewRelay(pool.Config().ConnConfig, log)
	relay.Subscribe(projector.Handle)
	relay.OnReconnect(projector.Resync)

	e := httpx.New(log, httpx.Options{
		CORSOrigins:       cfg.CORSOrigins,
		RequestTimeout:    cfg.RequestTimeout,
		NoTimeoutPrefixes: []string{"/api/v1/ws", "/api/v1/robot-link"},
		TrustProxy:        cfg.TrustProxy,
		// Server errors also go to the admin's error journal.
		OnServerError: func(r *http.Request, err error) {
			jctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
			defer cancel()
			rest, rerr := restaurants.Current(jctx)
			if rerr == nil {
				rerr = journal.Record(jctx, store.Q(), rest.ID, journal.Error{
					Source: journal.SourceServer, Code: "http_500", Message: r.Method + " " + r.URL.Path + ": " + err.Error(),
				})
			}
			if rerr != nil {
				log.Error("journal server error", "err", rerr)
			}
		},
	})
	httpapi.Register(e, httpapi.Deps{
		DB:         store,
		MediaDir:   cfg.MediaDir,
		StaffAuth:  authSvc,
		DeviceAuth: devicesSvc,
		WS: hub.Handler(gctx, realtime.HandlerOptions{
			OriginPatterns: cfg.CORSOrigins,
			Authorize:      httpapi.WSAuthorizer(authSvc, devicesSvc),
		}),
		Auth: &authapi.Handler{
			Auth:         authSvc,
			Devices:      devicesSvc,
			Restaurants:  restaurants,
			CookieSecure: cfg.CookieSecure,
		},
		Guest: &guest.Handler{
			Hall:        hallSvc,
			Calls:       callsSvc,
			Restaurants: restaurants,
			Menu:        menuSvc,
			Tables:      tablesSvc,
			Orders:      ordersSvc,
			Devices:     devicesSvc,
			Robots:      robotsSvc,
			Trips:       tripsSvc,
			Clock:       clk,
		},
		Kitchen: &kitchen.Handler{
			Hall:        hallSvc,
			Calls:       callsSvc,
			Restaurants: restaurants,
			Orders:      ordersSvc,
			Robots:      robotsSvc,
			Trips:       tripsSvc,
			Clock:       clk,
		},
		Admin: &admin.Handler{
			Restaurants: restaurants,
			Menu:        menuSvc,
			Tables:      tablesSvc,
			Staff:       staff.NewService(store),
			Robots:      robotsSvc,
			Links:       links,
			Devices:     devicesSvc,
			Orders:      ordersSvc,
			Trips:       tripsSvc,
			Reports:     reports.NewService(store),
			Journal:     journal.NewService(store),
			Clock:       clk,
			MediaDir:    cfg.MediaDir,
		},
		Link:   &linkapi.Handler{Links: links, Auth: devicesSvc, AppCtx: gctx, Log: log},
		Public: &public.Handler{Calls: callsSvc, Restaurants: restaurants},
	})

	g.Go(func() error { return relay.Run(gctx) })
	g.Go(func() error { return robotsSvc.Monitor(gctx, log) })
	g.Go(func() error { return trips.NewRunner(tripsSvc, log).Run(gctx) })
	g.Go(func() error { return callsSvc.Run(gctx) })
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
