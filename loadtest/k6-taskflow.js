import http from 'k6/http';
import { check, sleep } from 'k6';

export const options = {
  stages: [
    { duration: '15s', target: 10 }, // warm up
    { duration: '30s', target: 30 }, // steady load
    { duration: '15s', target: 0 },  // cool down
  ],
  thresholds: {
    http_req_failed: ['rate<0.02'],
    http_req_duration: ['p(95)<250'],
  },
};

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';

export function setup() {
  const email = `k6-${Date.now()}@example.com`;
  const password = 'K6LoadTestPassword123!';

  http.post(
    `${BASE_URL}/api/v1/auth/register`,
    JSON.stringify({ email, password }),
    { headers: { 'Content-Type': 'application/json' } }
  );

  const loginRes = http.post(
    `${BASE_URL}/api/v1/auth/login`,
    JSON.stringify({ email, password }),
    { headers: { 'Content-Type': 'application/json' } }
  );

  check(loginRes, { 'setup login succeeded': (r) => r.status === 200 });
  const body = loginRes.json();
  return { token: body.access_token };
}

export default function (data) {
  const authHeaders = {
    'Content-Type': 'application/json',
    Authorization: `Bearer ${data.token}`,
  };

  // 1. Idempotent task creation
  const idemKey = `k6-${__VU}-${__ITER}`;
  const createPayload = JSON.stringify({
    title: `Load Test Task VU-${__VU} Iter-${__ITER}`,
    description: 'Benchmarking transactional outbox + Redis cache',
    priority: 'medium',
  });

  const createRes = http.post(`${BASE_URL}/api/v1/tasks`, createPayload, {
    headers: { ...authHeaders, 'Idempotency-Key': idemKey },
  });
  check(createRes, { 'task created (201)': (r) => r.status === 201 });

  // Retry with the exact same Idempotency-Key -> should replay cached 201
  const replayRes = http.post(`${BASE_URL}/api/v1/tasks`, createPayload, {
    headers: { ...authHeaders, 'Idempotency-Key': idemKey },
  });
  check(replayRes, {
    'idempotent replay returns 201': (r) => r.status === 201,
    'replay header present': (r) => r.headers['X-Idempotent-Replayed'] === 'true',
  });

  const taskId = createRes.json('task.id');
  const version = createRes.json('task.version');

  if (taskId) {
    // 2. Cache-Aside reads (1st miss -> 2nd hit)
    const get1 = http.get(`${BASE_URL}/api/v1/tasks/${taskId}`, { headers: authHeaders });
    const get2 = http.get(`${BASE_URL}/api/v1/tasks/${taskId}`, { headers: authHeaders });
    check(get1, { 'get1 200': (r) => r.status === 200 });
    check(get2, { 'get2 200 (cached)': (r) => r.status === 200 });

    // 3. Optimistic-locked status update
    const patchRes = http.patch(
      `${BASE_URL}/api/v1/tasks/${taskId}/status`,
      JSON.stringify({ status: 'done', version }),
      { headers: authHeaders }
    );
    check(patchRes, { 'status updated (200)': (r) => r.status === 200 });

    // 4. Stale version should fail with 409 Conflict
    const conflictRes = http.patch(
      `${BASE_URL}/api/v1/tasks/${taskId}/status`,
      JSON.stringify({ status: 'todo', version }),
      { headers: authHeaders }
    );
    check(conflictRes, { 'stale version returns 409': (r) => r.status === 409 });
  }

  sleep(0.5);
}
