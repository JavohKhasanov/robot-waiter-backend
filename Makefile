-include .env
export

.PHONY: env db-up db-down migrate-diff migrate-apply sqlc generate run seed demo-reset test check demo demo-seed demo-down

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
