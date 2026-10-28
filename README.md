# robot-waiter-backend

Go server for the restaurant robot-waiter system: menu, orders, kitchen
board, realtime updates and (later) robot trips. Specification:
`docs/02-bizning-TZ.md` in the project workspace.

Stack: Go 1.26, Echo v5, PostgreSQL 16, sqlc (pgx/v5), Atlas, WebSocket.

## Run locally

```sh
make env        # .env with a fresh JWT_SECRET and DEMO_PASSWORD
make db-up      # Postgres 16 on :5436 + apply migrations
make seed       # demo restaurant, menu with photos, 14 tables, staff accounts
make run        # http://localhost:8080
```

Demo staff accounts: `admin` (administrator), `menejer` (manager),
`oshpaz` (cook), all with `DEMO_PASSWORD` from `.env`.

`make demo-reset` wipes all orders and events and reloads demo data —
run it before a demo.

### Demo on one URL

```sh
make demo        # builds ../robot-waiter-frontend, runs server + Caddy
```

Open `http://<this-machine>:8088/` on any device on the same network:
`/guest?table=7` on the robot screen or a tablet, `/kitchen` on the
kitchen screen. `make demo-seed` resets the data, `make demo-down` stops it.
For HTTPS (needed for the screen wake lock) see `deploy/Caddyfile`.

> **Demo data.** `seed/demo.json` and the photos in `seed/images/` are for
> demonstrations only. The photos are stock images (see
> `seed/images/CREDITS.md`) and must be replaced with the restaurant's own
> photos in any real installation.

## Layout

```
cmd/server        wiring only
cmd/seed          demo data loader
cmd/rwctl         admin CLI: users, robots, tables
cmd/axsim         simulated AutoXing robot for work without hardware
db/schema.sql     desired schema — source for Atlas and sqlc
db/queries/       sqlc queries (the only place SQL is written)
migrations/       Atlas versioned migrations — generated, never hand-edited
internal/
  platform/       config, db (Store.InTx), httpx (server, error envelope), clock, apperr
  restaurant/     settings: currency, timezone, locales, thresholds
  menu/ tables/   services
  orders/         order lifecycle: idempotent create, state machine, kitchen actions
  events/         domain events (written in the same tx) and the LISTEN relay
  realtime/       WebSocket hub and the projector: committed event -> screens
  httpapi/        handlers: parse, validate, call a service, render
  robot/          robot Driver interface; fake (in memory), autoxing/local (LAN),
                  autoxing/sim (the LAN API replaying traces from the demo robot)
  robots/ trips/  robot registry and status; multi-stop trips and their runner
  pos/            POS Connector interface + Noop
  dbq/            sqlc output — do not edit
```

## Schema changes

1. Edit `db/schema.sql`.
2. `make migrate-diff name=<what_changed>` — Atlas writes a new file in `migrations/`.
3. `make migrate-apply` and `make sqlc`.

## How a change reaches the screens

1. A service changes an order inside `Store.InTx`: row lock, one version
   bump, status history and `domain_events` rows, `pg_notify` — one
   transaction. A no-op (two cooks tapping the same button) writes nothing.
2. Postgres delivers the notification only on commit.
3. `events.Relay` reads the event and the `realtime.Projector` pushes the
   order's full current state to `kitchen` and `guest:<order-id>`.
4. Clients replace their copy when the version is newer. They also reload
   over REST on every (re)connect and poll slowly, so a lost message costs
   a refresh, never data.

## API (current)

```
GET    /api/health
GET    /api/v1/guest/menu                         restaurant meta, categories, dishes
GET    /api/v1/guest/tables
POST   /api/v1/guest/orders                       Idempotency-Key header required
GET    /api/v1/guest/orders/:id
GET    /api/v1/kitchen/orders                     board + urgency thresholds
POST   /api/v1/kitchen/orders/:id/accept
POST   /api/v1/kitchen/orders/:id/start
POST   /api/v1/kitchen/orders/:id/ready
POST   /api/v1/kitchen/orders/:id/items/:item/ready
DELETE /api/v1/kitchen/orders/:id/items/:item/ready
POST   /api/v1/kitchen/orders/:id/cancel          {"reason": "..."}
POST   /api/v1/auth/login | refresh | logout
GET    /api/v1/auth/me
POST   /api/v1/devices/pair                       {"login", "password", "name"}
GET    /api/v1/ws?channels=kitchen,guest:<id>     WebSocket
POST   /api/v1/admin/robots/:id/link-code         a code to pair a robot's app (admin)
POST   /api/v1/robot-link/pair                    {"code", "name"} → {"key", "robot_id"}
GET    /api/v1/robot-link                         the robot app's WebSocket (X-Device-Key)
GET    /media/*                                   local images
```

Errors always use one shape: `{"error": {"code", "message", "fields"}}`.
A repeated order with the same `Idempotency-Key` and body returns the first
order with `200` and `Idempotent-Replayed: true`; a different body is `422`.

## Who may call what (TZ 10)

| Caller | Credential | Reaches |
|---|---|---|
| Robot screen | `X-Device-Key` from pairing | `/api/v1/guest/*`, socket channel `guest:<order>` (`device_key` query) |
| Staff (any role) | `Authorization: Bearer <access token>` | `/api/v1/kitchen/*`, socket channel `kitchen` (`access_token` query) |
| Manager / admin | login + password | `POST /api/v1/devices/pair` |
| Robot's app (robot link) | pairing code from the panel, then `X-Device-Key` | `GET /api/v1/robot-link` only |

- `POST /api/v1/auth/login` returns a 15-minute access token and sets the
  refresh token as an `HttpOnly`, `SameSite=Strict` cookie scoped to
  `/api/v1/auth`. `POST /auth/refresh` rotates it; reusing a rotated token
  revokes the whole session (theft). `POST /auth/logout`, `GET /auth/me`.
- 5 failed sign-ins per login and IP lock that pair out for 15 minutes.
- Sign-ins, failures, logouts, token reuse and pairing go to `audit_log`;
  order history records the device or staff member behind every change.
- Real installs: create users with `rwctl` (password typed without echo):

  ```sh
  go run ./cmd/rwctl user add -login dilshod -name "Dilshod" -role cook
  go run ./cmd/rwctl user passwd -login dilshod
  go run ./cmd/rwctl user disable -login dilshod
  ```

## Working without the robot

`cmd/axsim` serves the AutoXing LAN API (REST and the topic WebSocket) on
:8090. It replays telemetry recorded on the client's robot on 26.10.2026
(battery, positioning, wheel state, alerts) on its Floor1 map, and drives
moves itself in a straight line, because no recording of the robot driving
exists yet. The server talks to it through the real `autoxing_local`
driver, so setting it up is the same rehearsal as for the robot:

The short way: `make sim` in one terminal, then `make sim-robot`: it
registers the simulated robot, puts tables 1–4 on its points A, C, D, S and
takes the in-memory Demo robot out of the fleet. `make sim-robot-off`
brings the Demo robot back; `make demo-reset` re-adds it too, so run
`make sim-robot` again after a reset. By hand:

```sh
go run ./cmd/axsim                              # healthy, docked
go run ./cmd/axsim -trace charger-motor-fault   # as found: motor fault, then remote control
go run ./cmd/rwctl robot add -name Sim -addr 127.0.0.1:8090 -serial ""
go run ./cmd/rwctl robot route -name Sim -kitchen B -home "Charging pile 1046I"
go run ./cmd/rwctl robot table -name Sim -table 4 -point D
go run ./cmd/rwctl robot remove -name Sim       # before a demo with the real one
```

Faults the recordings lack are injected while it runs:
`curl -d '{"emergency_stop": true}' 127.0.0.1:8090/_sim/state`, then
`'{"reset": true}'`; `curl -d '{"code": 15}' 127.0.0.1:8090/_sim/fail`
fails the current move; `curl 127.0.0.1:8090/_sim` shows its state.
New recordings from `tools/robot-watch.py` (in the project folder) replay
with `-trace path/to/trace.jsonl`.

### Robots outside the LAN

When the server runs in the cloud, a robot is added with the driver
`autoxing_link`. Our Android app on the robot then dials in and relays its
LAN API (`internal/robotlink`). The LAN driver and the trip runner run
unchanged on top of it. To try it without the robot:

1. Run `make sim`.
2. Add a robot with that driver in the admin panel, and press **Pairing
   code** on it.
3. Run the app (robot-waiter-mobile) on an emulator. Use the server address
   `10.0.2.2:5173` and the robot API `10.0.2.2:8090`, then enter the code.

In Go tests, `internal/robotlink/linktest` plays the app. The recorded trip
runs over the LAN and over a link alike (`internal/trips/faults_test.go`).

A robot whose `/wheel_state` reports an error, a mode other than `auto` or
the emergency stop, or whose position is lost, is not sent anywhere:
dispatch and errands answer `409 robot_fault`, and a trip already out
waits for the fault to clear without spending attempts.

## Deploying

A server that hosts other projects behind its own HTTPS proxy runs
`compose.prod.yaml`. Only the web entry point is published, on the Docker
bridge (`172.17.0.1:3030`). The robots reach the server through their app
(see "Robots outside the LAN"). The steps are in
[deploy/DEPLOY.md](deploy/DEPLOY.md), and `./deploy/deploy.sh` is both the
first start and every update.

## Backups

The `backup` service (profiles `app` and `demo`) dumps the database and
archives the dish photos every night at `BACKUP_AT` (03:30 Tashkent by
default) into `BACKUP_DIR` (`./var/backups`) and deletes what is older than
`BACKUP_KEEP_DAYS` (30). Copy that folder off the machine as well.

```sh
make backup                                   # one now
make restore file=db-20261027-192038.dump media=media-20261027-192038.tar.gz
```

`restore` stops the server, loads the dump in one transaction (a failed
restore changes nothing), replaces the photos if `media=` is given, and
starts the server again.

## Tests

`make test` runs everything; integration tests create a throwaway
database per test on the Postgres from `make db-up`.
