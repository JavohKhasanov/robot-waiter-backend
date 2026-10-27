-include .env
export

.PHONY: env db-up db-down migrate-diff migrate-apply sqlc generate run seed demo-reset test check demo demo-seed demo-down sim sim-robot sim-robot-off backup restore

env: ## create .env with fresh secrets (keeps an existing .env)
	@test -f .env && echo ".env exists, leaving it alone" || ( \
	  sed -e "s#^JWT_SECRET=.*#JWT_SECRET=$$(openssl rand -base64 48 | tr -d '\n')#" \
	      -e "s#^DEMO_PASSWORD=.*#DEMO_PASSWORD=$$(openssl rand -base64 9 | tr -d '/+=\n')#" \
	      .env.example > .env && echo "wrote .env" )

db-up: ## start Postgres and apply migrations
	docker compose up -d postgres
	docker compose run --rm migrate

db-down:
	docker compose down

migrate-diff: ## make migrate-diff name=add_x — diff db/schema.sql against migrations/
	atlas migrate diff --env local $(name)

migrate-apply:
	docker compose run --rm migrate

sqlc:
	sqlc generate

generate: sqlc

run:
	go run ./cmd/server

seed: ## load demo restaurant, menu, tables and photos
	go run ./cmd/seed

demo-reset: ## wipe orders and reload demo data before a demo
	go run ./cmd/seed -reset

test:
	go test ./...

check:
	go vet ./...
	go test ./...

FRONTEND_DIR ?= ../robot-waiter-frontend

demo: ## build the frontend and run everything in containers on :8088
	cd $(FRONTEND_DIR) && npm ci && npm run build
	docker compose --profile demo up -d --build
	$(MAKE) demo-seed

demo-seed: ## load (or reload) demo data inside the demo stack
	docker compose --profile demo exec -e DEMO_PASSWORD server /app/seed -reset -data /app/data/demo.json -images /app/data/images

demo-down:
	docker compose --profile demo down

# The simulated AutoXing robot stands in for the real one: the server talks
# to it through the real LAN driver. Tables 1-4 go to its points A, C, D, S
# and the in-memory "Demo robot" leaves the fleet, as in a real install.
SIM_TABLES = 1:A 2:C 3:D 4:S

sim: ## run the simulated robot on :8090 (TRACE=charger-motor-fault for the faulted one)
	go run ./cmd/axsim $(if $(TRACE),-trace $(TRACE))

sim-robot: ## register the simulated robot (run `make sim` first)
	go run ./cmd/rwctl robot add -name Sim -addr 127.0.0.1:8090 -serial ""
	go run ./cmd/rwctl robot route -name Sim -kitchen B -home "Charging pile 1046I"
	@for tp in $(SIM_TABLES); do go run ./cmd/rwctl robot table -name Sim -table $${tp%%:*} -point $${tp##*:} || exit 1; done
	-go run ./cmd/rwctl robot remove -name "Demo robot"

sim-robot-off: ## back to the in-memory Demo robot
	go run ./cmd/rwctl robot remove -name Sim
	go run ./cmd/rwctl robot add -name "Demo robot" -driver fake -serial ""
	go run ./cmd/rwctl robot route -name "Demo robot" -kitchen Kitchen -home Charger
	@for tp in $(SIM_TABLES); do go run ./cmd/rwctl robot table -name "Demo robot" -table $${tp%%:*} -point T$${tp%%:*} || exit 1; done

backup: ## back up the database and photos now into BACKUP_DIR (./var/backups)
	docker compose run --rm backup now

restore: ## make restore file=db-YYYYMMDD-HHMMSS.dump [media=media-....tar.gz]: replace the data with a backup
	@test -n "$(file)" || (echo "usage: make restore file=db-....dump [media=media-....tar.gz]"; ls -1 $${BACKUP_DIR:-./var/backups}; exit 2)
	-docker compose stop server
	docker compose run --rm backup restore $(file)
	$(if $(media),docker compose run --rm backup restore-media $(media))
	-docker compose start server
