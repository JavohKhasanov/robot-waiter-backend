// Command rwctl administers an installation from the server's shell until
// the admin panel exists. Passwords are typed without echo, or read from
// RW_PASSWORD for scripted installs.
//
//	rwctl user add -login dilshod -name "Dilshod" -role cook
//	rwctl user passwd -login dilshod
//	rwctl user disable -login dilshod
//	rwctl user enable -login dilshod
//
//	rwctl robot probe            read-only check of the robot and the cloud
//	rwctl robot points           points on the robot's current map
//	rwctl robot goto -point A    move to a point (needs -yes)
//	rwctl robot stop             cancel the current move
//
//	rwctl robot add -name Mars -addr 192.168.100.192   register for deliveries
//	rwctl robot route -name Mars -kitchen A -home S    where it loads and waits
//	rwctl robot table -name Mars -table 3 -point B     which point is table 3
//	rwctl robot sync -name Mars | remove -name Sim | list
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/term"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/audit"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/config"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/restaurant"
)

const usage = `usage:
  rwctl user add -login LOGIN -name NAME -role cook|manager|admin
  rwctl user passwd -login LOGIN
  rwctl user disable -login LOGIN
  rwctl user enable -login LOGIN
  rwctl robot probe | points | goto -point NAME [-yes] | stop
  rwctl robot add -name NAME [-addr ADDR] [-trays N] [-driver autoxing_local|fake]
  rwctl robot route -name NAME -kitchen POINT -home POINT
  rwctl robot table -name NAME -table N [-point POINT]
  rwctl robot sync -name NAME | remove -name NAME | list`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "rwctl:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New(usage)
	}
	switch args[0] {
	case "user":
		return runUser(args[1], args[2:])
	case "robot":
		if fleetCommands[args[1]] {
			return runFleet(args[1], args[2:])
		}
		return runRobot(args[1], args[2:])
	default:
		return errors.New(usage)
	}
}

func runUser(cmd string, args []string) error {
	fs := flag.NewFlagSet("user "+cmd, flag.ContinueOnError)
	login := fs.String("login", "", "login (lowercase)")
	name := fs.String("name", "", "display name")
	role := fs.String("role", "", "cook, manager or admin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	*login = strings.ToLower(strings.TrimSpace(*login))
	if *login == "" {
		return errors.New("-login is required")
	}

	cfg, err := config.LoadTools()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool)
	r, err := restaurant.NewService(store).Current(ctx)
	if err != nil {
		return err
	}

	switch cmd {
	case "add":
		if !auth.Role(*role).Valid() || strings.TrimSpace(*name) == "" {
			return errors.New("-name and -role cook|manager|admin are required")
		}
		return saveUser(ctx, store, r.ID, *login, strings.TrimSpace(*name), auth.Role(*role))
	case "passwd":
		u, err := store.Q().GetUserByLogin(ctx, dbq.GetUserByLoginParams{RestaurantID: r.ID, Login: *login})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no user %q", *login)
		}
		if err != nil {
			return err
		}
		return saveUser(ctx, store, r.ID, *login, u.Name, auth.Role(u.Role))
	case "disable", "enable":
		return setActive(ctx, store, r.ID, *login, cmd == "enable")
	default:
		return errors.New(usage)
	}
}

// saveUser creates the user or resets its password, and signs it out
// everywhere so a changed password takes effect immediately.
func saveUser(ctx context.Context, store *db.Store, restaurantID uuid.UUID, login, name string, role auth.Role) error {
	pw, err := readPassword()
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	return store.InTx(ctx, func(q *dbq.Queries) error {
		u, err := q.UpsertUser(ctx, dbq.UpsertUserParams{
			ID: uuid.Must(uuid.NewV7()), RestaurantID: restaurantID, Name: name, Login: login, PasswordHash: hash, Role: string(role),
		})
		if err != nil {
			return fmt.Errorf("save user: %w", err)
		}
		if _, err := q.RevokeUserSessions(ctx, u.ID); err != nil {
			return fmt.Errorf("sign out sessions: %w", err)
		}
		fmt.Printf("saved %s (%s, %s)\n", u.Login, u.Name, u.Role)
		return audit.Record(ctx, q, audit.Entry{
			RestaurantID: restaurantID, Action: audit.UserSaved, ObjectType: "user", ObjectID: u.ID.String(),
			New: map[string]string{"login": u.Login, "role": u.Role, "via": "rwctl"},
		})
	})
}

func setActive(ctx context.Context, store *db.Store, restaurantID uuid.UUID, login string, active bool) error {
	return store.InTx(ctx, func(q *dbq.Queries) error {
		u, err := q.GetUserByLogin(ctx, dbq.GetUserByLoginParams{RestaurantID: restaurantID, Login: login})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no user %q", login)
		}
		if err != nil {
			return err
		}
		if _, err := q.SetUserActive(ctx, dbq.SetUserActiveParams{RestaurantID: restaurantID, Login: login, IsActive: active}); err != nil {
			return fmt.Errorf("update user: %w", err)
		}
		if !active {
			if _, err := q.RevokeUserSessions(ctx, u.ID); err != nil {
				return fmt.Errorf("sign out sessions: %w", err)
			}
		}
		fmt.Printf("%s active=%v\n", login, active)
		return audit.Record(ctx, q, audit.Entry{
			RestaurantID: restaurantID, Action: audit.UserActiveChanged, ObjectType: "user", ObjectID: u.ID.String(),
			Old: map[string]bool{"active": u.IsActive}, New: map[string]bool{"active": active},
		})
	})
}

func readPassword() (string, error) {
	if pw := os.Getenv("RW_PASSWORD"); pw != "" {
		return pw, auth.CheckPasswordPolicy(pw)
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("no terminal: set RW_PASSWORD")
	}
	fmt.Print("Password: ")
	a, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}
	fmt.Print("Repeat: ")
	b, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}
	if string(a) != string(b) {
		return "", errors.New("passwords do not match")
	}
	return string(a), auth.CheckPasswordPolicy(string(a))
}
