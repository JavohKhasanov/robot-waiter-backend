package admin

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/view"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/i18n"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robot"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/robots"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/staff"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/tables"
)

// syncTimeout bounds reading a robot's map from the panel; an unreachable
// robot answers with an error instead of a hanging page.
const syncTimeout = 15 * time.Second

// --- tables -------------------------------------------------------------

type tableDTO struct {
	ID      uuid.UUID `json:"id"`
	Number  int       `json:"number"`
	Name    i18n.Text `json:"name"`
	Seats   *int      `json:"seats"`
	PointID string    `json:"point_id"`
	Active  bool      `json:"active"`
	// CallToken goes into the table's QR code: /c/<token> calls a robot.
	CallToken string `json:"call_token"`
}

type pointDTO struct {
	RobotID     uuid.UUID `json:"robot_id"`
	RobotName   string    `json:"robot_name"`
	RobotActive bool      `json:"robot_active"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
}

func (h *Handler) listTables(c *echo.Context) error {
	ctx := c.Request().Context()
	rid := authmw.MustStaff(c).RestaurantID
	if err := h.Tables.EnsureCallTokens(ctx, rid); err != nil {
		return err
	}
	list, err := h.Tables.ListAll(ctx, rid)
	if err != nil {
		return err
	}
	points, err := h.Tables.Points(ctx, rid)
	if err != nil {
		return err
	}
	resp := struct {
		Tables []tableDTO `json:"tables"`
		Points []pointDTO `json:"points"`
	}{Tables: make([]tableDTO, 0, len(list)), Points: make([]pointDTO, 0, len(points))}
	for _, t := range list {
		resp.Tables = append(resp.Tables, toTable(t))
	}
	for _, p := range points {
		resp.Points = append(resp.Points, pointDTO{RobotID: p.RobotID, RobotName: p.RobotName, RobotActive: p.RobotActive, ID: p.ID, Name: p.Name, Kind: p.Kind})
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *Handler) saveTable(c *echo.Context) error {
	var body struct {
		Number  int       `json:"number"`
		Name    i18n.Text `json:"name"`
		Seats   *int      `json:"seats"`
		PointID string    `json:"point_id"`
		Active  *bool     `json:"active"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	id, err := optionalID(c, "table_not_found")
	if err != nil {
		return err
	}
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	t, err := h.Tables.Save(c.Request().Context(), by(c), r, id, tables.Input{
		Number: body.Number, Name: body.Name, Seats: body.Seats, PointID: body.PointID, Active: orTrue(body.Active),
	})
	if err != nil {
		return err
	}
	return saved(c, id == nil, toTable(t))
}

func toTable(t tables.AdminTable) tableDTO {
	return tableDTO{ID: t.ID, Number: t.Number, Name: t.Name, Seats: t.Seats, PointID: t.PointID, Active: t.Active, CallToken: t.CallToken}
}

// newCallToken retires a table's printed QR code.
func (h *Handler) newCallToken(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "table_not_found")
	if err != nil {
		return err
	}
	t, err := h.Tables.NewCallToken(c.Request().Context(), by(c), id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toTable(t))
}

// --- robots -------------------------------------------------------------

type robotDTO struct {
	view.Robot
	Driver         string          `json:"driver"`
	Address        string          `json:"address"`
	Serial         string          `json:"serial"`
	MapID          string          `json:"map_id"`
	KitchenPointID string          `json:"kitchen_point_id"`
	HomePointID    string          `json:"home_point_id"`
	Active         bool            `json:"active"`
	Points         []robotPointDTO `json:"points"`
	// Link is set for a robot reached through its app while the app is connected.
	Link *linkDTO `json:"link"`
}

type linkDTO struct {
	App    string    `json:"app"`
	Device string    `json:"device"`
	API    string    `json:"api"`
	Since  time.Time `json:"since"`
}

type robotPointDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

func (h *Handler) listRobots(c *echo.Context) error {
	ctx := c.Request().Context()
	list, err := h.Robots.ListAll(ctx, authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]robotDTO, 0, len(list))
	for _, r := range list {
		dto, err := h.robotDTO(ctx, r, h.Robots.LastStatus(r))
		if err != nil {
			return err
		}
		out = append(out, dto)
	}
	return c.JSON(http.StatusOK, map[string]any{"robots": out})
}

func (h *Handler) addRobot(c *echo.Context) error {
	var body struct {
		Name    string `json:"name"`
		Driver  string `json:"driver"`
		Address string `json:"address"`
		Serial  string `json:"serial"`
		Trays   int    `json:"trays"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Robots.Add(ctx, by(c), robots.AddInput{Name: body.Name, Driver: body.Driver, Address: body.Address, Serial: body.Serial, Trays: body.Trays})
	if err != nil {
		return err
	}
	// Read the map right away; a robot that is off or elsewhere is still
	// registered and can be synced later.
	resp := struct {
		Robot     robotDTO `json:"robot"`
		SyncError string   `json:"sync_error,omitempty"`
	}{}
	sctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	if _, err := h.Robots.Sync(sctx, by(c), r); err != nil {
		resp.SyncError = err.Error()
	}
	if resp.Robot, err = h.robotDTO(ctx, r, h.Robots.LastStatus(r)); err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, resp)
}

func (h *Handler) updateRobot(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "robot_not_found")
	if err != nil {
		return err
	}
	var body struct {
		Name           string `json:"name"`
		Address        string `json:"address"`
		Trays          int    `json:"trays"`
		KitchenPointID string `json:"kitchen_point_id"`
		HomePointID    string `json:"home_point_id"`
		Active         bool   `json:"active"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Robots.Update(ctx, by(c), id, robots.UpdateInput{
		Name: body.Name, Address: body.Address, Trays: body.Trays,
		KitchenPointID: body.KitchenPointID, HomePointID: body.HomePointID, Active: body.Active,
	})
	if err != nil {
		return err
	}
	dto, err := h.robotDTO(ctx, r, h.Robots.LastStatus(r))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, dto)
}

func (h *Handler) syncRobot(c *echo.Context) error {
	r, err := h.findRobot(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), syncTimeout)
	defer cancel()
	if _, err := h.Robots.Sync(ctx, by(c), r); err != nil {
		return err
	}
	dto, err := h.robotDTO(c.Request().Context(), r, h.Robots.LastStatus(r))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, dto)
}

// testRobot checks the connection now, the panel's "test" button.
func (h *Handler) testRobot(c *echo.Context) error {
	r, err := h.findRobot(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), syncTimeout)
	defer cancel()
	return c.JSON(http.StatusOK, view.FromRobot(r, h.Robots.Check(ctx, r)))
}

func (h *Handler) findRobot(c *echo.Context) (robots.Robot, error) {
	id, err := httpio.PathUUID(c, "id", "robot_not_found")
	if err != nil {
		return robots.Robot{}, err
	}
	return h.Robots.Get(c.Request().Context(), authmw.MustStaff(c).RestaurantID, id)
}

func (h *Handler) robotDTO(ctx context.Context, r robots.Robot, st robotStatus) (robotDTO, error) {
	points, err := h.Robots.Points(ctx, r.ID)
	if err != nil {
		return robotDTO{}, err
	}
	dto := robotDTO{
		Robot: view.FromRobot(r, st), Driver: r.Driver, Address: r.Address, Serial: r.Serial, MapID: r.MapID,
		KitchenPointID: r.KitchenPointID, HomePointID: r.HomePointID, Active: r.Active,
		Points: make([]robotPointDTO, 0, len(points)),
	}
	for _, p := range points {
		dto.Points = append(dto.Points, robotPointDTO{ID: p.ID, Name: p.Name, Kind: string(p.Kind)})
	}
	sortPoints(dto.Points)
	if r.Driver == robots.DriverAutoxingLink && h.Links != nil {
		if l, ok := h.Links.Hub.Link(r.ID); ok {
			dto.Link = &linkDTO{App: l.App, Device: l.Device, API: l.API, Since: l.Since}
		}
	}
	return dto, nil
}

type linkCodeDTO struct {
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// linkCode hands out a code to type on the robot's screen, pairing its
// app with this server.
func (h *Handler) linkCode(c *echo.Context) error {
	r, err := h.findRobot(c)
	if err != nil {
		return err
	}
	if h.Links == nil {
		return apperr.Conflict("links_disabled", "robot links are not set up on this server")
	}
	code, err := h.Links.IssueCode(c.Request().Context(), by(c), r)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, linkCodeDTO{Code: code.Code, ExpiresAt: code.Expires})
}

// --- staff --------------------------------------------------------------

type userDTO struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Login       string     `json:"login"`
	Role        auth.Role  `json:"role"`
	Active      bool       `json:"active"`
	LastLoginAt *time.Time `json:"last_login_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (h *Handler) listUsers(c *echo.Context) error {
	list, err := h.Staff.List(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]userDTO, 0, len(list))
	for _, u := range list {
		out = append(out, toUser(u))
	}
	return c.JSON(http.StatusOK, map[string]any{"users": out})
}

func (h *Handler) createUser(c *echo.Context) error {
	var body struct {
		Name     string    `json:"name"`
		Login    string    `json:"login"`
		Role     auth.Role `json:"role"`
		Password string    `json:"password"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	u, err := h.Staff.Create(c.Request().Context(), by(c), staff.NewUser{Name: body.Name, Login: body.Login, Role: body.Role, Password: body.Password})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, toUser(u))
}

func (h *Handler) updateUser(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "user_not_found")
	if err != nil {
		return err
	}
	var body struct {
		Name   string    `json:"name"`
		Role   auth.Role `json:"role"`
		Active bool      `json:"active"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	u, err := h.Staff.Update(c.Request().Context(), by(c), id, staff.Update{Name: body.Name, Role: body.Role, Active: body.Active})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toUser(u))
}

func (h *Handler) setPassword(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "user_not_found")
	if err != nil {
		return err
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	if err := h.Staff.SetPassword(c.Request().Context(), by(c), id, body.Password); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func toUser(u staff.User) userDTO {
	return userDTO{ID: u.ID, Name: u.Name, Login: u.Login, Role: u.Role, Active: u.Active, LastLoginAt: u.LastLoginAt, CreatedAt: u.CreatedAt}
}

// --- screens ------------------------------------------------------------

type deviceDTO struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	RobotID    *uuid.UUID `json:"robot_id"`
	RobotName  string     `json:"robot_name"`
	LastSeenAt *time.Time `json:"last_seen_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

func (h *Handler) listDevices(c *echo.Context) error {
	list, err := h.Devices.List(c.Request().Context(), authmw.MustStaff(c).RestaurantID)
	if err != nil {
		return err
	}
	out := make([]deviceDTO, 0, len(list))
	for _, d := range list {
		out = append(out, toDevice(d))
	}
	return c.JSON(http.StatusOK, map[string]any{"devices": out})
}

func (h *Handler) revokeDevice(c *echo.Context) error {
	id, err := httpio.PathUUID(c, "id", "device_not_found")
	if err != nil {
		return err
	}
	if err := h.Devices.Revoke(c.Request().Context(), by(c), id); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func toDevice(d devices.Screen) deviceDTO {
	return deviceDTO{
		ID: d.ID, Name: d.Name, KeyPrefix: d.KeyPrefix, RobotID: d.RobotID, RobotName: d.RobotName,
		LastSeenAt: d.LastSeenAt, RevokedAt: d.RevokedAt, CreatedAt: d.CreatedAt,
	}
}

// --- settings -----------------------------------------------------------

type settingsDTO struct {
	Name          string              `json:"name"`
	Currency      string              `json:"currency"`
	Timezone      string              `json:"timezone"`
	Locales       []string            `json:"locales"`
	DefaultLocale string              `json:"default_locale"`
	Settings      restaurant.Settings `json:"settings"`
}

func (h *Handler) getSettings(c *echo.Context) error {
	r, err := h.restaurant(c)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toSettings(r))
}

func (h *Handler) saveSettings(c *echo.Context) error {
	var body struct {
		Name     string              `json:"name"`
		Settings restaurant.Settings `json:"settings"`
	}
	if err := httpio.DecodeJSON(c, &body); err != nil {
		return err
	}
	r, err := h.Restaurants.UpdateSettings(c.Request().Context(), by(c), body.Name, body.Settings)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, toSettings(r))
}

func toSettings(r restaurant.Restaurant) settingsDTO {
	return settingsDTO{
		Name: r.Name, Currency: r.Currency, Timezone: r.Location.String(), Locales: r.Locales,
		DefaultLocale: r.DefaultLocale, Settings: r.Settings,
	}
}

type robotStatus = robot.Status

// sortPoints lists delivery points first, then chargers and the rest, each
// by name, the order the route and table pickers want.
func sortPoints(ps []robotPointDTO) {
	rank := map[string]int{string(robot.PointDelivery): 0, string(robot.PointCharger): 1}
	slices.SortFunc(ps, func(a, b robotPointDTO) int {
		ra, ok := rank[a.Kind]
		if !ok {
			ra = 2
		}
		rb, ok := rank[b.Kind]
		if !ok {
			rb = 2
		}
		if ra != rb {
			return ra - rb
		}
		return strings.Compare(a.Name, b.Name)
	})
}
