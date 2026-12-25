<div align="center">

# ⚡ TaskFlow

**A High-Performance, Distributed Task Management REST API in Go**

[![Go Version](https://img.shields.io/badge/Go-1.26-00ADD8?style=flat-square&logo=go)](https://golang.org)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-16-336791?style=flat-square&logo=postgresql)](https://www.postgresql.org)
[![Redis](https://img.shields.io/badge/Redis-7-DC382D?style=flat-square&logo=redis)](https://redis.io)
[![RabbitMQ](https://img.shields.io/badge/RabbitMQ-3.13-FF6600?style=flat-square&logo=rabbitmq)](https://www.rabbitmq.com)
[![Docker](https://img.shields.io/badge/Docker-Multi--Stage-2496ED?style=flat-square&logo=docker)](https://www.docker.com)
[![Kubernetes](https://img.shields.io/badge/Kubernetes-Orchestrated-326CE5?style=flat-square&logo=kubernetes)](https://kubernetes.io)
[![Prometheus](https://img.shields.io/badge/Prometheus-Monitoring-E6522C?style=flat-square&logo=prometheus)](https://prometheus.io)
[![Grafana](https://img.shields.io/badge/Grafana-Dashboards-F46800?style=flat-square&logo=grafana)](https://grafana.com)
[![CI Pipeline](https://img.shields.io/badge/CI-GitHub_Actions-2088FF?style=flat-square&logo=githubactions)](https://github.com)
[![Terraform](https://img.shields.io/badge/Terraform-IaC-7B42BC?style=flat-square&logo=terraform)](https://www.terraform.io)
[![AWS](https://img.shields.io/badge/AWS-ECS_Fargate-FF9900?style=flat-square&logo=amazonwebservices)](https://aws.amazon.com)

A production-style distributed task orchestration backend built with **Go**, **PostgreSQL**, **Redis**, and **RabbitMQ**, engineered according to **Clean Architecture** principles. Designed for high throughput, transactional outbox event reliability, HTTP idempotency, sub-millisecond read caching, distributed rate limiting, and zero-trust security.

</div>

---

## 🏛 System Architecture

TaskFlow enforces strict separation of concerns using **Layered Clean Architecture** and compile-time dependency injection.

```
                    ┌─────────────────────────┐
                    │    HTTP Client / Web    │
                    └───────────┬─────────────┘
                                │ (X-Request-ID, Idempotency-Key, Bearer JWT)
                                ▼
                    ┌─────────────────────────┐
                    │  Gin HTTP Routing Layer │
                    │ - RequestID + slog      │
                    │ - RateLimiter (Redis)   │
                    │ - AuthMiddleware (JWT)  │
                    │ - Idempotency (SETNX)   │
                    └───────────┬─────────────┘
                                │
                                ▼
                    ┌─────────────────────────┐
                    │ Business Logic Service  │
                    │ (AuthService, TaskSvc)  │
                    └──┬────────┬─────────┬───┘
                       │        │         │
          ┌────────────┘        │         └────────────┐
          ▼                     ▼                      ▼
┌───────────────────┐ ┌──────────────────┐  ┌─────────────────────────┐
│   PostgreSQL 16   │ │     Redis 7      │  │   Outbox Relay (API)    │
│ - tasks/users     │ │ - Cache-Aside    │  │ - FOR UPDATE SKIP LOCKED│
│ - outbox_events   │ │ - Lua Auth RTR   │  └───────────┬─────────────┘
│ - task_audit_logs │ │ - Rate Limiting  │              │
└─────────▲─────────┘ │ - Idempotency    │              ▼
          │           └──────────────────┘  ┌─────────────────────────┐
          │                                 │  RabbitMQ 3.13 (AMQP)   │
          │                                 │ - Topic: taskflow.events│
          │                                 │ - Delay Queues (.retry) │
          │                                 │ - DLQ (.dlq)            │
          │                                 └───────────┬─────────────┘
          │                                             │
          │         ┌─────────────────────────┐         │
          └─────────┤   TaskFlow Worker       │◄────────┘
                    │ - Idempotent Audit Logs │
                    │ - Welcome Email & Alerts│
                    │ - Overdue Task Sweeper  │
                    │ - Metrics (:8081)       │
                    └─────────────────────────┘
```

---

## 🌟 Key Engineering Highlights

### 1. Advanced Redis Distributed Caching (Cache-Aside)
- **Sub-Millisecond Latency:** Read requests query Redis first (`task:<id>`), falling back to PostgreSQL on cache miss with an automatic 10-minute TTL.
- **Write-Invalidation:** Updates and deletions trigger atomic `DEL` commands rather than overwriting cache, eliminating concurrent race conditions.
- **Fail-Open Resilience:** If Redis experiences downtime, the service logs a warning and queries PostgreSQL directly without dropping requests.

### 2. Distributed Fixed-Window Rate Limiting
- **Atomic Concurrency:** Implemented as a Gin middleware leveraging Redis atomic `INCR` and `EXPIRE` operations.
- **RFC Standard Compliance:** Emits standard headers (`X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`, `Retry-After`).
- **Throttling Rules:** Configured for 5 req/min on `/auth` routes and 10 req/min on `/tasks` routes, returning `HTTP 429 Too Many Requests`.

### 3. Dual-Token Authentication & Refresh Token Rotation (RTR)
- **Stateless Access Tokens:** 15-minute expiration HMAC-SHA256 (HS256) JWTs (`JWT_ACCESS_TOKEN_TTL`) carrying `user_id`, `session_id`, `email`, and `role` claims in `Authorization: Bearer <token>`.
- **Hashed Refresh Tokens & Token Families:** 7-day (`JWT_REFRESH_TOKEN_TTL`) cryptographic tokens hashed with SHA-256 before storage in Redis (`auth:rt:<sha256>` + `auth:session:<sessionID>`) with a 30-day (`JWT_SESSION_TTL`) absolute session lifetime.
- **Atomic Rotation & Replay Detection (RTR):** Redis Lua scripts atomically validate and rotate single-use refresh tokens within their session family. Replay of an already-used refresh token immediately revokes that session family while leaving independent sessions untouched.
- **Idempotent Logout:** Atomically revokes the associated session family in Redis and safely returns `200 OK` on repeated requests.

### 4. Object-Level Authorization (IDOR Defense)
- Enforces strict ownership at the SQL query boundary (`WHERE id = $1 AND user_id = $2`).
- Cross-user access attempts return `404 Not Found` rather than `403 Forbidden`, preventing resource ID enumeration attacks.
- Role-Based Access Control (`RequireRoles("admin")`) protects internal management routes.

### 5. Multi-Stage Containerization & CI/CD
- **Alpine Multi-Stage Build:** Statically compiles Go with `CGO_ENABLED=0` and strips debug symbols via `-ldflags="-s -w"`, reducing container image size from ~1 GB down to **75 MB**.
- **Defense in Depth:** Container executes under an unprivileged non-root user (`appuser:10001`).
- **Automated CI:** GitHub Actions workflow executes `go vet`, table-driven unit tests, and Docker container verification on every Pull Request.

### 6. Full-Stack Observability (`slog`, Prometheus & Grafana)
- **Structured Correlation Logging:** Standard `log/slog` JSON logs carrying `X-Request-ID` across HTTP API handlers, Outbox Relay polls, RabbitMQ event payloads, and async Worker consumers.
- **Golden Signals & Worker Instrumentation:** Custom Gin middleware (`http_requests_total`, `http_request_duration_seconds`, `http_requests_in_flight`) plus worker metrics on `:8081` (`taskflow_worker_events_processed_total`, `taskflow_worker_event_duration_seconds`, `taskflow_outbox_events_relayed_total`).
- **Cardinality Explosion Defense:** Leverages `c.FullPath()` to record parameterized routes (`/api/v1/tasks/:id`) instead of raw UUIDs, preventing time-series memory bloat.
- **Zero-Config Visualization:** Automated Grafana provisioning on port `3000` with pre-wired Prometheus data source on port `9090` and auto-loaded `TaskFlow Production Overview` dashboard.

### 7. Cloud-Native Kubernetes Orchestration (`k8s/`)
- **Self-Healing & Autoscaling:** Replicated API Pods (`k8s/hpa.yaml` scaling `2 -> 8` on CPU) and Worker Pods (`k8s/keda-worker-scaledobject.yaml` scaling `1 -> 10` on RabbitMQ `task_events` depth).
- **Zero-Downtime Rolling Updates:** Dual probes (`readinessProbe` & `livenessProbe`) testing `/health` on both API (`:8080`) and Worker (`:8081`).
- **Externalized Config & Service Discovery:** `ConfigMap`, `Secret`, `ClusterIP`, and `NodePort` abstraction layers across PostgreSQL, Redis, RabbitMQ, API, and Worker.
- **Noisy Neighbor Defense:** Explicit CPU and memory resource requests and limits on every workload.

### 8. Transactional Outbox & RabbitMQ Event Pipeline
- **Dual-Write Elimination:** Domain writes (`tasks`, `users`) and `outbox_events` rows commit atomically inside a single PostgreSQL transaction (`PostgresTransactor.WithinTx`).
- **Concurrent Relay:** Background `outbox.Relay` polls pending rows with `FOR UPDATE SKIP LOCKED`, claims batches without holding DB locks over AMQP I/O, and recovers stale claims automatically.
- **Topic Exchange, Delay Queues & DLQ:** `taskflow.events` routes `task.#` (`task_events`) and `user.#` (`user_events`); transient failures back off through TTL+DLX delay queues (`5s -> 15s -> 30s`) before routing to `.dlq`.
- **Idempotent Audit Trail & Overdue Sweeper:** Worker persists immutable `task_audit_logs` via `ON CONFLICT (event_id) DO NOTHING` and runs a `SKIP LOCKED` overdue task reminder sweep (`due_at`).

### 9. HTTP Idempotency & Optimistic Concurrency Control
- **HTTP Retry Safety (`Idempotency-Key`):** Redis `SETNX` middleware on `POST /api/v1/tasks` prevents duplicate task creation on client retries, returning `X-Idempotent-Replayed: true` (or `409 Conflict` if in-flight).
- **Optimistic Locking (`version` CAS):** `PATCH /api/v1/tasks/:id/status` supports optional `version` checks, returning `409 Conflict` on concurrent stale updates.

### 10. Infrastructure as Code (Terraform on AWS)
- **Full Managed AWS Stack (`terraform/`):** Declaratively provisions an internet-facing **ALB**, **ECS Fargate (ARM64 Graviton)** cluster (`api`, least-privilege `worker`, and one-shot `migrate` task), **RDS PostgreSQL 16** (TLS), **ElastiCache Redis 7**, **Amazon MQ for RabbitMQ 3.13** (`amqps://`), **ECR**, **Secrets Manager**, **CloudWatch Logs**, and 5 chained least-privilege Security Groups.
- **Two-Phase Safe Rollout:** Starts ECS services with `app_desired_count = 0` until the Docker image is pushed and migrations run, then scales to `1` without recreating stateful data services.

---

## 📁 Project Structure

```text
.
├── cmd/
│   ├── api/                    # API entry point, outbox relay, timeouts & graceful shutdown
│   └── worker/                 # Async RabbitMQ consumer, overdue sweeper & :8081 metrics server
├── grafana/                    # Automated Grafana datasource & dashboard provisioning
├── internal/
│   ├── config/                 # 12-Factor App environment configuration & startup validation
│   ├── handler/                # HTTP transport handlers (auth, tasks, audit, health)
│   ├── infra/                  # Infrastructure drivers (pgxpool, go-redis, slog logger)
│   ├── middleware/             # Gin middlewares (RequestID, Auth, RateLimiter, Idempotency, Metrics)
│   ├── model/                  # Domain entities (User, Task, OutboxEvent, TaskAuditLog)
│   ├── outbox/                 # Transactional outbox background relay worker
│   ├── queue/                  # RabbitMQ topic exchange, TTL+DLX delay queues, DLQ & metrics
│   ├── repository/             # Data access interfaces, SQL tx manager & Postgres/Redis impls
│   └── service/                # Business logic, cache-aside management, RTR & atomic outbox writes
├── k8s/                        # Kubernetes manifests (Deployments, HPA, KEDA, ConfigMap, Secrets)
├── loadtest/                   # k6 load-testing script & benchmark instructions
├── migrations/                 # Idempotent versioned SQL migration scripts
├── terraform/                  # Infrastructure as Code (AWS ECS Fargate, ALB, RDS, Redis, Amazon MQ)
├── .github/workflows/          # GitHub Actions CI pipeline
├── docker-compose.yml          # Local multi-service orchestration (Postgres, Redis, RabbitMQ, API, Worker)
├── dockerfile                  # Production multi-stage Alpine build (API + Worker binaries)
├── prometheus.yml              # Prometheus scrape configuration (API + Worker)
└── docs/                       # Architecture Decision Records (ADRs) & Chaos Engineering Playbook
```

---

## 🚀 Quick Start (Docker Compose)

### Prerequisites
- [Docker](https://docs.docker.com/get-docker/) & [Docker Compose](https://docs.docker.com/compose/)

### 1. Clone the Repository
```bash
git clone https://github.com/aryanbhardwaj00/taskflow.git
cd taskflow
```

### 2. Boot the Entire Stack
```bash
docker compose up -d --build
```
This single command:
1. Provisions **PostgreSQL 16** with persistent data volumes.
2. Provisions **Redis 7** with health check probes.
3. Provisions **RabbitMQ 3.13** (`5672` AMQP, `15672` Management UI: `guest` / `guest`).
4. Executes automated **SQL migrations** via `golang-migrate`.
5. Compiles and starts the **TaskFlow Go API** on `http://localhost:8080` and **TaskFlow Worker** on `http://localhost:8081`.
6. Starts **Prometheus** on `http://localhost:9090` (scraping API + Worker every 15s).
7. Starts **Grafana** on `http://localhost:3000` (auto-provisioned with Prometheus & `TaskFlow Production Overview` dashboard).

### 3. Verify Health & Observability
```bash
# Verify API liveliness
curl -i http://localhost:8080/health

# Verify Prometheus metrics export
curl -s http://localhost:8080/metrics | grep http_requests

# Open Grafana Dashboards
# http://localhost:3000 (User: admin / Pass: admin)
```

---

## ☸️ Kubernetes Deployment (Local Minikube)

TaskFlow is production-ready for deployment to Kubernetes:

```bash
# 1. Start local cluster
minikube start --driver=docker

# 2. Sync local Docker image
minikube image load taskflow-api:latest

# 3. Apply all manifests
kubectl apply -f k8s/

# 4. Verify self-healing pods & services
kubectl get pods -w
kubectl get svc

# 5. Port-forward to access the cluster
kubectl port-forward svc/taskflow-api 8080:8080
```

---

## ☁️ AWS Deployment with Terraform (`terraform/`)

In addition to local Docker Compose and Kubernetes, TaskFlow includes a complete **Terraform** blueprint reproducing a production-style AWS architecture in `ap-southeast-2`:

- **Compute & Entry:** Internet-facing **ALB** (`:80`) → **ECS Fargate (ARM64)** (`taskflow-tf-api`, `taskflow-tf-worker` without `JWT_SECRET`, and one-shot `taskflow-tf-migrate`).
- **Managed Data Layer:** **RDS PostgreSQL 16.11** (`sslmode=require`), **ElastiCache Redis 7.0**, and **Amazon MQ for RabbitMQ 3.13** (`amqps://:5671`).
- **Security & Operations:** 5 chained Security Groups (`alb → app → rds/redis/mq`), **ECR** (`scan_on_push`), **Secrets Manager** (`random_password` URL-safe secrets), **IAM Execution Role** (least privilege), and **CloudWatch Logs** (7-day retention).

### Quick Deploy & Teardown
```bash
cd terraform

# 1. Authenticate AWS CLI and export temporary session creds for Terraform v5
aws login
unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_CREDENTIAL_EXPIRATION
eval "$(aws configure export-credentials --format env)"

# 2. Initialize, preview, and create infrastructure (starts ECS desired_count=0)
terraform init
terraform plan
terraform apply

# 3. Build & push ARM64 Docker image to the new ECR repo
export ECR_URI=$(terraform output -raw ecr_repository_url)
aws ecr get-login-password --region ap-southeast-2 | \
  docker login --username AWS --password-stdin "${ECR_URI%/*}"
docker build --platform linux/arm64 -f ../dockerfile -t "${ECR_URI}:latest" ..
docker push "${ECR_URI}:latest"

# 4. Run one-shot SQL migrations inside the private VPC
aws ecs run-task \
  --cluster taskflow-tf-cluster \
  --task-definition taskflow-tf-migrate \
  --launch-type FARGATE \
  --network-configuration "awsvpcConfiguration={subnets=[$(terraform output -raw default_subnet_id)],securityGroups=[$(terraform output -raw app_security_group_id)],assignPublicIp=ENABLED}" \
  --region ap-southeast-2

# 5. Start API + Worker (updates ONLY desired_count: 0 -> 1)
terraform apply -var="app_desired_count=1"

# 6. Verify live deployment
curl -i "$(terraform output -raw alb_url)/health"

# 7. Destroy everything in one command when done ($0/hr ongoing cost)
terraform destroy
```

---

## 🧪 Testing Suite

TaskFlow incorporates a dual-layer testing strategy:

### 1. Run In-Memory Unit Tests & Mocks
Fast, deterministic tests executing in milliseconds without external dependencies:
```bash
go test -v ./internal/service/... ./internal/middleware/... ./internal/handler/... ./internal/queue/... ./internal/outbox/... ./internal/infra/...
```

### 2. Run Live PostgreSQL Integration Tests
Requires PostgreSQL running. Uses Go build tags and table truncate isolation:
```bash
go test -tags=integration -v ./internal/repository/...
```

### 3. Run k6 Load Tests & Chaos Drills
- Load tests: see [loadtest/README.md](loadtest/README.md) (`k6 run loadtest/k6-taskflow.js`)
- Failure-injection drills: see [Chaos & System Design Playbook](docs/chaos-and-sd-playbook.md)

---

## 📖 API Reference

### Authentication Endpoints
| Method | Endpoint | Auth | Description |
|---|---|---|---|
| `POST` | `/api/v1/auth/register` | Public | Register user (`email`, `password` $\ge 8$ chars) |
| `POST` | `/api/v1/auth/login` | Public | Authenticate and obtain dual tokens |
| `POST` | `/api/v1/auth/refresh` | Public | Exchange refresh token for a rotated token pair |
| `POST` | `/api/v1/auth/logout` | Public | Idempotently invalidate active session in Redis |
| `GET` | `/api/v1/auth/me` | Bearer | Retrieve authenticated user profile |

### Task Management & Audit Endpoints
| Method | Endpoint | Auth | Description |
|---|---|---|---|
| `POST` | `/api/v1/tasks` | Bearer | Create a new task (`title`, `status`, `priority`, optional `due_at`; supports `Idempotency-Key`) |
| `GET` | `/api/v1/tasks` | Bearer | List user tasks (`?status=todo&q=search&overdue=true&page=1&limit=10`) |
| `GET` | `/api/v1/tasks/:id` | Bearer | Get task by ID (Cached in Redis) |
| `PATCH` | `/api/v1/tasks/:id/status` | Bearer | Update task status (optional `version` CAS returning `409 Conflict`) & invalidate Redis cache |
| `DELETE` | `/api/v1/tasks/:id` | Bearer | Delete task & evict from Redis cache |
| `GET` | `/api/v1/audit` | Bearer | List user's async task audit history (`?page=1&limit=20`) |
| `GET` | `/api/v1/tasks/:id/audit` | Bearer | List async audit history for a task (including deleted tasks) |

### AI Task Assistant Endpoint
| Method | Endpoint | Auth | Description |
|---|---|---|---|
| `POST` | `/api/v1/ai/suggest-task` | Bearer | Generate a validated structured task suggestion via local Ollama (does **not** persist a task) |

### Admin Endpoints
| Method | Endpoint | Auth | Description |
|---|---|---|---|
| `GET` | `/api/v1/admin/stats` | Admin | Role-gated management portal (`HTTP 403` if unauthorized) |

---

## 🤖 AI Task Assistant (Local Ollama)

TaskFlow includes an optional, authenticated **AI-Powered Task Assistant** that converts natural-language task descriptions into validated, structured task suggestions — without calling paid APIs or automatically saving anything to PostgreSQL.

### How It Works
1. Authenticated client calls `POST /api/v1/ai/suggest-task` with `{"description": "..."}`.
2. `AIHandler` delegates to `AIService`, which applies a `context.WithTimeout` (`OLLAMA_TIMEOUT`, default `30s`), embeds a pre-computed 14-day reference calendar in the system prompt (`internal/service/ai_prompts.go`), and applies deterministic Go relative due-date safeguards (`internal/service/ai_dates.go`).
3. `HTTPOllamaClient` (`internal/infra/ollama.go`) calls local Ollama's `POST /api/chat` endpoint with `stream: false` and a strict JSON Schema in the `format` field.
4. `AIService` unmarshals the response into `model.TaskSuggestion` and validates every field (non-empty `title`, `priority` in `low`/`medium`/`high`, non-empty subtask titles, valid `YYYY-MM-DD` `suggested_due_date` if provided).
5. The suggestion is returned for the user to review before creating a task via `POST /api/v1/tasks`.

### Setup Local Ollama & Model
```bash
# 1. Install Ollama (macOS)
brew install ollama

# 2. Pull the required model
ollama pull llama3.2:3b

# 3. Ensure Ollama is running on http://localhost:11434
ollama serve
```

### Start TaskFlow with the AI Feature
- **Local Go run:** Uses defaults `OLLAMA_BASE_URL=http://localhost:11434`, `OLLAMA_MODEL=llama3.2:3b`, `OLLAMA_TIMEOUT=30s`.
  ```bash
  go run ./cmd/api
  ```
- **Docker Compose:** `docker-compose.yml` configures `OLLAMA_BASE_URL=http://host.docker.internal:11434` so the API container reaches Ollama running on your host machine.

### Example Request & Response
```bash
curl -X POST http://localhost:8080/api/v1/ai/suggest-task \
  -H "Authorization: Bearer <ACCESS_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{
    "description": "Prepare backend deployment by Friday. Configure database, set up Docker and test deployment."
  }'
```
```json
{
  "title": "Prepare backend deployment",
  "description": "Prepare the application for production deployment.",
  "priority": "high",
  "suggested_due_date": "2026-12-25",
  "subtasks": [
    { "title": "Configure production database" },
    { "title": "Set up Docker" },
    { "title": "Test deployment" }
  ]
}
```

### Behavior When Ollama Is Unavailable or Misbehaves
- Existing TaskFlow endpoints continue operating normally (no hard startup dependency on Ollama).
- `POST /api/v1/ai/suggest-task` handles failures gracefully without leaking internal error details:
  - **`503 Service Unavailable`** — Ollama is stopped or unreachable.
  - **`504 Gateway Timeout`** — Request exceeded `OLLAMA_TIMEOUT`.
  - **`502 Bad Gateway`** — Model returned malformed JSON or failed struct validation (blank title, invalid priority, invalid date, or empty subtask title).
  - **`499 Client Closed Request`** — Caller canceled the request before Ollama finished.
  - **`500 Internal Server Error`** — Unexpected client/request failure.
  - **`400 Bad Request`** — Missing, blank, or overly long (>2000 chars) user `description`.

---

## 📐 Architecture Decisions (ADRs)

Key architectural trade-offs and decisions are formally recorded in:
- [Engineering Decisions Log](docs/engineering-decisions.md)
- [Chaos & System Design Playbook](docs/chaos-and-sd-playbook.md)
