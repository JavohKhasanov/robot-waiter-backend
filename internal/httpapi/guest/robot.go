package guest

import (
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

// Delivery screen: a screen mounted on a robot follows its trips and, at a
// table, shows the guest which tray is theirs.

func (h *Handler) registerRobot(g *echo.Group) {
	g.GET("/robots", h.listRobots)
	g.PUT("/device/robot", h.mountOnRobot)
	g.GET("/robot", h.getRobot)
	g.POST("/robot/trays/:tray/check", h.checkTray)
	g.POST("/robot/handover", h.handover)
	g.POST("/robot/call/release", h.releaseCall)
}

type robotRef struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Trays int       `json:"trays"`
}

func (h *Handler) listRobots(c *echo.Context) error {
	list, err := h.Robots.List(c.Request().Context(), authmw.MustDevice(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]robotRef, 0, len(list))
	for _, r := range list {
		out = append(out, robotRef{ID: r.ID, Name: r.Name, Trays: r.Trays})
	}
	return c.JSON(http.StatusOK, map[string]any{"robots": out})
}

type mountRequest struct {
	RobotID *uuid.UUID `json:"robot_id"` // null takes the screen off its robot
}

func (h *Handler) mountOnRobot(c *echo.Context) error {
	var req mountRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	d := authmw.MustDevice(c)
	if req.RobotID != nil {
		if _, err := h.Robots.Get(ctx, d.RestaurantID, *req.RobotID); err != nil {
			return err
		}
	}
	if err := h.Devices.MountOnRobot(ctx, d, req.RobotID); err != nil {
		return err
	}
	d.RobotID = req.RobotID
	return h.writeRobot(c, d.RobotID)
}

type robotResponse struct {
	Robot *robotRef       `json:"robot"`
	Trip  *view.RobotTrip `json:"trip"`
	// HandoverSeconds is how long the robot waits at a table.
	HandoverSeconds int `json:"handover_seconds"`
	// Call is the table the robot was called to: the screen serves it.
	Call *view.Call `json:"call"`
}

func (h *Handler) getRobot(c *echo.Context) error {
	return h.writeRobot(c, authmw.MustDevice(c).RobotID)
}

func (h *Handler) writeRobot(c *echo.Context, robotID *uuid.UUID) error {
	ctx := c.Request().Context()
	d := authmw.MustDevice(c)
	rest, err := h.Restaurants.Get(ctx, d.RestaurantID)
	if err != nil {
		return err
	}
	resp := robotResponse{HandoverSeconds: rest.Settings.HandoverTimeoutSeconds}
	if robotID == nil {
		return c.JSON(http.StatusOK, resp)
	}
	r, err := h.Robots.Get(ctx, d.RestaurantID, *robotID)
	if err != nil {
		return err
	}
	resp.Robot = &robotRef{ID: r.ID, Name: r.Name, Trays: r.Trays}
	call, err := h.Calls.ForRobot(ctx, d.RestaurantID, r.ID)
	if err != nil {
		return err
	}
	if call != nil {
		v := view.FromCall(*call)
		resp.Call = &v
	}
	t, ok, err := h.Trips.ForRobot(ctx, d.RestaurantID, r.ID)
	if err != nil {
		return err
	}
	if ok {
		v := view.FromRobotTrip(t, r.Trays)
		resp.Trip = &v
	}
	return c.JSON(http.StatusOK, resp)
}

type trayCheckResponse struct {
	Correct     bool `json:"correct"`
	Tray        int  `json:"tray"`
	OrderNumber int  `json:"order_number,omitempty"`
	TableNumber int  `json:"table_number"`
}

func (h *Handler) checkTray(c *echo.Context) error {
	tray, err := strconv.Atoi(c.Param("tray"))
	if err != nil || tray < 1 {
		return apperr.Validation(map[string]string{"tray": "must be a tray number"})
	}
	res, err := h.Trips.CheckTray(c.Request().Context(), authmw.MustDevice(c), tray)
	if err != nil {
		return err
	}
	out := trayCheckResponse{Correct: res.Correct, Tray: res.Tray, TableNumber: res.TableNumber}
	if res.Correct {
		out.OrderNumber = res.OrderNumber // another table's order stays private
	}
	return c.JSON(http.StatusOK, out)
}

type handoverRequest struct {
	StopID uuid.UUID `json:"stop_id"`
}

// handover is the guest's "I took my order".
func (h *Handler) handover(c *echo.Context) error {
	var req handoverRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	d := authmw.MustDevice(c)
	if _, err := h.Trips.CompleteHandover(c.Request().Context(), d, req.StopID); err != nil {
		return err
	}
	return h.writeRobot(c, d.RobotID)
}

// releaseCall is the guest at a called robot saying "done": it leaves.
func (h *Handler) releaseCall(c *echo.Context) error {
	d := authmw.MustDevice(c)
	if err := h.Calls.Release(c.Request().Context(), d); err != nil {
		return err
	}
	return h.writeRobot(c, d.RobotID)
}
