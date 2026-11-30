import http from 'k6/http';
import { check } from 'k6';
import { BASE_URL, assertLocalTarget, jsonParams } from './common.js';

http.setResponseCallback(http.expectedStatuses(401, 429));
export const options = {
  scenarios: {
    auth_ip_limit: { executor: 'per-vu-iterations', vus: 1, iterations: 25, maxDuration: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate==0'],
    checks: ['rate==1'],
  },
};

export function setup() {
  assertLocalTarget();
  return { runID: Date.now() };
}

export default function (data) {
  const email = `k6-auth-${data.runID}-${__ITER}@example.test`;
  const response = http.post(`${BASE_URL}/api/v1/auth/login`, JSON.stringify({
    email,
    password: 'invalid-local-password',
  }), jsonParams);
  const expected = __ITER < 20 ? 401 : 429;
  check(response, {
    [`auth IP quota request ${__ITER + 1} returns ${expected}`]: (res) => res.status === expected,
    'rate-limited auth response includes Retry-After': (res) => res.status !== 429 || res.headers['Retry-After'] === '60',
  });
}
