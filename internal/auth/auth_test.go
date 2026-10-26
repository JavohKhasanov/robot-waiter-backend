package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/auth"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/dbq"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/devices"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/apperr"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/clock"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/dbtest"
)

const (
	secret   = "test-secret-test-secret-test-secret-123"
	password = "correct horse"
)

type env struct {
	store *db.Store
	clk   *clock.Manual
	svc   *auth.Service
	devs  *devices.Service
	fx    dbtest.Fixture
}

func setup(t *testing.T) env {
	t.Helper()
	store := dbtest.New(t)
	fx := dbtest.Seed(t, store)
	dbtest.SeedUser(t, store, fx.RestaurantID, "oshpaz", "cook", password)
	dbtest.SeedUser(t, store, fx.RestaurantID, "menejer", "manager", password)
	clk := clock.NewManual(time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC))
	tokens, err := auth.NewTokens(secret, 15*time.Minute, clk)
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(store, tokens, clk, 30*24*time.Hour, auth.NewLimiter(5, 15*time.Minute))
	return env{store: store, clk: clk, svc: svc, devs: devices.NewService(store, svc, clk), fx: fx}
}

func creds(login, pw string) auth.Credentials {
	return auth.Credentials{Login: login, Password: pw, IP: "10.0.0.5", UserAgent: "test"}
}

func code(err error) string {
	if e, ok := apperr.As(err); ok {
		return e.Code
	}
	if err != nil {
		return "unexpected: " + err.Error()
	}
	return ""
}

func TestLoginAndAccessToken(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	s, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("  OSHPAZ ", password))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if s.Staff.Role != auth.RoleCook || s.AccessToken == "" || s.RefreshToken == "" {
		t.Fatalf("session: %+v", s.Staff)
	}
	st, err := e.svc.Authenticate(s.AccessToken)
	if err != nil || st.UserID != s.Staff.UserID || st.RestaurantID != e.fx.RestaurantID {
		t.Fatalf("authenticate: %+v %v", st, err)
	}
	e.clk.Advance(16 * time.Minute)
	if _, err := e.svc.Authenticate(s.AccessToken); code(err) != "token_expired" {
		t.Errorf("after 16 min: %v, want token_expired", code(err))
	}
	if _, err := e.svc.Authenticate("not-a-jwt"); code(err) != "unauthorized" {
		t.Errorf("garbage token: %v, want unauthorized", code(err))
	}
}

func TestWrongPasswordsAreRateLimited(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	for i := range 5 {
		_, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("oshpaz", "wrong password"))
		if code(err) != "invalid_credentials" {
			t.Fatalf("attempt %d: %v, want invalid_credentials", i, code(err))
		}
	}
	// Even the right password is refused while locked out.
	_, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("oshpaz", password))
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.KindRateLimited || ae.RetryAfter <= 0 {
		t.Fatalf("locked out: %v, want rate limited with Retry-After", err)
	}
	e.clk.Advance(16 * time.Minute)
	if _, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("oshpaz", password)); err != nil {
		t.Errorf("after the window: %v", err)
	}

	// Unknown logins get the same answer as wrong passwords.
	if _, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("nobody", password)); code(err) != "invalid_credentials" {
		t.Errorf("unknown login: %v", code(err))
	}
	rows, err := e.store.Q().ListAudit(ctx, dbq.ListAuditParams{RestaurantID: e.fx.RestaurantID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, r := range rows {
		if r.Action == "auth.login_failed" {
			failed++
		}
	}
	if failed != 6 {
		t.Errorf("audited %d failed sign-ins, want 6", failed)
	}
}

func TestRefreshRotatesAndDetectsReuse(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	first, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("oshpaz", password))
	if err != nil {
		t.Fatalf("login: %v", err)
	}

	second, err := e.svc.Refresh(ctx, first.RefreshToken, creds("", ""))
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh token was not rotated")
	}

	// Two tabs refreshing together: the old token is accepted briefly.
	if _, err := e.svc.Refresh(ctx, first.RefreshToken, creds("", "")); err != nil {
		t.Errorf("reuse within grace: %v", err)
	}

	// Later reuse of a rotated token means it leaked: the family dies.
	e.clk.Advance(time.Minute)
	if _, err := e.svc.Refresh(ctx, first.RefreshToken, creds("", "")); code(err) != "session_invalid" {
		t.Fatalf("reuse after grace: %v, want session_invalid", code(err))
	}
	if _, err := e.svc.Refresh(ctx, second.RefreshToken, creds("", "")); code(err) != "session_invalid" {
		t.Errorf("legit token after theft: %v, want session_invalid (family revoked)", code(err))
	}
}

func TestLogoutEndsSession(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	s, err := e.svc.Login(ctx, e.fx.RestaurantID, creds("oshpaz", password))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if err := e.svc.Logout(ctx, s.RefreshToken, "10.0.0.5"); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if _, err := e.svc.Refresh(ctx, s.RefreshToken, creds("", "")); code(err) != "session_invalid" {
		t.Errorf("refresh after logout: %v", code(err))
	}
	if err := e.svc.Logout(ctx, "rwr_unknown", ""); err != nil {
		t.Errorf("logout with unknown token: %v", err)
	}
}

func TestPairingNeedsManagerAndKeyWorks(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	_, err := e.devs.Pair(ctx, e.fx.RestaurantID, creds("oshpaz", password), "Robot 1")
	if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.KindForbidden {
		t.Errorf("cook pairing: %v, want forbidden", err)
	}

	p, err := e.devs.Pair(ctx, e.fx.RestaurantID, creds("menejer", password), "Robot 1")
	if err != nil {
		t.Fatalf("pair: %v", err)
	}
	d, err := e.devs.Authenticate(ctx, p.Key)
	if err != nil || d.ID != p.Device.ID || d.RestaurantID != e.fx.RestaurantID {
		t.Fatalf("authenticate key: %+v %v", d, err)
	}
	if _, err := e.devs.Authenticate(ctx, p.Key+"x"); code(err) != "device_unauthorized" {
		t.Errorf("wrong key: %v", code(err))
	}
}
