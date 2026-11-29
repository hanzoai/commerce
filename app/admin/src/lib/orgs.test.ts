/** Org selection: the identity and IAM's own directory decide, the UI invents nothing. */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { mergeOrgs, pickOrg } from './orgs.ts'

const org = (name: string, displayName = name) => ({ owner: 'admin', name, displayName })

test('mergeOrgs lists the token memberships and IAM directory only', () => {
  const merged = mergeOrgs([org('carbon', 'Carbon District')], [org('carbon'), org('acme')])
  assert.deepEqual(merged.map((o) => o.name).sort(), ['acme', 'carbon'])
  assert.equal(merged.find((o) => o.name === 'carbon')?.displayName, 'Carbon District')
})

test('mergeOrgs does not add the reserved platform orgs for anyone', () => {
  assert.deepEqual(mergeOrgs([], []), [])
})

test('pickOrg takes a selection only when the caller can see that org', () => {
  const orgs = [org('carbon'), org('acme')]
  assert.equal(pickOrg('acme', orgs, 'carbon'), 'acme')
  assert.equal(pickOrg('not-mine', orgs, 'carbon'), 'carbon')
})

test('pickOrg with nothing to choose is null, never a default org', () => {
  assert.equal(pickOrg(null, [], null), null)
  assert.equal(pickOrg('hanzo', [], null), null)
})

test('pickOrg falls to the identity org, then the only org, then null', () => {
  assert.equal(pickOrg(null, [org('carbon')], null), 'carbon')
  assert.equal(pickOrg(null, [org('carbon'), org('acme')], null), null)
  assert.equal(pickOrg(null, [org('carbon'), org('acme')], 'acme'), 'acme')
})
