/** Role-aware navigation: the role the identity already carries narrows the menu; the API still decides access. */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { canAdminister, surfacesFor, withFitment } from './nav.ts'

const all = [
  { slug: 'overview', label: 'Overview', kind: null },
  { slug: 'orders', label: 'Orders', kind: 'order' },
  { slug: 'ledger', label: 'Ledger', kind: '/v1/billing/ledger' },
  { slug: 'settings', label: 'Settings', kind: null },
]

test('an org admin or owner sees every surface', () => {
  for (const role of ['admin', 'owner']) assert.equal(surfacesFor(all, role).length, all.length)
})

test('a role the token does not carry hides nothing: the API answers instead', () => {
  assert.equal(surfacesFor(all, null).length, all.length)
})

test('a known non-admin role sees Overview and Settings only', () => {
  assert.deepEqual(
    surfacesFor(all, 'member').map((s) => s.slug),
    ['overview', 'settings'],
  )
})

test('canAdminister: admin/owner yes, member no, unknown is not a "no"', () => {
  assert.equal(canAdminister('owner'), true)
  assert.equal(canAdminister('member'), false)
  assert.equal(canAdminister(null), true)
})

test('fitment is a surface only where the store holds vehicles, or could not be asked', () => {
  const menu = [...all, { slug: 'vehicles', label: 'Fitment', kind: 'vehicle' }]
  const shown = (n: number | null | undefined) => withFitment(menu, n).some((s) => s.slug === 'vehicles')
  assert.deepEqual([shown(3), shown(null), shown(0), shown(undefined)], [true, true, false, false])
})
