import { check, sleep } from 'k6';
import { createPayment, createUsers } from './common.js';

const vus = Number(__ENV.LOAD_VUS || 8);
export const options = {
  scenarios: {
    concurrent_create: { executor: 'constant-vus', vus, duration: '20s', gracefulStop: '5s' },
  },
  thresholds: {
    http_req_duration: ['p(95)<200'],
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return createUsers(vus, 'create');
}

export default function (data) {
  const token = data.tokens[(__VU - 1) % data.tokens.length];
  const response = createPayment(token, `k6-create-${__VU}-${__ITER}`, 'k6 concurrent create');
  check(response, {
    'payment create returns 201': (res) => res.status === 201,
    'payment create has an id': (res) => typeof res.json('id') === 'string',
    'payment create is pending': (res) => res.json('status') === 'PENDING',
  });
  sleep(1);
}
