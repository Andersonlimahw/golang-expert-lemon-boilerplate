import http from 'k6/http';
import { check } from 'k6';

export const BASE_URL = __ENV.BASE_URL || 'http://api:18080';
export const jsonParams = {
  headers: { 'Content-Type': 'application/json' },
  timeout: '10s',
};

export function assertLocalTarget() {
  if (BASE_URL !== 'http://api:18080') {
    throw new Error('Load tests only permit the isolated local Compose API at http://api:18080');
  }
}

export function createUsers(count, prefix) {
  assertLocalTarget();
  const tokens = [];
  for (let index = 0; index < count; index += 1) {
    const email = `k6-${prefix}-${Date.now()}-${index}@example.test`;
    const registration = http.post(`${BASE_URL}/api/v1/auth/register`, JSON.stringify({
      email,
      password: 'k6-local-password-123',
      displayName: 'Local Load Test',
    }), jsonParams);
    if (!check(registration, { 'load user registered': (response) => response.status === 201 })) {
      throw new Error(`local load setup registration failed with HTTP ${registration.status}`);
    }
    const login = http.post(`${BASE_URL}/api/v1/auth/login`, JSON.stringify({
      email,
      password: 'k6-local-password-123',
    }), jsonParams);
    if (!check(login, { 'load user authenticated': (response) => response.status === 200 })) {
      throw new Error(`local load setup login failed with HTTP ${login.status}`);
    }
    const token = login.json('accessToken');
    if (typeof token !== 'string' || token.length < 32) {
      throw new Error('local load setup returned no access token');
    }
    tokens.push(token);
  }
  return { tokens };
}

export function createPayment(token, key, description) {
  const response = http.post(`${BASE_URL}/api/v1/payments`, JSON.stringify({
    amount: 12.25,
    currency: 'USD',
    description,
  }), {
    headers: {
      ...jsonParams.headers,
      Authorization: `Bearer ${token}`,
      'Idempotency-Key': key,
    },
    timeout: jsonParams.timeout,
  });
  return response;
}
