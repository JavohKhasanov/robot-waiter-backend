// Package authapi serves sign-in for staff and pairing for robot screens.
package authapi

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/authmw"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/httpapi/httpio"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

const (
	refreshCookie = "rw_refresh"
	cookiePath    = "/api/v1/auth"
)

type Handler struct {
	Auth         *auth.Service
	Devices      *devices.Service
	Restaurants  *restaurant.Service
	CookieSecure string // auto | true | false
}

func (h *Handler) Register(g *echo.Group, requireStaff echo.MiddlewareFunc) {
	g.POST("/auth/login", h.login)
	g.POST("/auth/refresh", h.refresh)
	g.POST("/auth/logout", h.logout)
	g.GET("/auth/me", h.me, requireStaff)
	g.POST("/devices/pair", h.pair)
}

type credentialsRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type userDTO struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Role auth.Role `json:"role"`
}

type sessionResponse struct {
	AccessToken string    `json:"access_token"`
	ExpiresAt   time.Time `json:"expires_at"`
	// ExpiresIn lets clients with a wrong clock schedule the refresh.
	ExpiresIn int     `json:"expires_in"`
	User      userDTO `json:"user"`
}

// login: the access token goes in the body (kept in memory by the
// client); the refresh token goes in an httpOnly cookie scripts cannot read.
func (h *Handler) login(c *echo.Context) error {
	var req credentialsRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Restaurants.Current(ctx)
	if err != nil {
		return err
	}
	sess, err := h.Auth.Login(ctx, r.ID, h.credentials(c, req))
	if err != nil {
		return err
	}
	return h.respond(c, sess)
}

func (h *Handler) refresh(c *echo.Context) error {
	ck, err := c.Cookie(refreshCookie)
	if err != nil || ck.Value == "" {
		h.clearCookie(c)
		return errNoSession
	}
	sess, err := h.Auth.Refresh(c.Request().Context(), ck.Value, h.credentials(c, credentialsRequest{}))
	if err != nil {
		h.clearCookie(c)
		return err
	}
	return h.respond(c, sess)
}

func (h *Handler) logout(c *echo.Context) error {
	var token string
	if ck, err := c.Cookie(refreshCookie); err == nil {
		token = ck.Value
	}
	if err := h.Auth.Logout(c.Request().Context(), token, c.RealIP()); err != nil {
		return err
	}
	h.clearCookie(c)
	return c.NoContent(http.StatusNoContent)
}

func (h *Handler) me(c *echo.Context) error {
	st := authmw.MustStaff(c)
	return c.JSON(http.StatusOK, userDTO{ID: st.UserID, Name: st.Name, Role: st.Role})
}

type pairRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	Name     string `json:"name"`
}

type pairResponse struct {
	Device struct {
		ID   uuid.UUID `json:"id"`
		Name string    `json:"name"`
	} `json:"device"`
	Key string `json:"key"`
}

func (h *Handler) pair(c *echo.Context) error {
	var req pairRequest
	if err := httpio.DecodeJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request().Context()
	r, err := h.Restaurants.Current(ctx)
	if err != nil {
		return err
	}
	p, err := h.Devices.Pair(ctx, r.ID, h.credentials(c, credentialsRequest{Login: req.Login, Password: req.Password}), req.Name)
	if err != nil {
		return err
	}
	var resp pairResponse
	resp.Device.ID, resp.Device.Name, resp.Key = p.Device.ID, p.Device.Name, p.Key
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusCreated, resp)
}

func (h *Handler) credentials(c *echo.Context, req credentialsRequest) auth.Credentials {
	return auth.Credentials{Login: req.Login, Password: req.Password, IP: c.RealIP(), UserAgent: c.Request().UserAgent()}
}

func (h *Handler) respond(c *echo.Context, s auth.Session) error {
	c.SetCookie(&http.Cookie{
		Name:     refreshCookie,
		Value:    s.RefreshToken,
		Path:     cookiePath,
		Expires:  s.RefreshExpiresAt,
		HttpOnly: true,
		Secure:   h.secure(c),
		SameSite: http.SameSiteStrictMode,
	})
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.JSON(http.StatusOK, sessionResponse{
		AccessToken: s.AccessToken,
		ExpiresAt:   s.AccessExpiresAt,
		ExpiresIn:   int(time.Until(s.AccessExpiresAt).Seconds()),
		User:        userDTO{ID: s.Staff.UserID, Name: s.Staff.Name, Role: s.Staff.Role},
	})
}

func (h *Handler) clearCookie(c *echo.Context) {
	c.SetCookie(&http.Cookie{
		Name: refreshCookie, Value: "", Path: cookiePath, MaxAge: -1,
		HttpOnly: true, Secure: h.secure(c), SameSite: http.SameSiteStrictMode,
	})
}

func (h *Handler) secure(c *echo.Context) bool {
	switch h.CookieSecure {
	case "true":
		return true
	case "false":
		return false
	default:
		return c.Scheme() == "https"
	}
}

var errNoSession = apperr.Unauthorized("session_invalid", "please sign in again")
