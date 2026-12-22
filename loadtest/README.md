# Load Testing TaskFlow with k6

## Run Locally

1. Boot the full stack:
   ```bash
   docker compose up -d --build
   ```
2. Install [k6](https://k6.io/docs/get-started/installation/) (`brew install k6` on macOS) and run:
   ```bash
   k6 run loadtest/k6-taskflow.js
   ```
   *(Note: `/api/v1/tasks` has a Redis rate limiter configured at 10 req/min per user in `cmd/api/main.go`. Adjust or disable the rate-limit threshold in development when running sustained high-VU stress benchmarks, and restore it afterwards.)*

3. Watch live metrics in Grafana (`http://localhost:3000`) under **Dashboards → TaskFlow → TaskFlow Production Overview**.
