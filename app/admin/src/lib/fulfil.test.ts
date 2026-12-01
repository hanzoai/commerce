import { test } from 'node:test'
import assert from 'node:assert/strict'

import {
  adjustOutcome,
  adjustRequest,
  available,
  cancelRequest,
  fulfilActions,
  fulfilOutcome,
  fulfilState,
  joinNames,
  refusal,
  serverMessage,
  shipRequest,
  trackingOf,
} from './fulfil.ts'

test('adjust sends only the deltas that changed, to the level adjust address', () => {
  const r = adjustRequest('lvl 1', { stocked: 5, incoming: undefined })
  assert.deepEqual(r, { ok: true, request: { kind: 'inventorylevel', suffix: 'lvl%201/adjust', body: { stockedQuantity: 5 } } })
})

test('adjust refuses nothing-to-change, fractions and a missing level before any call', () => {
  assert.equal(adjustRequest('l', {}).ok, false)
  assert.equal(adjustRequest('l', { stocked: 0 }).ok, false)
  assert.equal(adjustRequest('l', { stocked: 1.5 }).ok, false)
  assert.equal(adjustRequest('', { stocked: 1 }).ok, false)
})

test('adjust keeps negative deltas (a write-down is a negative number)', () => {
  const r = adjustRequest('l', { stocked: -3 })
  assert.ok(r.ok)
  assert.deepEqual(r.ok && r.request.body, { stockedQuantity: -3 })
})

test('a reserved change cannot be built: reservations belong to orders, not to the admin', () => {
  // Cast: the type no longer has `reserved`; a caller that sends one anyway must still get none on the wire.
  const withReserved = { stocked: 2, reserved: -4 } as unknown as Parameters<typeof adjustRequest>[1]
  const r = adjustRequest('l', withReserved)
  assert.ok(r.ok)
  assert.deepEqual(r.ok && r.request.body, { stockedQuantity: 2 })
  assert.equal(adjustRequest('l', { reserved: 3 } as unknown as Parameters<typeof adjustRequest>[1]).ok, false)
})

test('ship sends no body without tracking, and one label with it', () => {
  const none = shipRequest('f1', '  ')
  assert.deepEqual(none, { ok: true, request: { kind: 'fulfillment', suffix: 'f1/ship', body: undefined } })
  const some = shipRequest('f1', ' 1Z999 ')
  assert.ok(some.ok)
  assert.deepEqual(some.ok && some.request.body, { labels: [{ trackingNumber: '1Z999', trackingUrl: '', labelUrl: '' }] })
})

test('cancel is a bodyless POST to the cancel address', () => {
  assert.deepEqual(cancelRequest('f/2'), { ok: true, request: { kind: 'fulfillment', suffix: 'f%2F2/cancel' } })
  assert.equal(cancelRequest('').ok, false)
})

test('a fulfilment is what its timestamps say, and a cancel outranks them', () => {
  assert.equal(fulfilState({}), 'pending')
  assert.equal(fulfilState({ packedAt: 't' }), 'packed')
  assert.equal(fulfilState({ shippedAt: 't' }), 'shipped')
  assert.equal(fulfilState({ shippedAt: 't', deliveredAt: 't' }), 'delivered')
  assert.equal(fulfilState({ shippedAt: 't', canceledAt: 't' }), 'canceled')
})

test('actions offered follow the state: no second ship, no second cancel', () => {
  assert.deepEqual(fulfilActions({}), { ship: true, cancel: true })
  assert.deepEqual(fulfilActions({ shippedAt: 't' }), { ship: false, cancel: false })
  assert.deepEqual(fulfilActions({ shippedAt: 't', deliveredAt: 't' }), { ship: false, cancel: false })
  assert.deepEqual(fulfilActions({ packedAt: 't' }), { ship: true, cancel: true })
  assert.deepEqual(fulfilActions({ canceledAt: 't' }), { ship: false, cancel: false })
})

test('a ship is done only if the answer carries shippedAt', () => {
  assert.equal(fulfilOutcome('ship', { shippedAt: '2026-11-29T10:00:00Z' }).state, 'done')
  assert.equal(fulfilOutcome('ship', {}).state, 'unconfirmed')
  assert.equal(fulfilOutcome('ship', null).state, 'unconfirmed')
  assert.equal(fulfilOutcome('ship', { canceledAt: 't' }).state, 'unconfirmed')
  assert.equal(fulfilOutcome('cancel', { canceledAt: 't' }).state, 'done')
  assert.equal(fulfilOutcome('cancel', { shippedAt: 't' }).state, 'unconfirmed')
})

test('adjust reads the level the server now holds, never the request', () => {
  assert.equal(available({ stockedQuantity: 10, reservedQuantity: 4 }), 6)
  assert.equal(available({ stockedQuantity: 10 }), null)
  const o = adjustOutcome({ stockedQuantity: 10, reservedQuantity: 4, incomingQuantity: 2 })
  assert.deepEqual(o, { state: 'done', message: 'Now 10 in stock, 4 reserved, 6 available, 2 incoming.' })
  assert.equal(adjustOutcome({}).state, 'unconfirmed')
  assert.equal(adjustOutcome(null).state, 'unconfirmed')
})

test('the server message comes out of the error envelope', () => {
  assert.equal(serverMessage('{"error":{"type":"api-error","message":"insufficient available stock"}}', 409), 'insufficient available stock')
  assert.equal(serverMessage('{"error":"nope"}', 400), 'nope')
  assert.equal(serverMessage('plain text', 500), 'plain text')
  assert.equal(serverMessage('', 502), 'Request failed (502).')
})

test('409 and 400 are refusals in the server words; others keep their status', () => {
  assert.deepEqual(refusal(409, 'insufficient available stock'), { state: 'refused', message: 'insufficient available stock' })
  assert.equal(refusal(400, 'Fulfillment has been canceled').message, 'Fulfillment has been canceled')
  assert.match(refusal(404, 'x').message, /^Not found/)
  assert.match(refusal(503, 'down').message, /HTTP 503/)
})

test('tracking numbers are the non-blank labels in order', () => {
  assert.deepEqual(trackingOf({ labels: [{ trackingNumber: 'A' }, { trackingNumber: ' ' }, { trackingNumber: 'B' }] }), ['A', 'B'])
  assert.deepEqual(trackingOf({ labels: null }), [])
})

const J = { kind: 'stocklocation', key: 'locationId', field: 'name', as: 'locationName' }

test('rows are labelled with their location name and ordered by it', () => {
  const rows: Record<string, unknown>[] = [{ id: 'a', locationId: 'l2' }, { id: 'b', locationId: 'l1' }, { id: 'c', locationId: 'l2' }]
  const out = joinNames(rows, [{ id: 'l1', name: 'Dublin warehouse' }, { id: 'l2', name: 'Cork shop' }], J)
  assert.deepEqual(out.map((r) => [r.id, r.locationName]), [['a', 'Cork shop'], ['c', 'Cork shop'], ['b', 'Dublin warehouse']])
})

test('a location that cannot be named keeps its id, and an unreadable list invents nothing', () => {
  const rows: Record<string, unknown>[] = [{ id: 'a', locationId: 'l9' }, { id: 'b' }]
  assert.deepEqual(joinNames(rows, [{ id: 'l1', name: 'X' }], J).map((r) => r.locationName), ['', 'l9'])
  assert.deepEqual(joinNames(rows, null, J).map((r) => r.locationName), ['', 'l9'])
})
