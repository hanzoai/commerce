/** Org selection: the identity and IAM's own directory decide, the UI invents nothing. */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { mergeOrgs, pickOrg } from './orgs.ts'

const org = (name: string, displayName = name) => ({ owner: 'admin', name, displayName })

test('mergeOrgs lists the token memberships and IAM directory only', () => {
  const merged = mergeOrgs([org('acme-shop', 'Acme Shop')], [org('acme-shop'), org('globex')])
  assert.deepEqual(merged.map((o) => o.name).sort(), ['acme-shop', 'globex'])
  assert.equal(merged.find((o) => o.name === 'acme-shop')?.displayName, 'Acme Shop')
})

test('mergeOrgs does not add the reserved platform orgs for anyone', () => {
  assert.deepEqual(mergeOrgs([], []), [])
})

test('pickOrg takes a selection only when the caller can see that org', () => {
  const orgs = [org('acme-shop'), org('globex')]
  assert.equal(pickOrg('globex', orgs, 'acme-shop'), 'globex')
  assert.equal(pickOrg('not-mine', orgs, 'acme-shop'), 'acme-shop')
})

test('pickOrg with nothing to choose is null, never a default org', () => {
  assert.equal(pickOrg(null, [], null), null)
  assert.equal(pickOrg('hanzo', [], null), null)
})

test('pickOrg falls to the identity org, then the only org, then null', () => {
  assert.equal(pickOrg(null, [org('acme-shop')], null), 'acme-shop')
  assert.equal(pickOrg(null, [org('acme-shop'), org('globex')], null), null)
  assert.equal(pickOrg(null, [org('acme-shop'), org('globex')], 'globex'), 'globex')
})
