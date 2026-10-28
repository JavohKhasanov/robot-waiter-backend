# Deploying to a shared server

This guide covers one server that also hosts other projects, with an HTTPS
proxy already in front of it. The same images run on a computer inside a
restaurant: use `compose.yaml` with the `app` profile, and the robots
switch to the `autoxing_local` driver.

```
robot.staydy.uz ─► proxy with TLS (pos-caddy-1) ─► 172.17.0.1:3030  web: Caddy, the frontend, /api, /media
                                                              └─► server ─► postgres (no published port)
Robots: our app on each robot dials wss://robot.staydy.uz/api/v1/robot-link
```

Only port **3030** is published, and only on the Docker bridge, so the
internet reaches it only through the proxy. The other projects on the
server use ports 3000, 8081, 8083, 8085, 3010–3013, 8090, 3020 and 8095.
Before the first start, check that 3030 is free:

```bash
ss -ltn | grep ':3030\b'   # must print nothing
```

## 1. Prepare the server (once)

```bash
docker --version && docker compose version   # compose 2.17 or newer (dockerfile_inline)
mkdir -p /opt/robot-waiter && cd /opt/robot-waiter
```

The repos are private. Give the server a read-only deploy key for each
repo:

```bash
ssh-keygen -t ed25519 -f ~/.ssh/rw_backend -N ""
ssh-keygen -t ed25519 -f ~/.ssh/rw_frontend -N ""
cat >> ~/.ssh/config <<'EOF'
Host github-rw-backend
  HostName github.com
  IdentityFile ~/.ssh/rw_backend
Host github-rw-frontend
  HostName github.com
  IdentityFile ~/.ssh/rw_frontend
EOF
```

Add each `.pub` file under GitHub → the repo → Settings → Deploy keys, as
read-only. Then clone both repos side by side:

```bash
git clone -b main git@github-rw-backend:JavohKhasanov/robot-waiter-backend.git
git clone -b main git@github-rw-frontend:JavohKhasanov/robot-waiter-frontend.git
```

## 2. Create `.env`

```bash
cd /opt/robot-waiter/robot-waiter-backend
cp deploy/env.prod.example .env
openssl rand -base64 48 | tr -d '\n/+='; echo   # run once per secret, paste each into .env
nano .env
chmod 600 .env
```

`POSTGRES_PASSWORD` and `JWT_SECRET` are required. Set `DEMO_PASSWORD` only
for a demo.

## 3. Start

```bash
./deploy/deploy.sh
```

The script pulls both repos, builds the images and starts everything. It
then waits until `/api/health` answers. The database schema migrates on
each start. After this first run, GitHub Actions runs the same script
(section 8).

## 4. Point the subdomain at it

1. Create a DNS A record for the subdomain pointing at the server's IP. For
   `robot.staydy.uz` this is done (167.86.111.119).
2. Add a block for it to the Caddyfile of the proxy container. Caddy gets
   the certificate itself:

   ```
   robot.staydy.uz {
   	reverse_proxy 172.17.0.1:3030
   }
   ```

3. Find the Caddyfile and reload the proxy:

   ```bash
   docker inspect pos-caddy-1 --format '{{range .Mounts}}{{.Source}} -> {{.Destination}}{{println}}{{end}}'
   docker exec pos-caddy-1 caddy reload --config /etc/caddy/Caddyfile
   ```

4. If the POS repo keeps that Caddyfile, add the block there too. Otherwise
   the next POS deploy removes it.

Dish photos are uploaded up to 12 MB. If the proxy limits request bodies,
add `request_body { max_size 16MB }` to the block.

## 5. Demo data and a simulated robot (optional)

To fill a demo with data and a simulated robot:

```bash
dc() { docker compose -f compose.prod.yaml "$@"; }
dc exec -e DEMO_PASSWORD server /app/seed -reset -data /app/data/demo.json -images /app/data/images
dc --profile sim up -d
dc exec server /app/rwctl robot add -name Sim -addr sim:8090 -serial ""
dc exec server /app/rwctl robot route -name Sim -kitchen B -home "Charging pile 1046I"
for tp in 1:A 2:C 3:D 4:S; do dc exec server /app/rwctl robot table -name Sim -table ${tp%%:*} -point ${tp##*:}; done
dc exec server /app/rwctl robot remove -name "Demo robot"
```

The seed's dish photos are stock images. A real restaurant must replace
them.

## 6. A real restaurant

- **Staff accounts:** create them with `dc exec server /app/rwctl user add …`
  (see the README). Leave `DEMO_PASSWORD` empty.
- **Robots:** in the admin panel → Robots, add each robot with the driver
  "through the robot's app".
  1. Press **Pairing code**.
  2. On the robot, open the screen app's settings (five taps in the
     top-left corner) → Robot link, and enter the code.
  3. Then **Read map**, and set the kitchen and home points.
- **Robot screens:** set the app's server address to `robot.staydy.uz`
  (a bare domain means https) and pair as usual.

## 7. Backups

Every night at 03:30 Tashkent time, the database and the photos are saved
into `./var/backups`, kept for 30 days. Copy that folder off the server
too. To back up now, or to restore:

```bash
dc run --rm backup now
dc stop server
dc run --rm backup restore db-YYYYMMDD-HHMMSS.dump
dc run --rm backup restore-media media-YYYYMMDD-HHMMSS.tar.gz   # if photos too
dc start server
```

## 8. Deploy on push (GitHub Actions)

Both repos have `.github/workflows/deploy.yml`. Every push and pull request
runs the checks:

- **Backend:** gofmt, vet and the tests against a Postgres service.
- **Frontend:** the type check and the build.

A push to `main` that passes the checks connects to the server over SSH and
runs `./deploy/deploy.sh`. The script pulls both repos, so a push to either
repo deploys the latest of both. A concurrency group and the script's lock
keep two deploys from overlapping.

Before the first deploy:

1. On the server, make a key for GitHub Actions. Restrict it so that it
   can only run the deploy, nothing else:

   ```bash
   ssh-keygen -t ed25519 -f ~/.ssh/gha_robot_waiter -N "" -C gha-robot-waiter
   echo "command=\"cd /opt/robot-waiter/robot-waiter-backend && ./deploy/deploy.sh\",no-port-forwarding,no-agent-forwarding,no-X11-forwarding,no-pty $(cat ~/.ssh/gha_robot_waiter.pub)" >> ~/.ssh/authorized_keys
   cat ~/.ssh/gha_robot_waiter   # the private key, for SERVER_SSH_KEY
   ```

2. Add these secrets to **both** repos (Settings → Secrets and variables →
   Actions):
   - `SERVER_HOST`: 167.86.111.119
   - `SERVER_USER`: the server user, such as `root`
   - `SERVER_SSH_KEY`: the private key, including the BEGIN and END lines
   - `SERVER_PORT`: only if SSH is not on port 22
3. Do the first start by hand (sections 1–4). The workflow only updates an
   installation that already exists.

Day to day, work goes on a `feat/...` branch. Merging it into `main`
deploys it.
