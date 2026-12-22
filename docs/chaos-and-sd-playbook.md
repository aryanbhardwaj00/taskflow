# Chaos Engineering & System Design Playbook

Use these controlled failure drills against your local Docker Compose stack to observe how production distributed-systems patterns behave under stress.

---

## Drill 1: Broker Outage & Transactional Outbox Recovery

**System Design Concept:** Dual-Write Problem vs. Transactional Outbox (`FOR UPDATE SKIP LOCKED`)

1. Stop RabbitMQ while keeping PostgreSQL and the API running:
   ```bash
   docker compose stop rabbitmq
   ```
2. Create a task via `POST /api/v1/tasks`.
   - Observe: The API still returns `201 Created` because the task and its `outbox_events` row commit together in PostgreSQL.
   - Check `outbox_events`:
     ```bash
     docker exec -it taskflow_postgres psql -U postgres -d taskflow_db -c "SELECT event_type, status, retry_count FROM outbox_events ORDER BY created_at DESC LIMIT 5;"
     ```
3. Bring RabbitMQ back up:
   ```bash
   docker compose start rabbitmq
   ```
4. Observe the Outbox Relay in `docker compose logs -f api` publish the pending rows and mark them `published`, while `worker` persists them into `task_audit_logs`.

---

## Drill 2: HTTP Retry Deduplication (`Idempotency-Key`)

**System Design Concept:** Idempotent APIs & Redis `SETNX` Locking

Send the exact same `POST /api/v1/tasks` request twice with `Idempotency-Key: order-999`:
- First response: `201 Created` (creates row + enqueues outbox event).
- Second response: `201 Created` with header `X-Idempotent-Replayed: true` and identical JSON body — zero duplicate DB rows or queue events.

---

## Drill 3: Optimistic Concurrency Control (`409 Conflict`)

**System Design Concept:** Optimistic Locking (`version` CAS) vs. Pessimistic Row Locks

1. Create a task (starts at `version: 1`).
2. Send `PATCH /api/v1/tasks/:id/status` with `{"status": "in_progress", "version": 1}` → `200 OK` (DB increments to `version: 2`).
3. Send another `PATCH /api/v1/tasks/:id/status` with stale `{"status": "done", "version": 1}` → `409 Conflict`.

---

## Drill 4: Exponential Backoff Delay Queues & Dead-Letter Queue (DLQ)

**System Design Concept:** Non-blocking TTL+DLX Delay Queues & Poison-Pill Isolation

1. Publish a malformed JSON payload directly to `task_events` from the RabbitMQ Management UI (`http://localhost:15672`).
2. Observe `worker` immediately `Nack(requeue=false)` it so it lands in `task_events.dlq` without blocking healthy events.
3. For transient DB failures (e.g., briefly pausing Postgres), watch messages move through `task_events.retry.1` (5s) → `task_events.retry.2` (15s) → `task_events.retry.3` (30s) before hitting `task_events.dlq`.
