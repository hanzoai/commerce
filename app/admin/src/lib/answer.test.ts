/**
 * Every API answer the admin can meet → the one screen it shows.
 *
 * Run: `pnpm --filter @hanzo/commerce-dashboard test`. The mapping is pure, so these
 * are plain node:test cases: no browser, no network, no stub. The answers are the
 * ones hanzoai/commerce#92 (org-admin access), #94 (/store/current) and #95
 * (paywall) document.
 */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { answerFor, answerForAccess, answerOf } from './answer.ts'

test('401 is a lapsed session, whatever the body says', () => {
  assert.deepEqual(answerFor(401, '{"error":"unauthorized"}'), { kind: 'signin' })
  assert.deepEqual(answerFor(401, ''), { kind: 'signin' })
})

test('403 org_required means no org resolved, not "not enabled"', () => {
  assert.deepEqual(answerFor(403, '{"code":"org_required"}'), { kind: 'org_required' })
  assert.deepEqual(answerFor(403, '{"error":"org_required"}'), { kind: 'org_required' })
})

test('any other 403 is a signed-in caller who may not act in this org', () => {
  assert.deepEqual(answerFor(403, '{"error":"forbidden"}'), { kind: 'forbidden' })
  assert.deepEqual(answerFor(403, 'plain text refusal'), { kind: 'forbidden' })
})

test('409 currency_required is its own screen; another 409 is not', () => {
  assert.deepEqual(answerFor(409, '{"error":"currency_required"}'), { kind: 'currency_required' })
  assert.deepEqual(answerFor(409, '{"error":"conflict"}'), { kind: 'error', status: 409 })
})

test('503 is unavailable: the store was neither found nor created', () => {
  assert.deepEqual(answerFor(503, '{"status":"unavailable"}'), { kind: 'unavailable' })
  assert.deepEqual(answerFor(503, ''), { kind: 'unavailable' })
})

test('402 is an entitlement refusal, never "add credits"', () => {
  assert.deepEqual(answerFor(402, '{"error":"subscription_required"}'), { kind: 'subscription_required' })
  assert.deepEqual(answerFor(402, '{"status":"payment_required"}'), { kind: 'subscription_required' })
})

test('404 is a route this deployment does not mount', () => {
  assert.deepEqual(answerFor(404, ''), { kind: 'not_mounted' })
})

test('anything else is an error carrying its status, never an empty screen', () => {
  assert.deepEqual(answerFor(500, 'boom'), { kind: 'error', status: 500 })
  assert.deepEqual(answerFor(0, ''), { kind: 'error', status: 0 })
})

test('answerOf reads a thrown CommerceError-shaped value; a non-HTTP failure is an error', () => {
  const e = Object.assign(new Error('{"error":"currency_required"}'), { status: 409 })
  assert.deepEqual(answerOf(e), { kind: 'currency_required' })
  assert.deepEqual(answerOf(new TypeError('fetch failed')), { kind: 'error', status: 0 })
})

test('GET /store/access: allowed shows nothing; a refusal names its reason', () => {
  assert.equal(answerForAccess({ allowed: true, status: 'active' }), null)
  assert.deepEqual(answerForAccess({ allowed: false, status: 'payment_required' }), { kind: 'subscription_required' })
  assert.deepEqual(answerForAccess({ allowed: false, status: 'org_required' }), { kind: 'org_required' })
  assert.deepEqual(answerForAccess({ allowed: false, status: 'unavailable' }), { kind: 'unavailable' })
  // A reason this build does not know is still a refusal, not a pass.
  assert.deepEqual(answerForAccess({ allowed: false, status: 'something_new' }), { kind: 'subscription_required' })
})

test('store_required (main) is "no store yet", never an upsell', () => {
  assert.deepEqual(answerForAccess({ allowed: false, status: 'store_required' }), { kind: 'no_store' })
  assert.deepEqual(answerFor(402, '{"status":"store_required"}'), { kind: 'no_store' })
  // The post-#95 refusals keep their meaning.
  assert.deepEqual(answerFor(402, '{"status":"payment_required"}'), { kind: 'subscription_required' })
})
