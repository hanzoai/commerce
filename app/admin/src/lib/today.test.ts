/** Today is counted from orders the API served, or it says it cannot be. */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { today } from './today.ts'

const now = new Date('2026-11-29T15:00:00Z')
const at = (iso: string) => ({ createdAt: iso })

test('counts only orders created on the same local day', () => {
  const rows = [at('2026-11-29T01:00:00Z'), at('2026-11-29T14:59:00Z'), at('2026-11-28T10:00:00Z')]
  assert.deepEqual(today(rows, 3, now, 'UTC'), { kind: 'counted', orders: 2 })
})

test('no orders at all is an empty org, not a zero day', () => {
  assert.deepEqual(today([], 0, now, 'UTC'), { kind: 'empty' })
})

test('a page shorter than the org total cannot be counted honestly', () => {
  assert.deepEqual(today([at('2026-11-29T01:00:00Z')], 500, now, 'UTC'), { kind: 'partial', shown: 1, total: 500 })
})

test('an order with no readable date is not counted as today', () => {
  assert.deepEqual(today([{}, { createdAt: 'nope' }], 2, now, 'UTC'), { kind: 'counted', orders: 0 })
})

test('a test order is counted in nothing', () => {
  const rows = [at('2026-11-29T01:00:00Z'), { ...at('2026-11-29T02:00:00Z'), test: true }]
  assert.deepEqual(today(rows, 1, now, 'UTC'), { kind: 'counted', orders: 1 })
  assert.deepEqual(today([rows[1]], 0, now, 'UTC'), { kind: 'empty' })
})
