// Package kitchen serves the kitchen board. Every route needs a signed-in
// staff member, recorded as the actor of each change.
package kitchen

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/calls"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/hall"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/orders"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

type Handler struct {
	Restaurants *restaurant.Service
	Hall        *hall.Service
	Calls       *calls.Service
	Orders      *orders.Service
	Robots      *robots.Service
	Trips       *trips.Service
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
	g.GET("/hall", h.hall)
	h.registerRobots(g)
}

type boardResponse struct {
	Orders     []view.Order  `json:"orders"`
	Thresholds thresholdsDTO `json:"thresholds"`
	// Sound is whether the board chimes on new orders (admin setting).
	Sound      bool      `json:"sound"`
	ServerTime time.Time `json:"server_time"`
}

// thresholdsDTO tells the board when a card turns "waiting" and "late".
type thresholdsDTO struct {
	WarnMinutes int `json:"warn_minutes"`
	LateMinutes int `json:"late_minutes"`
}

func (h *Handler) list(c *echo.Context) error {
	ctx := c.Request().Context()
	r, err := h.Restaurants.Get(ctx, authmw.MustStaff(c).RestaurantID)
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
		Sound:      r.Settings.KitchenSound,
		ServerTime: h.Clock.Now().UTC(),
	}
	for _, o := range list {
		resp.Orders = append(resp.Orders, view.FromOrder(o))
	}
	return c.JSON(http.StatusOK, resp)
}

func actor(st auth.Staff) events.Actor {
	return events.Actor{Type: events.ActorStaff, ID: &st.UserID}
}

type orderAction = func(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (orders.Order, error)

func (h *Handler) action(fn orderAction) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := httpio.PathUUID(c, "id", "order_not_found")
		if err != nil {
			return err
		}
		st := authmw.MustStaff(c)
		o, err := fn(c.Request().Context(), st.RestaurantID, id, actor(st))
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
		mark := h.Orders.UnmarkItemReady
		if ready {
			mark = h.Orders.MarkItemReady
		}
		st := authmw.MustStaff(c)
		o, err := mark(c.Request().Context(), st.RestaurantID, id, itemID, actor(st))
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
	st := authmw.MustStaff(c)
	o, err := h.Orders.Cancel(c.Request().Context(), st.RestaurantID, id, req.Reason, actor(st))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view.FromOrder(o))
}

// hall is every table with what it waits for, for the hall view.
func (h *Handler) hall(c *echo.Context) error {
	ts, err := h.Hall.Tables(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"tables": view.FromHall(ts), "server_time": h.Clock.Now()})
}
