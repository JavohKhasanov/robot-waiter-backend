// Command axsim runs a simulated AutoXing robot: the demo robot's LAN API
// replaying telemetry recorded on it (see internal/robot/autoxing/sim).
// Register it like the real robot and the whole system runs without one:
//
//	go run ./cmd/axsim                                  healthy, on its charger
//	go run ./cmd/axsim -trace charger-motor-fault       as found with the motor fault
//	go run ./cmd/axsim -trace ../capture/trace-….jsonl  any recording
//
//	rwctl robot add -name Sim -addr 127.0.0.1:8090
//	rwctl robot route -name Sim -kitchen B -home "Charging pile 1046I"
//	rwctl robot table -name Sim -table 3 -point D
//
// Faults the traces do not have are injected while it runs:
//
//	curl -d '{"emergency_stop": true}' 127.0.0.1:8090/_sim/state
//	curl -d '{"reset": true}' 127.0.0.1:8090/_sim/state
//	curl -d '{"code": 15}' 127.0.0.1:8090/_sim/fail     fail the current move
//	curl 127.0.0.1:8090/_sim                            what it is doing
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot/autoxing/sim"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "axsim:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8090", "address to serve the robot API on")
	trace := flag.String("trace", sim.DefaultTrace, "built-in trace ("+strings.Join(sim.BuiltinTraces(), ", ")+") or a .jsonl recording")
	speed := flag.Float64("speed", sim.DefaultSpeed, "driving speed in m/s")
	flag.Parse()

	tr, err := sim.LoadTrace(*trace)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	srv := &http.Server{
		Addr:              *listen,
		Handler:           logRequests(log, sim.New(sim.Config{Trace: tr, Speed: *speed}).Handler()),
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx) // topic sockets are cut at the deadline
	}()
	log.Info("simulated robot up", "addr", "http://"+*listen, "trace", tr.Name, "loop", tr.Length, "frames", len(tr.Frames), "speed", *speed)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// logRequests logs commands, not the status polling that runs every few
// seconds.
func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			log.Info("command", "method", r.Method, "path", r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}
