import http from 'k6/http';
import { check } from 'k6';

const baseURL = __ENV.K6_BASE_URL || '';
const newAddress = __ENV.K6_REGISTER_NEW_EMAIL || '';
const verifiedAddress = __ENV.K6_REGISTER_VERIFIED_EMAIL || '';
const termsVersion = __ENV.K6_TERMS_VERSION || '';
const privacyVersion = __ENV.K6_PRIVACY_VERSION || '';

export const options = {
  scenarios: {
    new_address: {
      executor: 'constant-arrival-rate', exec: 'registerNew',
      rate: Number(__ENV.K6_RATE || 1), timeUnit: '1s', duration: __ENV.K6_RUN_DURATION || '2m',
      preAllocatedVUs: 2, maxVUs: 10,
    },
    verified_address: {
      executor: 'constant-arrival-rate', exec: 'registerVerified',
      rate: Number(__ENV.K6_RATE || 1), timeUnit: '1s', duration: __ENV.K6_RUN_DURATION || '2m',
      preAllocatedVUs: 2, maxVUs: 10,
    },
  },
  // Compare http_req_duration p(95) by op tag in the summary; do not gate CI on timing noise.
  thresholds: { http_req_failed: ['rate<0.01'], checks: ['rate>0.99'] },
};

export function setup() {
  if (!baseURL.startsWith('https://') || !newAddress || !verifiedAddress || !termsVersion || !privacyVersion) {
    throw new Error('Set staging HTTPS URL, both test emails, and current legal document versions');
  }
  if (newAddress === verifiedAddress) {
    throw new Error('new and verified address must be different');
  }
}

export function registerNew() {
  register(`${newAddress.replace('@', `-${__VU}-${__ITER}@`)}`, 'new');
}

export function registerVerified() {
  register(verifiedAddress, 'verified');
}

function register(email, op) {
  const response = http.post(`${baseURL}/v1/auth/register`, JSON.stringify({
    email,
    accepted_documents: [
      { kind: 'privacy_notice_integral', version: privacyVersion },
      { kind: 'terms', version: termsVersion },
    ],
  }), { headers: { 'Content-Type': 'application/json' }, tags: { op } });
  check(response, { [`register ${op} answers 202`]: (r) => r.status === 202 });
}
