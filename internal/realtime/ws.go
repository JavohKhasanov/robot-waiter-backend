package realtime

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

const (
	maxChannels  = 8
	pingInterval = 20 * time.Second
	writeTimeout = 5 * time.Second
)

// Authorizer decides whether a request may subscribe to channels. It runs
// before the upgrade, so a refusal is a plain HTTP error.
type Authorizer func(r *http.Request, channels []string) error

type HandlerOptions struct {
	OriginPatterns []string
	Authorize      Authorizer
}

// Handler upgrades GET /api/v1/ws?channels=kitchen,guest:<order-id>.
// appCtx ends on server shutdown, which closes every socket: http.Server
// does not track hijacked connections.
func (h *Hub) Handler(appCtx context.Context, opts HandlerOptions) echo.HandlerFunc {
	return func(c *echo.Context) error {
		channels, err := parseChannels(c.QueryParam("channels"))
		if err != nil {
			return err
		}
		if opts.Authorize == nil {
			return errors.New("realtime: no authorizer configured")
		}
		if err := opts.Authorize(c.Request(), channels); err != nil {
			return err
		}

		// The server's read/write timeouts are for plain requests; a socket
		// lives for hours. Clear them before taking over the connection.
		rc := http.NewResponseController(c.Response())
		if err := rc.SetReadDeadline(time.Time{}); err != nil {
			h.log.Debug("realtime: clear read deadline", "err", err)
		}
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			h.log.Debug("realtime: clear write deadline", "err", err)
		}

		conn, err := websocket.Accept(c.Response(), c.Request(), &websocket.AcceptOptions{OriginPatterns: opts.OriginPatterns})
		if err != nil {
			// Accept has already written the HTTP error response.
			h.log.Info("realtime: upgrade refused", "err", err)
			return nil
		}
		conn.SetReadLimit(512)
		h.serve(appCtx, conn, channels)
		return nil
	}
}

func (h *Hub) serve(appCtx context.Context, conn *websocket.Conn, channels []string) {
	// Clients only listen; CloseRead handles control frames and tells us
	// when the peer goes away.
	ctx := conn.CloseRead(appCtx)

	cl := h.subscribe(channels, func() {
		_ = conn.Close(websocket.StatusPolicyViolation, "client too slow") // the read loop reports the close
	})
	defer h.unsubscribe(cl)

	write := func(b []byte) error {
		wctx, cancel := context.WithTimeout(ctx, writeTimeout)
		defer cancel()
		return conn.Write(wctx, websocket.MessageText, b)
	}

	hello, err := jsonMessage(Message{Type: messageHello, Time: time.Now().UTC(), Data: map[string]any{"channels": channels}})
	if err != nil || write(hello) != nil {
		return
	}

	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case b := <-cl.send:
			if err := write(b); err != nil {
				return
			}
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		case <-ctx.Done():
			if appCtx.Err() != nil {
				_ = conn.Close(websocket.StatusGoingAway, "server shutting down") // best effort on shutdown
			}
			return
		}
	}
}

func parseChannels(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, ch := range strings.Split(raw, ",") {
		ch = strings.TrimSpace(ch)
		if ch == "" || seen[ch] {
			continue
		}
		if !validChannel(ch) {
			return nil, apperr.Validation(map[string]string{"channels": "unknown channel " + ch})
		}
		seen[ch] = true
		out = append(out, ch)
	}
	if len(out) == 0 {
		return nil, apperr.Validation(map[string]string{"channels": "at least one channel is required"})
	}
	if len(out) > maxChannels {
		return nil, apperr.Validation(map[string]string{"channels": "too many channels"})
	}
	return out, nil
}
