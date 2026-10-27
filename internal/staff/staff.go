// Package staff manages staff accounts from the admin panel (TZ 5.3.4):
// add, change role, block, reset a password. Signing in lives in auth.
package staff

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

const maxNameLen = 80

// Logins are typed on a kitchen tablet: lowercase letters, digits, dot,
// dash and underscore.
var loginRe = regexp.MustCompile(`^[a-z0-9._-]{3,64}$`)

type User struct {
	ID          uuid.UUID
	Name        string
	Login       string
	Role        auth.Role
	Active      bool
	LastLoginAt *time.Time
	CreatedAt   time.Time
}

type NewUser struct {
	Name     string
	Login    string
	Role     auth.Role
	Password string
}

type Update struct {
	Name   string
	Role   auth.Role
	Active bool
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

func (s *Service) List(ctx context.Context, restaurantID uuid.UUID) ([]User, error) {
	rows, err := s.store.Q().ListUsers(ctx, restaurantID)
	if err != nil {
		return nil, fmt.Errorf("staff: list: %w", err)
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, by audit.By, in NewUser) (User, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	problems := checkNameRole(in.Name, in.Role)
	if !loginRe.MatchString(in.Login) {
		problems["login"] = "3-64 characters: a-z, 0-9, dot, dash, underscore"
	}
	if err := auth.CheckPasswordPolicy(in.Password); err != nil {
		problems["password"] = err.Error()
	}
	if len(problems) > 0 {
		return User{}, apperr.Validation(problems)
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return User{}, err
	}
	var out User
	err = s.store.InTx(ctx, func(q *dbq.Queries) error {
		row, err := q.InsertUser(ctx, dbq.InsertUserParams{
			ID: uuid.Must(uuid.NewV7()), RestaurantID: by.RestaurantID, Name: in.Name, Login: in.Login,
			PasswordHash: hash, Role: string(in.Role),
		})
		if db.IsUnique(err, "users_restaurant_id_login_key") {
			return apperr.Conflict("login_taken", "this login is already used")
		}
		if err != nil {
			return fmt.Errorf("staff: insert: %w", err)
		}
		out = fromRow(row)
		return audit.Record(ctx, q, by.Entry(audit.UserSaved, "user", row.ID.String(), nil, out))
	})
	return out, err
}

// Update changes name, role and access. A blocked or demoted user is
// signed out everywhere: refresh stops working at once and the access
// token in hand runs out within minutes. The last active admin cannot
// lock everyone out, and nobody can block or demote themselves.
func (s *Service) Update(ctx context.Context, by audit.By, id uuid.UUID, in Update) (User, error) {
	in.Name = strings.TrimSpace(in.Name)
	if problems := checkNameRole(in.Name, in.Role); len(problems) > 0 {
		return User{}, apperr.Validation(problems)
	}
	var out User
	err := s.store.InTx(ctx, func(q *dbq.Queries) error {
		prev, err := q.GetUserInRestaurant(ctx, dbq.GetUserInRestaurantParams{RestaurantID: by.RestaurantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("user_not_found", "user not found")
		}
		if err != nil {
			return fmt.Errorf("staff: get: %w", err)
		}
		lostAccess := !in.Active && prev.IsActive
		demoted := auth.Role(prev.Role) != in.Role
		if by.UserID != nil && *by.UserID == id && (lostAccess || demoted) {
			return apperr.Conflict("cannot_change_self", "you cannot block yourself or change your own role")
		}
		if prev.Role == string(auth.RoleAdmin) && prev.IsActive && (lostAccess || in.Role != auth.RoleAdmin) {
			n, err := q.CountActiveAdmins(ctx, by.RestaurantID)
			if err != nil {
				return fmt.Errorf("staff: count admins: %w", err)
			}
			if n <= 1 {
				return apperr.Conflict("last_admin", "keep at least one active administrator")
			}
		}
		row, err := q.UpdateUser(ctx, dbq.UpdateUserParams{RestaurantID: by.RestaurantID, ID: id, Name: in.Name, Role: string(in.Role), IsActive: in.Active})
		if err != nil {
			return fmt.Errorf("staff: update: %w", err)
		}
		if lostAccess || demoted {
			if _, err := q.RevokeUserSessions(ctx, id); err != nil {
				return fmt.Errorf("staff: revoke sessions: %w", err)
			}
		}
		out = fromRow(row)
		action := audit.UserSaved
		if prev.IsActive != in.Active {
			action = audit.UserActiveChanged
		}
		return audit.Record(ctx, q, by.Entry(action, "user", id.String(), fromRow(prev), out))
	})
	return out, err
}

// SetPassword gives a user a new password and signs them out everywhere.
func (s *Service) SetPassword(ctx context.Context, by audit.By, id uuid.UUID, password string) error {
	if err := auth.CheckPasswordPolicy(password); err != nil {
		return apperr.Validation(map[string]string{"password": err.Error()})
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	return s.store.InTx(ctx, func(q *dbq.Queries) error {
		n, err := q.SetUserPassword(ctx, dbq.SetUserPasswordParams{RestaurantID: by.RestaurantID, ID: id, PasswordHash: hash})
		if err != nil {
			return fmt.Errorf("staff: set password: %w", err)
		}
		if n == 0 {
			return apperr.NotFound("user_not_found", "user not found")
		}
		if _, err := q.RevokeUserSessions(ctx, id); err != nil {
			return fmt.Errorf("staff: revoke sessions: %w", err)
		}
		return audit.Record(ctx, q, by.Entry(audit.UserPasswordSet, "user", id.String(), nil, nil))
	})
}

func checkNameRole(name string, role auth.Role) map[string]string {
	problems := map[string]string{}
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		problems["name"] = fmt.Sprintf("1-%d characters", maxNameLen)
	}
	if !role.Valid() {
		problems["role"] = "cook, manager or admin"
	}
	return problems
}

func fromRow(r dbq.User) User {
	return User{
		ID: r.ID, Name: r.Name, Login: r.Login, Role: auth.Role(r.Role), Active: r.IsActive,
		LastLoginAt: r.LastLoginAt, CreatedAt: r.CreatedAt,
	}
}
