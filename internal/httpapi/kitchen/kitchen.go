// Package kitchen serves the kitchen board.
//
// Staff authentication arrives in the next slice; until then actions are
// recorded as an anonymous staff member and the API must stay on the LAN.
package kitchen

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

type Handler struct {
	Restaurants *restaurant.Service
	Orders      *orders.Service
	Clock       clock.Clock
}

func (h *Handler) Register(g *echo.Group) {
	g.GET("/orders", h.list)
	g.POST("/orders/:id/accept", h.action(h.Orders.Accept))
	g.POST("/orders/:id/start", h.action(h.Orders.StartCooking))
	g.POST("/orders/:id/ready", h.action(h.Orders.MarkReady))
	g.POST("/orders/:id/items/:item/ready", h.itemReady(true))
	g.DELETE("/orders/:id/items/:item/ready", h.itemReady(false))
	g.POST("/orders/:id/cancel", h.cancel)
}

type boardResponse struct {
	Orders     []view.Order  `json:"orders"`
	Thresholds thresholdsDTO `json:"thresholds"`
	ServerTime time.Time     `json:"server_time"`
}

// thresholdsDTO tells the board when a card turns "waiting" and "late".
type thresholdsDTO struct {
	WarnMinutes int `json:"warn_minutes"`
	LateMinutes int `json:"late_minutes"`
}

func (h *Handler) list(c *echo.Context) error {
	ctx := c.Request().Context()
	r, err := h.Restaurants.Current(ctx)
	if err != nil {
		return err
	}
	list, err := h.Orders.ListKitchen(ctx, r.ID)
	if err != nil {
		return err
	}
	resp := boardResponse{
		Orders:     make([]view.Order, 0, len(list)),
		Thresholds: thresholdsDTO{WarnMinutes: r.Settings.KitchenWarnMinutes, LateMinutes: r.Settings.KitchenLateMinutes},
		ServerTime: h.Clock.Now().UTC(),
	}
	for _, o := range list {
		resp.Orders = append(resp.Orders, view.FromOrder(o))
	}
	return c.JSON(http.StatusOK, resp)
}

// staffActor is the actor until staff log in (slice 2 adds the user id).
var staffActor = events.Actor{Type: events.ActorStaff}

type orderAction = func(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (orders.Order, error)

func (h *Handler) action(fn orderAction) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := httpio.PathUUID(c, "id", "order_not_found")
		if err != nil {
			return err
		}
		ctx := c.Request().Context()
		r, err := h.Restaurants.Current(ctx)
		if err != nil {
			return err
		}
		o, err := fn(ctx, r.ID, id, staffActor)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, view.FromOrder(o))
	}
}

func (h *Handler) itemReady(ready bool) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := httpio.PathUUID(c, "id", "order_not_found")
		if err != nil {
			return err
		}
		itemID, err := httpio.PathUUID(c, "item", "order_item_not_found")
		if err != nil {
			return err
		}
		ctx := c.Request().Context()
		r, err := h.Restaurants.Current(ctx)
		if err != nil {
			return err
		}
		mark := h.Orders.UnmarkItemReady
		if ready {
			mark = h.Orders.MarkItemReady
		}
		o, err := mark(ctx, r.ID, id, itemID, staffActor)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, view.FromOrder(o))
	}
}

type cancelRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) cancel(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "order_not_found")
	if err != nil {
		return err
	}
	var req cancelRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Restaurants.Current(ctx)
	if err != nil {
		return err
	}
	o, err := h.Orders.Cancel(ctx, r.ID, id, req.Reason, staffActor)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view.FromOrder(o))
}
