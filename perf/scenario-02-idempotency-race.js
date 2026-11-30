import http from 'k6/http';
import { check, sleep } from 'k6';
import { BASE_URL, createPayment, createUsers } from './common.js';

const vus = Number(__ENV.LOAD_VUS || 20);
const description = 'k6 idempotency race';
export const options = {
  scenarios: {
    same_key_race: { executor: 'per-vu-iterations', vus, iterations: 1, maxDuration: '30s' },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    checks: ['rate>0.99'],
  },
};

// 409 is the expected answer while another request holds the same key; the
// checks below still require every VU to end with the single 201.
http.setResponseCallback(http.expectedStatuses({ min: 200, max: 399 }, 409));

export function setup() {
  return createUsers(1, 'idempotency');
}

export default function (data) {
  const token = data.tokens[0];
  let response;
  let retries = 0;
  for (; retries < 40; retries += 1) {
    response = createPayment(token, 'k6-shared-idempotency-key', description);
    if (response.status !== 409) break;
    sleep(0.05);
  }
  check(response, {
    'same-key requests resolve to 201': (res) => res && res.status === 201,
    'same-key requests return a payment id': (res) => res && typeof res.json('id') === 'string',
  });

  const list = http.get(`${BASE_URL}/api/v1/payments?page=0&size=100`, {
    headers: { Authorization: `Bearer ${token}` },
  });
  check(list, {
    'same-key request list succeeds': (res) => res.status === 200,
    'same-key race persists exactly one payment': (res) => {
      if (res.status !== 200) return false;
      const items = res.json('items') || [];
      return items.filter((item) => item.description === description).length === 1;
    },
  });
}
