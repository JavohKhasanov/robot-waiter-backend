package kitchen

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/events"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/trips"
)

func (h *Handler) registerRobots(g *echo.Group) {
	g.GET("/robots", h.listRobots)
	g.POST("/robots/:id/go", h.sendRobot)
	g.GET("/calls", h.listCalls)
	g.POST("/calls", h.sendToTable)
	g.POST("/calls/:id/cancel", h.cancelCall)
	g.GET("/trips", h.listTrips)
	g.POST("/trips", h.createTrip)
	g.POST("/trips/:id/confirm-loading", h.tripAction(h.Trips.ConfirmLoading))
	g.POST("/trips/:id/dispatch", h.tripAction(h.Trips.Dispatch))
	g.POST("/trips/:id/cancel", h.cancelTrip)
	g.POST("/trips/:id/stops/order", h.reorderStops)
}

func (h *Handler) listRobots(c *echo.Context) error {
	st := authmw.MustStaff(c)
	list, err := h.Robots.List(c.Request().Context(), st.RestaurantID)
	if err != nil {
		return err
	}
	out := make([]view.Robot, 0, len(list))
	for _, r := range list {
		out = append(out, view.FromRobot(r, h.Robots.LastStatus(r)))
	}
	return c.JSON(http.StatusOK, map[string]any{"robots": out})
}

type sendRequest struct {
	To string `json:"to"` // "kitchen" or "home"
}

// sendRobot runs an errand for an idle robot: to the kitchen to be loaded,
// or home.
func (h *Handler) sendRobot(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "robot_not_found")
	if err != nil {
		return err
	}
	var req sendRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Robots.Get(ctx, authmw.MustStaff(c).RestaurantID, id)
	if err != nil {
		return err
	}
	point := map[string]string{"kitchen": r.KitchenPointID, "home": r.HomePointID}[req.To]
	if point == "" {
		return apperr.Validation(map[string]string{"to": "must be kitchen or home, and the robot must have that point set"})
	}
	if _, err := h.Robots.Errand(ctx, r, point); err != nil {
		return err
	}
	// Sent elsewhere, it no longer answers a table's call.
	if err := h.Calls.CancelForRobot(ctx, r.RestaurantID, r.ID, actor(authmw.MustStaff(c))); err != nil {
		return err
	}
	return c.NoContent(http.StatusAccepted)
}

func (h *Handler) listCalls(c *echo.Context) error {
	list, err := h.Calls.Open(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]view.Call, 0, len(list))
	for _, x := range list {
		out = append(out, view.FromCall(x))
	}
	return c.JSON(http.StatusOK, map[string]any{"calls": out})
}

type callRequest struct {
	RobotID uuid.UUID `json:"robot_id"`
	TableID uuid.UUID `json:"table_id"`
}

// sendToTable sends a robot to a table, for a guest who asked a waiter.
func (h *Handler) sendToTable(c *echo.Context) error {
	var req callRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	call, err := h.Calls.Send(c.Request().Context(), authmw.MustStaff(c), req.RobotID, req.TableID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, view.FromCall(call))
}

func (h *Handler) cancelCall(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "call_not_found")
	if err != nil {
		return err
	}
	if err := h.Calls.Cancel(c.Request().Context(), authmw.MustStaff(c).RestaurantID, id, actor(authmw.MustStaff(c))); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handler) listTrips(c *echo.Context) error {
	list, err := h.Trips.Recent(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]view.Trip, 0, len(list))
	for _, t := range list {
		out = append(out, view.FromTrip(t))
	}
	return c.JSON(http.StatusOK, map[string]any{"trips": out})
}

type createTripRequest struct {
	RobotID     uuid.UUID           `json:"robot_id"`
	Assignments []assignmentRequest `json:"assignments"`
}

type assignmentRequest struct {
	OrderID uuid.UUID `json:"order_id"`
	Tray    int       `json:"tray"`
}

func (h *Handler) createTrip(c *echo.Context) error {
	var req createTripRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	st := authmw.MustStaff(c)
	r, err := h.Restaurants.Get(ctx, st.RestaurantID)
	if err != nil {
		return err
	}
	as := make([]trips.Assignment, 0, len(req.Assignments))
	for _, a := range req.Assignments {
		as = append(as, trips.Assignment{OrderID: a.OrderID, Tray: a.Tray})
	}
	t, err := h.Trips.Create(ctx, r, req.RobotID, as, actor(st))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, view.FromTrip(t))
}

type tripActionFunc = func(ctx context.Context, restaurantID, id uuid.UUID, actor events.Actor) (trips.Trip, error)

func (h *Handler) tripAction(fn tripActionFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		id, err := httpio.PathUUID(c, "id", "trip_not_found")
		if err != nil {
			return err
		}
		st := authmw.MustStaff(c)
		t, err := fn(c.Request().Context(), st.RestaurantID, id, actor(st))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, view.FromTrip(t))
	}
}

func (h *Handler) cancelTrip(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "trip_not_found")
	if err != nil {
		return err
	}
	var req cancelRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	st := authmw.MustStaff(c)
	t, err := h.Trips.Cancel(c.Request().Context(), st.RestaurantID, id, req.Reason, actor(st))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view.FromTrip(t))
}

// reorderStops sets the order the robot visits the tables in, while it is
// being loaded.
func (h *Handler) reorderStops(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "trip_not_found")
	if err != nil {
		return err
	}
	var body struct {
		StopIDs []uuid.UUID `json:"stop_ids"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	st := authmw.MustStaff(c)
	t, err := h.Trips.ReorderStops(c.Request().Context(), st.RestaurantID, id, body.StopIDs, actor(st))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view.FromTrip(t))
}
