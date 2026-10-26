-- name: InsertDomainEvent :one
INSERT INTO domain_events (restaurant_id, type, aggregate_type, aggregate_id,
                           aggregate_version, payload, actor_type, actor_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id;

-- name: NotifyDomainEvent :exec
-- Delivered by Postgres only when the surrounding transaction commits.
SELECT pg_notify('domain_events', sqlc.arg(event_id)::text);

-- name: GetDomainEvent :one
SELECT * FROM domain_events WHERE id = $1;

-- name: ListAggregateEvents :many
SELECT * FROM domain_events
WHERE aggregate_type = $1 AND aggregate_id = $2
ORDER BY id;

-- name: ListenDomainEvents :exec
-- Run on a dedicated connection held by the relay.
LISTEN domain_events;
