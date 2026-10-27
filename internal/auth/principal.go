// Package auth signs staff in and out and identifies them on each request.
//
// Access tokens are short-lived JWTs verified without a database lookup.
// Refresh tokens are opaque, stored hashed, rotated on every use, and a
// reused one revokes its whole session family.
package auth

import (
	"context"
	"slices"

	"github.com/google/uuid"
)

type Role string

const (
	RoleCook    Role = "cook"
	RoleManager Role = "manager"
	RoleAdmin   Role = "admin"
)

func (r Role) Valid() bool { return r == RoleCook || r == RoleManager || r == RoleAdmin }

// Staff is the signed-in user behind a request.
type Staff struct {
	UserID       uuid.UUID
	RestaurantID uuid.UUID
	Role         Role
	Name         string
}

// Is reports whether the user has one of roles.
func (s Staff) Is(roles ...Role) bool { return slices.Contains(roles, s.Role) }

// Device is the paired screen behind a guest request.
type Device struct {
	ID           uuid.UUID
	RestaurantID uuid.UUID
	Name         string
	// RobotID is the robot the screen is mounted on, if any.
	RobotID *uuid.UUID
}

type staffKey struct{}
type deviceKey struct{}

func WithStaff(ctx context.Context, s Staff) context.Context {
	return context.WithValue(ctx, staffKey{}, s)
}

func StaffFrom(ctx context.Context) (Staff, bool) {
	s, ok := ctx.Value(staffKey{}).(Staff)
	return s, ok
}

func WithDevice(ctx context.Context, d Device) context.Context {
	return context.WithValue(ctx, deviceKey{}, d)
}

func DeviceFrom(ctx context.Context) (Device, bool) {
	d, ok := ctx.Value(deviceKey{}).(Device)
	return d, ok
}
