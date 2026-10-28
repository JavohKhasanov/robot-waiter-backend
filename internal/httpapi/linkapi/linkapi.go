// Package linkapi is where a robot's own app pairs with the server and
// keeps its link open (package robotlink).
package linkapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robotlink"
)

type LinkAuthenticator interface {
	AuthenticateLink(ctx context.Context, key string) (auth.Device, error)
}

type Handler struct {
	Links *robotlink.Service
	Auth  LinkAuthenticator
	// AppCtx ends on shutdown, closing the links: http.Server does not
	// track hijacked connections.
	AppCtx context.Context
	Log    *slog.Logger
}

// Register mounts POST /pair and the link itself, GET / (WebSocket).
func (h *Handler) Register(g *echo.Group) {
	g.POST("/pair", h.pair)
	g.GET("", h.serve)
}

type pairRequest struct {
	Code string `json:"code"`
	Name string `json:"name"` // shown in the admin panel's screen list
}

type pairResponse struct {
	Key     string    `json:"key"`
	RobotID uuid.UUID `json:"robot_id"`
}

func (h *Handler) pair(c *echo.Context) error {
	var req pairRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	p, err := h.Links.Pair(c.Request().Context(), req.Code, req.Name, c.RealIP())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, pairResponse{Key: p.Key, RobotID: p.RobotID})
}

func (h *Handler) serve(c *echo.Context) error {
	key := c.Request().Header.Get(authmw.DeviceKeyHeader)
	d, err := h.Auth.AuthenticateLink(c.Request().Context(), key)
	if err != nil {
		return err
	}
	// The server's timeouts are for plain requests; a link lives for days.
	rc := http.NewResponseController(c.Response())
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	// The app is not a browser and sends no Origin; a page elsewhere is refused.
	conn, err := websocket.Accept(c.Response(), c.Request(), nil)
	if err != nil {
		h.Log.Info("robot link: upgrade refused", "err", err)
		return nil // Accept has answered
	}
	// Pairing again or revoking the key in the panel ends this link.
	valid := func(ctx context.Context) error {
		_, err := h.Auth.AuthenticateLink(ctx, key)
		return err
	}
	if err := h.Links.Hub.Serve(h.AppCtx, *d.RobotID, conn, valid); err != nil {
		h.Log.Info("robot link: closed", "robot_id", *d.RobotID, "err", err)
	}
	return nil
}
