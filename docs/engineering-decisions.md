# Engineering Decisions & Problem Log

This log tracks architectural decisions, real issues encountered, deliberately simulated problems for learning, and technical trade-offs made throughout the development of TaskFlow.

---

## Log Template

Every entry follows this standardized format:

```markdown
### [Type] Title

- **Category:** (Actually Encountered | Deliberately Simulated | Architectural Decision)
- **Problem / Context:** What was the problem or design requirement?
- **Root Cause / Why It Matters:** Why did this happen or why must we address it?
- **How We Identified It:** Observability, compiler error, panic, benchmark, test failure, etc.
- **Alternatives Considered:**
  1. Option A
  2. Option B
- **Selected Solution:** What did we implement?
- **Why We Selected It:** Justification based on requirements and Go idioms.
- **Trade-offs:** What are the downsides or compromises?
- **Verification / Testing:** How did we verify that this works as intended?
```

---

## ADR-001: Layered Clean Architecture & Standard Go Project Layout

- **Category:** Architectural Decision
- **Problem / Context:** Maintainable, testable, and idiomatic codebase structure for a task management REST API with PostgreSQL, Redis, and clean dependency injection.
- **Selected Solution:** Layered Clean Architecture within standard Go layout (`cmd/api`, `internal/...`).

---

## ADR-002: Graceful Shutdown and Custom http.Server Timeouts

- **Category:** Architectural Decision
- **Problem / Context:** Prevent dropped in-flight connections on container redeployment and protect against connection leaks (Slowloris).
- **Selected Solution:** Configured custom `&http.Server` with explicit read/write/idle timeouts and captured `SIGINT`/`SIGTERM` via `signal.Notify` for graceful 5s shutdown.

---

## ADR-003: 12-Factor App Environment Configuration & Fail-Fast Validation

- **Category:** Architectural Decision
- **Problem / Context:** Portable configuration across dev, CI, and containers without hardcoded secrets.
- **Selected Solution:** Implemented `internal/config/config.go` with grouped structs, `.env` loading, and startup fail-fast validation.

---

## ADR-004: PostgreSQL Connection Pool Tuning & Docker Volume Initialization Gotchas

- **Category:** Actually Encountered
- **Problem / Context:** Port conflict on `5432`, missing `taskflow_db` volume state, nil pointer panic on startup failure, and password mismatch after changing compose file.
- **Selected Solution:** Mapped host port `5431:5432`; used `log.Fatalf` in `main.go` on DB failure; added nil-check in `db.Close()`; used `docker compose down -v` to reset volume cleanly.

---

## ADR-005: Bcrypt Password Hashing with Work Factor Tuning & DTO Protection

- **Category:** Architectural Decision
- **Problem / Context:** User passwords must be stored securely to prevent credential recovery in case of data breaches.
- **Selected Solution:** Selected bcrypt with `DefaultCost` (10), enforced `json:"-"` struct tag on `model.User.PasswordHash`, and separated database models from API DTOs.

---

## ADR-006: JWT Signing (HS256) & Explicit Algorithm Verification

- **Category:** Architectural Decision
- **Problem / Context:** Stateless, horizontal-scaling authentication without querying the database on every HTTP request.
- **Selected Solution:** Implemented HS256 JWT access tokens with embedded `UserClaims` and enforced `token.Method.(*jwt.SigningMethodHMAC)` type assertion before evaluating the signature.

---

## ADR-007: Gin Middleware Interceptor Pattern & Context-Scoped Identity

- **Category:** Architectural Decision
- **Problem / Context:** Handlers require verified user identity without duplicating JWT parsing.
- **Selected Solution:** Created `AuthMiddleware` checking `Authorization: Bearer <token>`, validating claims, and binding `userID`, `userEmail`, and `userRole` into `gin.Context`.

---

## ADR-008: Object-Level Authorization (IDOR Defense) & Role-Based Access Control (RBAC)

- **Category:** Architectural Decision
- **Problem / Context:** Prevent users from tampering with other users' tasks via URL manipulation (IDOR). Enforce administrative privileges.
- **Selected Solution:** Enforced object ownership in SQL queries (`WHERE id = $1 AND user_id = $2`) with `tag.RowsAffected() == 0` checking. Implemented `RequireRoles` middleware for route-level RBAC returning `HTTP 403 Forbidden`.

---

## ADR-009: In-Memory Redis Client Initialization & Host Port Mapping

- **Category:** Actually Encountered & Architectural Decision
- **Problem / Context:** Host port `6379` already in use; need an in-memory caching client with connection pooling and startup connectivity check.
- **Selected Solution:** Mapped host port `6378:6379` in `docker-compose.yml`, matched `REDIS_PORT=6378` in `.env`, and initialized `internal/infra/redis.go` with `PoolSize: 20` and immediate `rdb.Ping(ctx)`.

---

## ADR-010: Cache-Aside Caching Strategy & Invalidation via Deletion

- **Category:** Architectural Decision
- **Problem / Context:** High database read load on frequent task lookups; risks of stale or inconsistent cache data when tasks are updated or deleted.
- **Selected Solution:** Implemented the Cache-Aside pattern in `internal/service/task_service.go`: Read from Redis $\rightarrow$ on miss query PostgreSQL and populate Redis with TTL. On update/delete, update PostgreSQL first and immediately delete (`DEL`) the Redis key. Gracefully degraded if Redis is unreachable.

---

## ADR-011: Distributed Redis Rate Limiting & Fail-Open Throttling

- **Category:** Architectural Decision
- **Problem / Context:** Protecting public endpoints (login/register) from brute-force password guessing and preventing API resource exhaustion across distributed server instances.
- **Selected Solution:** Implemented `RateLimiter` middleware in `internal/middleware/rate_limit_middleware.go` using Redis `INCR` and `EXPIRE` grouped by time buckets (`unixTime / windowSec`). Identifies clients by `userID` (authenticated) or `ClientIP` (unauthenticated). Enforces "Fail Open" (logs warning and permits traffic if Redis blips). Sets standard headers (`X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`, `Retry-After`).

---

## ADR-012: Refresh Token Rotation (RTR), State Invalidation & Idempotent Logout

- **Category:** Actually Encountered & Architectural Decision
- **Problem / Context:** Stateless JWT access tokens cannot be revoked if stolen, but forcing users to re-login frequently hurts UX. Logout endpoint returned `200 OK` even when passed an already-deleted or tampered refresh token.
- **Selected Solution:** Dual-token architecture (15m stateless JWT + 7d stateful Redis refresh token) with Refresh Token Rotation (RTR) on `/auth/refresh`. Kept `Logout` strictly idempotent returning `200 OK` to ensure resilient client retry semantics and prevent token probing attacks.

---

## ADR-013: Table-Driven Testing, Interface Mocking & In-Memory HTTP Dispatching

- **Category:** Architectural Decision
- **Problem / Context:** Need automated test coverage for domain services and HTTP middleware without creating slow, brittle dependencies on running PostgreSQL/Redis instances during unit testing.
- **Root Cause / Why It Matters:**
  - Tests that require live databases are slow, prone to data pollution, and cannot run in isolated PR review environments easily.
  - Writing separate test functions for every edge case leads to code duplication.
- **How We Identified It:** Go standard testing idioms and CI/CD fast feedback requirements.
- **Alternatives Considered:**
  1. Spinning up Docker containers for all unit tests (too slow for rapid TDD).
  2. Manual mock structs without libraries.
  3. `testify/mock` with table-driven tests and `net/http/httptest` for handlers/middlewares.
- **Selected Solution:**
  - Implemented Table-Driven Tests with `t.Run(tc.name, ...)` for all scenarios (success, edge cases, failures).
  - Used `testify/mock` to mock `UserRepository` and `AuthService` interfaces with exact argument expectations (`mock.MatchedBy`).
  - Used `net/http/httptest.NewRecorder()` and `router.ServeHTTP()` for in-memory HTTP middleware verification.
- **Why We Selected It:** Tests execute in milliseconds ($<10\text{ms}$), require zero external infrastructure, provide 100% deterministic assertion of error handling branches, and decouple testing from network layers.
- **Verification / Testing:** Executed `go test -v ./...` verifying that all service and middleware scenarios pass in $<0.75$ seconds.

---

## ADR-014: Integration Testing with Live PostgreSQL, Build Tags & Table Truncate Isolation

- **Category:** Architectural Decision
- **Problem / Context:** Unit tests verify isolated Go logic, but cannot verify SQL syntax errors, database-level schema constraints (foreign keys, unique indexes), or driver deserialization (`UUID`, `TIMESTAMPTZ`).
- **Root Cause / Why It Matters:**
  - Mocking the database can hide bugs: invalid SQL column names, failing foreign key references, or unhandled PostgreSQL error codes.
  - Running database tests during routine `go test ./...` in development or lightweight CI environments causes failures if a live database container is not running.
- **Alternatives Considered:**
  1. Transaction Rollback (`tx.Rollback()` per test): Fast, but does not test real committed data or repository functions that internally use connection pools.
  2. Mocking SQL driver (`sqlmock`): Still mocks SQL and does not test the real PostgreSQL engine or Postgres-specific extensions.
  3. Real PostgreSQL container with Build Tags (`//go:build integration`) and `TRUNCATE TABLE ... CASCADE`: Provides 100% realistic database verification while keeping unit tests fast.
- **Selected Solution:**
  - Placed `//go:build integration` on all database integration test files.
  - Used a shared `setupTestDB(t)` helper connecting to Dockerized PostgreSQL on port `5431`.
  - Implemented cleanup teardown using `TRUNCATE TABLE tasks, users CASCADE;` inside `defer teardown()`.
  - Created end-to-end repository tests verifying:
    1. Schema generation of UUIDs and timestamps upon `INSERT`.
    2. PostgreSQL error code `23505` correctly mapped to `ErrDuplicateEmail`.
    3. PostgreSQL foreign key constraint violation when inserting orphaned tasks.
    4. Object-level authorization (IDOR) verification in SQL (`WHERE id = $1 AND user_id = $2`) preventing cross-user reads, updates, and deletes.
    5. Pagination and status filtering.
- **Why We Selected It:** Guarantees that our actual SQL queries, constraints, and connection pooling work seamlessly with real PostgreSQL, while `-tags=integration` ensures standard unit tests remain instantaneous.
- **Verification / Testing:** Ran `go test -tags=integration -v ./internal/repository/...` executing 7 comprehensive test suites in 0.528s with zero data leakage between tests.

---

## ADR-015: Multi-Stage Docker Build, Alpine Stripping & Docker Compose Orchestration

- **Category:** Architectural Decision & Deliberately Simulated
- **Problem / Context:** Production deployment requires a secure, minimal container image containing only runtime dependencies, along with unified local orchestration where PostgreSQL, Redis, database migrations, and the Go API run in an isolated Docker network.
- **Root Cause / Why It Matters:**
  - A standard Go build image (`golang:1.26-alpine`) contains compilers, package managers, and caches weighing $\sim 1\text{ GB}$, increasing attack surface and CI/CD push/pull latency.
  - Running containers as `root` creates high vulnerability risks in case of remote code execution (container escape).
  - Starting the API before PostgreSQL and Redis finish initializing results in startup crash-loops.
- **Alternatives Considered:**
  1. Single-stage container image: Simple, but huge image size ($>800\text{MB}$) and leaves development tools in production.
  2. `scratch` base image: Extremely small, but lacks CA certificates (breaks external HTTPS requests) and has no shell for health check diagnostics.
  3. Two-stage Alpine build (`golang:1.26-alpine` builder $\rightarrow$ `alpine:3.20` runner): Minimal footprint ($\sim 75\text{MB}$ total disk usage with certificates and non-root user).
- **Selected Solution:**
  - **Stage 1 (Builder):** Built statically linked binary using `CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w"`.
  - **Stage 2 (Runner):** Alpine 3.20 base image, installed `ca-certificates` and `tzdata`, created unprivileged non-root user (`appuser:10001`), copied only the binary, and added a native `HEALTHCHECK`.
  - **Docker Compose:** Added `api` service with `depends_on` conditions (`service_healthy` for postgres/redis and `service_completed_successfully` for migrations).
- **Why We Selected It:** Slashes image size by $>90\%$, guarantees zero dynamic C library runtime dependencies, secures runtime permissions, and ensures zero startup race conditions between database migrations and API booting.
- **Verification / Testing:** Built `taskflow-api:latest` successfully via `docker build -t taskflow-api:latest .` resulting in a compact 75.5MB image.

---

## ADR-016: GitHub Actions Automated CI/CD Pipeline & Pull Request Gates

- **Category:** Architectural Decision
- **Problem / Context:** Relying on developers to run unit tests and Docker builds manually on local machines before merging to `main` is error-prone and leads to broken deployments.
- **Root Cause / Why It Matters:**
  - Code that passes locally might fail on clean machines or in containers due to uncommitted files, differing local OS libraries, or cache pollution.
  - Pull requests need automated regression verification before human code reviews.
- **Alternatives Considered:**
  1. Manual pre-commit verification (brittle, easily skipped).
  2. Local git pre-push hooks (runs only on developer's machine, does not run on PRs).
  3. GitHub Actions cloud runner pipeline triggered on `push` and `pull_request` targeting `main`.
- **Selected Solution:**
  - Configured `.github/workflows/ci.yml`.
  - Step 1: `actions/setup-go@v5` caching dependencies and running `go vet` static analysis.
  - Step 2: Running service and middleware unit tests.
  - Step 3: Setting up Docker Buildx and executing a test build of the multi-stage Docker container.
- **Why We Selected It:** Zero server setup, integrates natively with GitHub Pull Request UI, enforces that no code reaches `main` without passing all tests, and acts as the gatekeeper for CD deployments.
- **Verification / Testing:** Pushed feature branch `feature-Redis`, triggered GitHub Actions in the cloud, observed both test and docker build jobs pass with green badges, and successfully executed a clean PR merge into `main`.

---

## ADR-017: AWS EC2 Cloud Deployment, Cross-Compilation Artifacts & Teardown Lifecycle

- **Category:** Actually Encountered & Architectural Decision
- **Problem / Context:** Deploying TaskFlow to AWS EC2 (`t3.micro`) exposed severe build slowdowns when compiling dependencies inside Docker on a single-core, 1GB RAM burstable VM (swap thrashing and CPU credit throttling).
- **Root Cause / Why It Matters:**
  - `t3.micro` instances have only 1 vCPU and 1 GB RAM. Building complex Go codebases inside Docker triggers memory paging to EBS swap files and exhausts burst CPU credits.
  - Compiling directly on production servers violates the build/release/run separation principle (12-Factor App, Factor V).
- **Alternatives Considered:**
  1. Compiling on the server inside Docker: Too slow (8–10 minutes) and risks OOM termination on micro instances.
  2. Upgrading to high-spec EC2 instance (`t3.large`): Incurs substantial cloud costs.
  3. Go Cross-Compilation on developer workstation (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`) + SCP artifact delivery + minimal Alpine runner container: Builds in 3 seconds, deploys in 2 seconds.
- **Selected Solution:**
  - Cross-compiled static binary on host using `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w"`.
  - Transferred binary via SSH `scp` to EC2 instance.
  - Used minimal Alpine runner `Dockerfile` to package and run the pre-built binary.
  - Orchestrated full stack (Postgres + Redis + API + Migrations) using Docker Compose with internal DNS resolution.
  - Opened Security Group ingress ports `22` (SSH) and `8080` (HTTP).
  - Decommissioned instance via `aws ec2 terminate-instances` to guarantee $0 lingering costs.
- **Why We Selected It:** Eliminates build bottlenecks on low-spec cloud VMs, leverages Go's zero-dependency static compilation, and proves cloud orchestration end-to-end.
- **Verification / Testing:** Hit live endpoint `http://16.178.30.160:8080/health` from external internet returning HTTP 200 OK, registered a live user with HTTP 201 Created, and verified clean instance termination.

---

## ADR-018: Full-Stack Test Automation, Miniredis Simulation & Codebase Sanitization

- **Category:** Architectural Decision
- **Problem / Context:** While data repositories had live PostgreSQL integration tests and the authentication service had unit tests, `TaskService`, `RateLimiter` middleware, and HTTP handlers lacked automated unit test coverage. Unused placeholder files (`logger_middleware.go`) and planning phase comments also lingered in the codebase.
- **Root Cause / Why It Matters:**
  - Missing tests on business and HTTP layers risk regressions when refactoring task business rules, pagination limits, or input validation.
  - Testing Redis-backed rate limiting in CI without a live Redis server requires either brittle mocking of Redis internals or an accurate in-memory implementation.
  - Leftover placeholder files and comments signal unfinished or prototype-level code quality.
- **Alternatives Considered:**
  1. Spinning up Dockerized Redis in CI for middleware tests (adds 20-30s CI startup overhead).
  2. Manual mock structs for Redis commands (brittle and complex to maintain for `INCR`/`EXPIRE`/`TTL`).
  3. `alicebob/miniredis/v2` in-memory engine combined with `testify/mock` and `httptest.NewRecorder`.
- **Selected Solution:**
  - Removed empty `internal/middleware/logger_middleware.go` and sanitized legacy phase comments across `health_handler.go` and `postgres.go`.
  - Added unit test suites for `TaskService` (`internal/service/task_service_test.go`) covering `CreateTask`, `GetTask`, `ListTasks`, `UpdateTaskStatus`, and `DeleteTask` with `MockTaskRepository`.
  - Added unit test suites for `RateLimiter` (`internal/middleware/rate_limit_middleware_test.go`) utilizing `alicebob/miniredis/v2` to verify quota enforcement, HTTP 429 status, RFC rate limit headers, and fail-open behavior.
  - Added HTTP handler tests (`internal/handler/auth_handler_test.go`, `task_handler_test.go`, `health_handler_test.go`) with `httptest.NewRecorder` verifying status codes, payload binding, and route guards.
  - Updated GitHub Actions workflow (`.github/workflows/ci.yml`) to run `./internal/handler/...` tests on every pull request and push to `main`.
- **Why We Selected It:** Delivers complete test coverage across service, middleware, and handler layers in $<1.5$ seconds with zero external runtime dependencies.
- **Verification / Testing:** Executed `go test -v ./internal/service/... ./internal/middleware/... ./internal/handler/...` passing all 24 unit test cases cleanly.

---

## ADR-019: Prometheus Metrics Instrumentation, High-Cardinality Defense & Grafana Provisioning

- **Category:** Architectural Decision
- **Problem / Context:** Raw text application logs are insufficient for monitoring real-time system health, p95/p99 latency distributions, and throughput at scale without overwhelming storage and query performance.
- **Root Cause / Why It Matters:**
  - High-traffic microservices generate gigabytes of log output, making aggregate rate calculation slow and costly.
  - Recording metric labels with dynamic URL parameters (e.g., `/api/v1/tasks/123e4567...`) creates a "cardinality explosion" that can exhaust Prometheus server memory and degrade TSDB query speeds.
  - Requiring manual UI setup for data sources in Grafana leads to configuration drift across environments.
- **Alternatives Considered:**
  1. Relying strictly on structured JSON logging.
  2. Push-based APM agent (e.g., Datadog/NewRelic) requiring proprietary vendor libraries and licensing costs.
  3. Pull-based CNCF standard: Prometheus client library (`client_golang`) + Grafana datasource provisioning.
- **Selected Solution:**
  - Implemented `PrometheusMetrics` middleware in `internal/middleware/metrics_middleware.go` tracking `http_requests_total` (Counter), `http_request_duration_seconds` (Histogram across 11 buckets), and `http_requests_in_flight` (Gauge).
  - Used Gin's `c.FullPath()` to record parameterized route patterns (`/api/v1/tasks/:id`) instead of raw request URLs, preventing cardinality explosion.
  - Exposed standard pull endpoint `GET /metrics` via `promhttp.Handler()` including Go runtime stats (heap allocations, goroutines, GC cycles).
  - Automated Grafana provisioning via `grafana/provisioning/datasources/datasource.yml` connecting to Prometheus (`http://prometheus:9090`) out of the box.
- **Why We Selected It:** Provides sub-millisecond in-memory metrics recording, standards-compliant PromQL querying, zero vendor lock-in, and automated dashboard visualization.
- **Verification / Testing:** Verified `/metrics` endpoint exports valid Prometheus text format; confirmed scrape target is UP in Prometheus dashboard; imported Go Runtime Dashboard (`14061`) in Grafana showing real-time traffic, goroutines, and latency.

---

## ADR-020: Kubernetes Declarative Orchestration, Self-Healing ReplicaSets & Zero-Downtime Health Probes

- **Category:** Architectural Decision & Deliberately Simulated
- **Problem / Context:** Docker Compose is constrained to single-node hosting. Production systems require multi-node cluster management, automated self-healing against process crashes, zero-downtime rolling updates, and elastic horizontal scaling.
- **Root Cause / Why It Matters:**
  - A single-node container failure takes down the service until manual intervention occurs.
  - Replacing a running container in Docker Compose produces brief downtime (502/503 errors).
  - Traffic spikes require manual configuration changes rather than declarative horizontal pod scaling.
- **Alternatives Considered:**
  1. Docker Swarm: Simpler, but lacks broad cloud-native ecosystem adoption and advanced autoscaling capabilities.
  2. AWS ECS: AWS-specific, creating cloud vendor lock-in.
  3. Kubernetes (K8s): CNCF industry standard with declarative state reconciliation, self-healing, and portable across all cloud providers.
- **Selected Solution:**
  - Authored Kubernetes manifests in `k8s/`:
    - `k8s/deployment.yaml`: Replicated Pod management (`replicas: 2`) with explicit CPU/memory requests (`50m/64Mi`) and limits (`200m/128Mi`).
    - `k8s/service.yaml`: `NodePort` service abstraction decoupling internal routing from dynamic pod IP changes.
    - `k8s/postgres.yaml` & `k8s/redis.yaml`: In-cluster PostgreSQL and Redis deployments + `ClusterIP` services for localized DNS resolution.
  - Configured `readinessProbe` and `livenessProbe` hitting `/health` on port 8080 to guarantee traffic only routes to fully initialized containers and deadlocked instances are restarted automatically.
- **Why We Selected It:** Guarantees self-healing within seconds, enables zero-downtime rolling deployments, and provides seamless horizontal scaling via `kubectl scale`.
- **Verification / Testing:**
  1. Deployed full stack to local Minikube cluster (`kubectl apply -f k8s/`).
  2. Intentionally killed a running pod (`kubectl delete pod ...`); observed Kubernetes autonomously detect drift and spawn an identical replacement in $<4$ seconds.
  3. Scaled from 2 to 5 replicas in 2 seconds (`kubectl scale deployment taskflow-api --replicas=5`) and back down cleanly.
  4. Verified connectivity through `kubectl port-forward svc/taskflow-api 8080:8080` handling active requests.


---

## ADR-021: Hashed Refresh Tokens, Token Families, Atomic Lua Rotation & Strict HS256 JWT Validation

- **Category:** Architectural Decision
- **Problem / Context:** The initial refresh-token implementation stored raw tokens in Redis (`refreshtoken:<raw> -> userID`), performed non-atomic `GET` + `DEL` + `SET` rotation (creating a TOCTOU concurrency race), deleted used tokens immediately (preventing replay detection), and mapped all Redis errors to HTTP `401`.
- **Selected Solution:**
  - Introduced `AuthSessionRepository` (`internal/repository/auth_session_repository.go`) encapsulating Redis Hash schemas (`auth:session:<sessionID>` and `auth:rt:<sha256>`) and atomic Lua scripts for session creation, rotation, and revocation.
  - Hashed opaque 256-bit `crypto/rand` refresh tokens with SHA-256 before storage/lookup.
  - Retained consumed refresh tokens (`status = "used"`) until the absolute session expiration (`JWT_SESSION_TTL`, default `720h`) with a per-session rotation cap (`DefaultMaxSessionRotations = 1000`) to bound Redis memory.
  - Enforced strict single-use rotation: replaying a consumed token atomically revokes only the compromised token family while keeping other user sessions active; clients must serialize refresh requests.
  - Retained stateless HS256 JWT access-token validation (`JWT_ACCESS_TOKEN_TTL`, default `15m`) with `session_id` embedded, strict `HS256` algorithm enforcement, and explicit `503 Service Unavailable` mapping for Redis/PostgreSQL outages.
- **Trade-offs:**
  - Stateless access tokens remain valid until their 15-minute `exp` after logout or session revocation in exchange for zero Redis latency and availability coupling on protected API routes.
  - Strict reuse detection means unserialized concurrent client refreshes or retries after dropped responses will revoke the session family.

---

## ADR-022: Asynchronous Messaging with RabbitMQ Topic Exchange, TTL+DLX Backoff & Dead-Letter Queues

- **Category:** Architectural Decision
- **Problem / Context:** Synchronous HTTP handlers should not block on side-effects (welcome emails, notifications, audit log persistence), and naive `Nack(requeue=true)` error handling creates infinite hot-loop retries on transient failures or poison-pill JSON payloads.
- **Alternatives Considered:**
  1. In-process Go channels / goroutines (lost on container restart or crash; no backpressure or persistence).
  2. Apache Kafka (strong for high-throughput event streaming, but heavier broker/partition setup for task-queue semantics and lacks a built-in management UI).
  3. RabbitMQ (`amqp091-go`) with a durable topic exchange, per-attempt TTL+DLX delay queues, and Dead-Letter Queues (DLQ).
- **Selected Solution:**
  - Declared durable topic exchange `taskflow.events` (`internal/queue/rabbitmq.go`) routing `task.#` (`task.created`, `task.status_updated`, `task.deleted`, `task.overdue`) to `task_events` and `user.#` (`user.registered`) to `user_events`.
  - Configured `QoS(1)` fair dispatch and manual `Ack`/`Nack` in `cmd/worker/main.go`.
  - Built non-blocking exponential backoff via TTL+DLX delay queues (`<queue>.retry.1` = 5s, `.retry.2` = 15s, `.retry.3` = 30s) returning expired messages to the main queue.
  - Routed malformed payloads (`errMalformedPayload`) and messages exceeding `RABBITMQ_MAX_RETRIES` (default `3`) via `<queue>.dlx` into `<queue>.dlq`.
- **Trade-offs:**
  - Introduces broker operational dependency and eventual consistency for downstream side-effects, offset by durable queues, bounded retries, and DLQ isolation.
- **Verification / Testing:** Unit-tested `ProcessDelivery` (`Ack`, delay-queue retry header progression `x-retry-count`, malformed payload DLQ routing, and exhausted retry DLQ routing) in `internal/queue/events_test.go`.

---

## ADR-023: Transactional Outbox Pattern & Concurrent Relay (`FOR UPDATE SKIP LOCKED`)

- **Category:** Architectural Decision
- **Problem / Context:** Writing to PostgreSQL and publishing to RabbitMQ in two separate steps creates the **dual-write problem**: if the API crashes or RabbitMQ drops right after `COMMIT`, the domain row exists in PostgreSQL with no corresponding queue event.
- **Alternatives Considered:**
  1. Direct best-effort publishing after DB commit (risks silent event loss during broker outages).
  2. Distributed Two-Phase Commit / 2PC (unsupported between PostgreSQL and AMQP, adds high latency and coordinator complexity).
  3. Transactional Outbox (`outbox_events` table + `FOR UPDATE SKIP LOCKED` background relay).
- **Selected Solution:**
  - Added migration `000004_create_outbox_events_table` (`event_id`, `aggregate_type`, `aggregate_id`, `event_type`, `payload`, `status`, `retry_count`, `next_attempt_at`, `claimed_at`, `published_at`).
  - Implemented context-scoped `PostgresTransactor.WithinTx` and `DBExecutor` in `internal/repository/tx.go` so `TaskRepository`, `UserRepository`, and `OutboxRepository.Enqueue` commit atomically inside one PostgreSQL transaction.
  - Implemented `outbox.Relay` (`internal/outbox/relay.go`) running in `cmd/api/main.go`, claiming batches via `UPDATE ... WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED)` (`status = 'processing'`) before publishing to RabbitMQ, reclaiming stale claims (`claimed_at < NOW() - 30s`), and backing off exponentially on relay failures.
- **Why We Selected It:** Eliminates dual-write inconsistency without holding database row locks across RabbitMQ network calls and scales safely across multiple API instances.
- **Verification / Testing:** Verified atomic outbox enqueueing and relay retry/publish state transitions in `internal/service/task_service_test.go` and `internal/outbox/relay_test.go`.

---

## ADR-024: Idempotent PostgreSQL Audit Trail & Decoupled Worker Persistence

- **Category:** Architectural Decision
- **Problem / Context:** Because the Transactional Outbox + RabbitMQ provide **at-least-once delivery**, duplicate event deliveries can occur after relay or worker restarts. Additionally, task audit logs must survive task deletion.
- **Selected Solution:**
  - Added migration `000003_create_task_audit_logs_table` with `event_id UUID NOT NULL UNIQUE` and intentionally omitted a foreign key from `task_id` to `tasks(id)` so `task.deleted` events and deleted-task histories remain intact.
  - Implemented `PostgresAuditRepository.RecordTaskEvent` (`internal/repository/audit_repository.go`) using `INSERT ... ON CONFLICT (event_id) DO NOTHING` for idempotent writes.
  - Exposed user-scoped read endpoints `GET /api/v1/audit` and `GET /api/v1/tasks/:id/audit` (`internal/handler/audit_handler.go`) enforcing `WHERE user_id = $2` IDOR protection.
- **Verification / Testing:** Added handler unit tests (`internal/handler/audit_handler_test.go`) and integration tests (`internal/repository/audit_repository_test.go`) verifying duplicate `event_id` deduplication and IDOR isolation.

---

## ADR-025: HTTP Request Idempotency (`Idempotency-Key`) & Optimistic Locking (`version` CAS)

- **Category:** Architectural Decision
- **Problem / Context:** Network retries on `POST /api/v1/tasks` can create duplicate tasks, while concurrent `PATCH /api/v1/tasks/:id/status` requests risk silent lost updates.
- **Selected Solution:**
  - **HTTP Idempotency (`internal/middleware/idempotency_middleware.go`):** Wired onto `POST /api/v1/tasks`. Uses Redis `SETNX` (`idempotency:<userID>:<method>:<path>:<key>`) with a 30s `IN_PROGRESS` lock (`409 Conflict` on concurrent duplicates), caches `< 500` responses for 24h, replays cached responses with `X-Idempotent-Replayed: true`, deletes the lock on `>= 500` errors, and fails open if Redis is unavailable.
  - **Optimistic Locking (`migrations/000005_enhance_tasks_domain`):** Added `version INT NOT NULL DEFAULT 1` to `tasks`. `PATCH /api/v1/tasks/:id/status` accepts optional `version`, enforces `WHERE id = $2 AND user_id = $3 AND version = $4`, increments `version = version + 1`, and maps `repository.ErrVersionConflict` to `HTTP 409 Conflict`.
- **Verification / Testing:** Tested `IdempotencyMiddleware` replay and pass-through behavior via `miniredis` (`internal/middleware/idempotency_middleware_test.go`) and `409 Conflict` mapping in `internal/handler/task_handler_test.go` and `internal/service/task_service_test.go`.

---

## ADR-026: Structured Logging (`log/slog`), Correlation IDs, Worker Metrics & Grafana Dashboards

- **Category:** Architectural Decision
- **Problem / Context:** Unstructured `log.Printf` messages cannot be correlated across HTTP API requests, outbox relay polls, and async worker consumers, and `cmd/worker` previously lacked Prometheus instrumentation and pre-built Grafana dashboards.
- **Selected Solution:**
  - Added `infra.NewLogger` (`internal/infra/logger.go`) configuring Go `log/slog` (`JSONHandler` in production) and context-carried `request_id`.
  - Added `RequestIDAndLogger` middleware (`internal/middleware/request_id_middleware.go`) setting/propagating `X-Request-ID` into `TaskEvent` and `UserEvent` payloads (`request_id`) for end-to-end log correlation.
  - Added worker Prometheus metrics (`internal/queue/metrics.go`: `taskflow_worker_events_processed_total`, `taskflow_worker_event_duration_seconds`, `taskflow_outbox_events_relayed_total`) served on `WORKER_METRICS_PORT` (`8081`) alongside `/health`, scraped by `prometheus.yml`.
  - Provisioned `grafana/provisioning/dashboards/dashboard.yml` and `taskflow-overview.json` so Grafana renders API, outbox, and worker panels automatically on boot.
- **Verification / Testing:** Verified `X-Request-ID` generation and propagation in `internal/middleware/request_id_middleware_test.go`.

---

## ADR-027: Overdue Task Sweeper, `k6` Load Testing, Chaos Playbook & K8s Autoscaling (`HPA` + `KEDA`)

- **Category:** Architectural Decision
- **Problem / Context:** Production task backends need scheduled background sweeps without duplicate notifications across worker replicas, reproducible load benchmarks, failure-mode drills, and separate autoscaling triggers for API vs. queue workers.
- **Selected Solution:**
  - Added `due_at` and `reminder_sent_at` (`idx_tasks_overdue` partial index) in migration `000005`, search/overdue filters (`?q=...&overdue=true`) on `GET /api/v1/tasks`, and `runOverdueSweeper` in `cmd/worker/main.go` calling `ClaimOverdueTasks` (`FOR UPDATE SKIP LOCKED`) to emit `task.overdue` events once per overdue task.
  - Added `loadtest/k6-taskflow.js` + `loadtest/README.md` benchmarking idempotent creates, cache-aside reads, and optimistic-locking conflict checks (`p(95) < 250ms`).
  - Documented failure-injection drills in `docs/chaos-and-sd-playbook.md` (RabbitMQ outage recovery, HTTP idempotency replay, version conflict, DLQ routing).
  - Externalized K8s env vars into `k8s/configmap.yaml` and `k8s/secret.yaml`, added `k8s/rabbitmq.yaml` and `k8s/worker-deployment.yaml`, added CPU-based `k8s/hpa.yaml` (`2 -> 8` API pods), and added queue-depth `k8s/keda-worker-scaledobject.yaml` (`1 -> 10` worker pods on `task_events` length).
