// Package audit records who did what (TZ 5.3.6). Entries are written with
// the same queries handle as the change, so they commit or roll back with it.
package audit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
)

// Actions. Add new ones; never rename.
const (
	AuthLogin         = "auth.login"
	AuthLoginFailed   = "auth.login_failed"
	AuthLogout        = "auth.logout"
	AuthRefreshReuse  = "auth.refresh_reuse"
	DevicePaired      = "device.paired"
	DevicePairDenied  = "device.pair_denied"
	UserSaved         = "user.saved"
	UserActiveChanged = "user.active_changed"
	UserPasswordSet   = "user.password_set"
	DeviceRevoked     = "device.revoked"
	RobotLinkCode     = "robot.link_code_issued"
	RobotLinkPaired   = "robot.link_paired"

	// Admin panel (TZ 5.3).
	CategorySaved   = "menu.category_saved"
	DishSaved       = "menu.dish_saved"
	DishAvailable   = "menu.dish_availability"
	DishImageSet    = "menu.dish_image"
	MenuReordered   = "menu.reordered"
	TableSaved      = "table.saved"
	TableCallCode   = "table.call_code_renewed"
	RobotSaved      = "robot.saved"
	RobotPointsSync = "robot.points_synced"
	SettingsSaved   = "settings.saved"
)

// By is who makes an admin change and from where. UserID is nil for the
// command line tools.
type By struct {
	RestaurantID uuid.UUID
	UserID       *uuid.UUID
	IP           string
}

// Entry describes a change by b to one object.
func (b By) Entry(action, objectType, objectID string, old, new any) Entry {
	return Entry{
		RestaurantID: b.RestaurantID, UserID: b.UserID, Action: action,
		ObjectType: objectType, ObjectID: objectID, Old: old, New: new, IP: b.IP,
	}
}

type Entry struct {
	RestaurantID uuid.UUID
	UserID       *uuid.UUID
	DeviceID     *uuid.UUID
	Action       string
	ObjectType   string
	ObjectID     string
	Old, New     any // marshalled to jsonb; nil stays NULL
	IP           string
}

func Record(ctx context.Context, q *dbq.Queries, e Entry) error {
	old, err := marshal(e.Old)
	if err != nil {
		return fmt.Errorf("audit: %s old value: %w", e.Action, err)
	}
	nw, err := marshal(e.New)
	if err != nil {
		return fmt.Errorf("audit: %s new value: %w", e.Action, err)
	}
	if err := q.InsertAudit(ctx, dbq.InsertAuditParams{
		RestaurantID: e.RestaurantID,
		UserID:       e.UserID,
		DeviceID:     e.DeviceID,
		Action:       e.Action,
		ObjectType:   emptyToNil(e.ObjectType),
		ObjectID:     emptyToNil(e.ObjectID),
		OldValue:     old,
		NewValue:     nw,
		Ip:           emptyToNil(e.IP),
	}); err != nil {
		return fmt.Errorf("audit: insert %s: %w", e.Action, err)
	}
	return nil
}

func marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

func emptyToNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
