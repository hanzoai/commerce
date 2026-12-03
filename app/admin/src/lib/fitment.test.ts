import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import {
  EVIDENCE_KINDS,
  VERDICTS,
  assessRequest,
  evidenceRequest,
  fitmentOutcome,
  newer,
  reviewOrder,
  reviewQuery,
  tally,
  toneOf,
  vehicleLabel,
  years,
  type Fitment,
} from './fitment.ts'

// The admin's lists ARE commerce's: read them out of the Go rules so a verdict or
// kind added there and not here fails this test rather than a reviewer's select.
// Compiled to app/admin/.test-out, three levels below the repository root.
const rules = readFileSync(resolve(__dirname, '../../../models/fitment/rules.go'), 'utf8')
const goConst = (name: string) => {
  const m = rules.match(new RegExp(`\\b${name}\\s*=\\s*"([^"]+)"`))
  assert.ok(m, `constant ${name} not found in models/fitment/rules.go`)
  return m[1]
}
const goList = (name: string) => {
  const m = rules.match(new RegExp(`var ${name} = \\[\\]string\\{([^}]*)\\}`))
  assert.ok(m, `list ${name} not found in models/fitment/rules.go`)
  return m[1].split(',').map((s) => goConst(s.trim()))
}

test('verdicts and evidence kinds are exactly the server rules, in order', () => {
  assert.deepEqual([...VERDICTS], goList('Verdicts'))
  assert.deepEqual([...EVIDENCE_KINDS], goList('EvidenceKinds'))
})

const row = (over: Partial<Fitment> = {}): Fitment => ({
  id: 'fit_1',
  productId: 'prod_1',
  vehicleId: 'veh_1',
  verdict: 'unknown',
  evidence: [],
  revisions: [{ seq: 1, verdict: 'unknown', recordedBy: 'u', recordedAt: '2026-11-01T00:00:00Z' }],
  ...over,
})

test('a vehicle reads as its recorded identity and years, never invented ones', () => {
  assert.equal(vehicleLabel({ id: 'v', make: 'BMW', model: '3 Series', generation: 'G20', trim: 'M Sport', yearFrom: 2019, yearTo: 2022 }), 'BMW 3 Series G20 M Sport (2019–2022)')
  assert.equal(vehicleLabel({ id: 'v', make: 'BMW', model: 'M3', generation: 'G80', yearFrom: 2021 }), 'BMW M3 G80 (2021–)')
  assert.equal(vehicleLabel({ id: 'bmw.m3.g80' }), 'bmw.m3.g80')
  assert.equal(years({ id: 'v' }), '')
})

test('the review list is bounded to one vehicle, its id escaped', () => {
  assert.equal(reviewQuery('bmw.3 series/g20'), '?vehicleId=bmw.3%20series%2Fg20')
})

test('tally counts every verdict, zeros included, and keeps one the server adds later', () => {
  assert.deepEqual(tally([{ verdict: 'verified' }, { verdict: 'unknown' }, { verdict: 'unknown' }, { verdict: 'retired' }]), [
    ['verified', 1],
    ['conditional', 0],
    ['incompatible', 0],
    ['unknown', 2],
    ['retired', 1],
  ])
})

test('unsettled verdicts come first so review starts where the work is', () => {
  const rows = [row({ id: 'c', verdict: 'verified' }), row({ id: 'b', verdict: 'unknown' }), row({ id: 'a', verdict: 'conditional' }), row({ id: 'a2', verdict: 'unknown' })]
  assert.deepEqual(reviewOrder(rows).map((r) => r.id), ['a2', 'b', 'a', 'c'])
})

test('assess sends the verdict to the row assess address; conditions only with a conditional fit', () => {
  assert.deepEqual(assessRequest('fit 1', 'conditional', ' M Sport bumper only ', ' per drawing '), {
    ok: true,
    request: { kind: 'fitment', suffix: 'fit%201/assess', body: { verdict: 'conditional', conditions: 'M Sport bumper only', note: 'per drawing' } },
  })
  const r = assessRequest('f', 'verified', 'left over from a conditional draft')
  assert.deepEqual(r.ok && r.request.body, { verdict: 'verified' })
})

test('assess refuses a missing row or a verdict the server does not know, before any call', () => {
  assert.equal(assessRequest('', 'verified').ok, false)
  assert.equal(assessRequest('f', '').ok, false)
  assert.equal(assessRequest('f', 'probably').ok, false)
})

test('evidence sends kind and source to the row evidence address; refuses a missing kind or source', () => {
  assert.deepEqual(evidenceRequest('f', 'test_fit_photo', ' s3://carbon/originals/fit.jpg ', ''), {
    ok: true,
    request: { kind: 'fitment', suffix: 'f/evidence', body: { kind: 'test_fit_photo', source: 's3://carbon/originals/fit.jpg' } },
  })
  assert.equal(evidenceRequest('f', 'test_fit_photo', '   ').ok, false)
  assert.equal(evidenceRequest('f', 'hunch', 'x').ok, false)
  assert.equal(evidenceRequest('', 'test_fit_photo', 'x').ok, false)
})

test('an assessment is done only when the answer carries a new revision', () => {
  const before = row()
  const after = row({
    verdict: 'conditional',
    conditions: 'pre-LCI',
    revisions: [...before.revisions!, { seq: 2, verdict: 'conditional', conditions: 'pre-LCI', recordedBy: 'u', recordedAt: '2026-12-01T00:00:00Z' }],
  })
  assert.deepEqual(fitmentOutcome('assess', before, after), { state: 'done', message: 'Recorded as conditional (pre-LCI), revision 2.' })
  assert.equal(fitmentOutcome('assess', before, before).state, 'unconfirmed')
  assert.equal(fitmentOutcome('assess', before, null).state, 'unconfirmed')
})

test('evidence is done only when the answer carries a new item', () => {
  const before = row()
  const after = row({ evidence: [{ seq: 1, kind: 'supplier_spec', source: 'doc', recordedBy: 'u', recordedAt: '2026-12-01T00:00:00Z' }] })
  assert.deepEqual(fitmentOutcome('evidence', before, after), { state: 'done', message: 'Evidence 1 recorded.' })
  assert.equal(fitmentOutcome('evidence', before, { ...before, evidence: null }).state, 'unconfirmed')
})

test('each verdict has its own tone; a verdict the screen does not know reads as nothing known', () => {
  assert.deepEqual(VERDICTS.map(toneOf), ['settled', 'moving', 'stopped', 'quiet'])
  assert.equal(toneOf('retired'), 'quiet')
})

test('an answer never rolls a row back: crossed writes keep the larger lineage', () => {
  const ev = (seq: number) => ({ seq, kind: 'supplier_spec', source: 's', recordedBy: 'u', recordedAt: '2026-12-01T00:00:00Z' })
  const shown = { ...row({ evidence: [ev(1)] }), productName: 'Front splitter' }
  const late = row({ verdict: 'unknown', evidence: [] })
  assert.equal(newer(shown, late), shown, 'an older snapshot is ignored')
  const next = row({ verdict: 'verified', evidence: [ev(1)], revisions: [...row().revisions!, { seq: 2, verdict: 'verified', recordedBy: 'u', recordedAt: '2026-12-02T00:00:00Z' }] })
  assert.deepEqual(newer(shown, next), { ...next, productName: 'Front splitter' }, 'a newer one replaces it and keeps the joined name')
  assert.equal(newer(shown, { ...next, id: 'other' }), shown, 'another row never replaces this one')
})

test('a field the answer omits is gone from the row: conditions cleared by a new verdict do not linger', () => {
  const shown = { ...row({ verdict: 'conditional', conditions: 'Sport trim only' }), productName: 'Mirror caps' }
  // The server omits empty conditions (omitempty), so a re-assessed row arrives without the key.
  const answer = row({ verdict: 'verified', revisions: [...row().revisions!, { seq: 2, verdict: 'verified', recordedBy: 'u', recordedAt: '2026-12-02T00:00:00Z' }] })
  delete (answer as Partial<Fitment>).conditions
  const kept = newer(shown, answer)
  assert.equal(kept.verdict, 'verified')
  assert.equal('conditions' in kept, false)
  assert.equal(kept.productName, 'Mirror caps')
})
