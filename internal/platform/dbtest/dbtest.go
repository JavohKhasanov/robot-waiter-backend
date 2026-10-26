// Package dbtest gives integration tests a throwaway Postgres database with
// the current schema. It needs DATABASE_URL (as in .env) pointing at a
// server where the user may create databases; `make test` provides it.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/JavohKhasanov/robot-waiter-backend/internal/platform/db"
)

// New creates a fresh database loaded from db/schema.sql and drops it when
// the test ends. DDL here is test infrastructure, not application SQL.
func New(t *testing.T) *db.Store {
	t.Helper()
	adminURL := os.Getenv("DATABASE_URL")
	if adminURL == "" {
		t.Skip("DATABASE_URL is not set: run `make db-up`, then `make test`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("dbtest: connect: %v", err)
	}
	defer admin.Close(context.Background())

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("dbtest: random name: %v", err)
	}
	name := "rwtest_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("dbtest: create database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Errorf("dbtest: connect for cleanup: %v", err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("dbtest: drop database %s: %v", name, err)
		}
	})

	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatalf("dbtest: parse DATABASE_URL: %v", err)
	}
	u.Path = "/" + name
	testURL := u.String()

	schema, err := os.ReadFile(schemaPath())
	if err != nil {
		t.Fatalf("dbtest: read schema: %v", err)
	}
	conn, err := pgx.Connect(ctx, testURL)
	if err != nil {
		t.Fatalf("dbtest: connect test db: %v", err)
	}
	if _, err := conn.Exec(ctx, string(schema)); err != nil {
		t.Fatalf("dbtest: load schema: %v", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatalf("dbtest: close: %v", err)
	}

	pool, err := db.Open(ctx, testURL)
	if err != nil {
		t.Fatalf("dbtest: open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return db.NewStore(pool)
}

func schemaPath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "db", "schema.sql")
}
