# robot-waiter-backend

Go server for the restaurant robot-waiter system: menu, orders, kitchen
board, realtime updates and (later) robot trips. Specification:
`docs/02-bizning-TZ.md` in the project workspace.

Stack: Go 1.26, Echo v5, PostgreSQL 16, sqlc (pgx/v5), Atlas, WebSocket.

## Run locally

```sh
cp .env.example .env
make db-up      # Postgres 16 on :5436 + apply migrations
make seed       # demo restaurant, menu with photos, 14 tables
make run        # http://localhost:8080
```

`make demo-reset` wipes all orders and events and reloads demo data —
run it before a demo.

> **Demo data.** `seed/demo.json` and the photos in `seed/images/` are for
> demonstrations only. The photos are stock images (see
> `seed/images/CREDITS.md`) and must be replaced with the restaurant's own
> photos in any real installation.

## Layout

```
cmd/server        wiring only
cmd/seed          demo data loader
db/schema.sql     desired schema — source for Atlas and sqlc
db/queries/       sqlc queries (the only place SQL is written)
migrations/       Atlas versioned migrations — generated, never hand-edited
internal/
  platform/       config, db (Store.InTx), httpx (server, error envelope), clock, apperr
  restaurant/     settings: currency, timezone, locales, thresholds
  menu/ tables/   services
  httpapi/        handlers: parse, validate, call a service, render
  robot/          robot Driver interface (implementations come with trips)
  pos/            POS Connector interface + Noop
  dbq/            sqlc output — do not edit
```

## Schema changes

1. Edit `db/schema.sql`.
2. `make migrate-diff name=<what_changed>` — Atlas writes a new file in `migrations/`.
3. `make migrate-apply` and `make sqlc`.

## API (current)

```
GET /api/health
GET /api/v1/guest/menu      restaurant meta, categories, dishes (all locales)
GET /api/v1/guest/tables
GET /media/*                local images
```

Errors always use one shape: `{"error": {"code", "message", "fields"}}`.
