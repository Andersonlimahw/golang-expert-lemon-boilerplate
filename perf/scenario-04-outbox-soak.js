import { check, sleep } from 'k6';
import { createPayment, createUsers } from './common.js';

const vus = Number(__ENV.LOAD_VUS || 5);
export const options = {
  scenarios: {
    outbox_soak: { executor: 'constant-vus', vus, duration: '30s', gracefulStop: '5s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
  },
};

export function setup() {
  return createUsers(vus, 'outbox');
}

export default function (data) {
  const token = data.tokens[(__VU - 1) % data.tokens.length];
  const response = createPayment(token, `k6-outbox-${__VU}-${__ITER}`, 'k6 outbox soak');
  check(response, {
    'outbox payment create returns 201': (res) => res.status === 201,
    'outbox payment create has an id': (res) => typeof res.json('id') === 'string',
  });
  sleep(0.5);
}
