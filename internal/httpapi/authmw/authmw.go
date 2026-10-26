// Package authmw puts the caller's identity into the request context:
// staff by bearer token, robot screens by device key.
package authmw

import (
	"context"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
)

const DeviceKeyHeader = "X-Device-Key"

type StaffAuthenticator interface {
	Authenticate(raw string) (auth.Staff, error)
}

type DeviceAuthenticator interface {
	Authenticate(ctx context.Context, key string) (auth.Device, error)
}

// Staff requires a valid access token and, if roles are given, one of them.
func Staff(a StaffAuthenticator, roles ...auth.Role) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			raw, ok := strings.CutPrefix(c.Request().Header.Get("Authorization"), "Bearer ")
			if !ok || raw == "" {
				return apperr.Unauthorized("unauthorized", "sign in required")
			}
			st, err := a.Authenticate(raw)
			if err != nil {
				return err
			}
			if len(roles) > 0 && !st.Is(roles...) {
				return apperr.Forbidden("forbidden", "your role cannot do this")
			}
			c.SetRequest(c.Request().WithContext(auth.WithStaff(c.Request().Context(), st)))
			return next(c)
		}
	}
}

// Device requires a paired screen's key.
func Device(a DeviceAuthenticator) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			key := c.Request().Header.Get(DeviceKeyHeader)
			if key == "" {
				return apperr.Unauthorized("device_unauthorized", "this screen is not paired")
			}
			d, err := a.Authenticate(c.Request().Context(), key)
			if err != nil {
				return err
			}
			c.SetRequest(c.Request().WithContext(auth.WithDevice(c.Request().Context(), d)))
			return next(c)
		}
	}
}

// MustStaff returns the staff member set by Staff; handlers behind that
// middleware can rely on it.
func MustStaff(c *echo.Context) auth.Staff {
	st, ok := auth.StaffFrom(c.Request().Context())
	if !ok {
		panic("authmw: handler mounted without Staff middleware")
	}
	return st
}

func MustDevice(c *echo.Context) auth.Device {
	d, ok := auth.DeviceFrom(c.Request().Context())
	if !ok {
		panic("authmw: handler mounted without Device middleware")
	}
	return d
}
