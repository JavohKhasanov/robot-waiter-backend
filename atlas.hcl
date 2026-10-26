// Atlas project config. Desired state lives in db/schema.sql; versioned
// migrations in migrations/ are generated from it with `make migrate-diff`.
env "local" {
  src = "file://db/schema.sql"
  url = getenv("DATABASE_URL")
  dev = "docker://postgres/16/dev?search_path=public"
  migration {
    dir = "file://migrations"
  }
}
