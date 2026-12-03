#!/usr/bin/env node
/**
 * Fitment review against a FIXTURE. Nothing talks to a backend.
 *
 * Every API response is a Playwright route fulfilled from the tables below; a path
 * not listed is a 404, and any host but the local server and api.hanzo.ai is
 * refused. The sign-in is a hand-made unsigned token. A picture taken here is
 * "test fixture data, not a live store". The fixture server applies the one
 * commerce assessment rule the run exercises (kinds read from models/fitment/rules.go)
 * so a refusal is shown as the screen would get it, and the script ASSERTS the
 * requests the screen sends.
 *
 *   node e2e/fitment.mjs <exportDir> <outDir>        (PW_CHANNEL=chrome to use installed Chrome)
 */
import { createServer } from 'node:http'
import { readFile, mkdir } from 'node:fs/promises'
import { existsSync } from 'node:fs'
import { join, extname, resolve } from 'node:path'
import { createRequire } from 'node:module'
import assert from 'node:assert/strict'

const require = createRequire(import.meta.url)
const { chromium } = require('playwright')

const [exportDir, outDir] = process.argv.slice(2)
if (!exportDir || !outDir) throw new Error('usage: fitment.mjs <exportDir> <outDir>')

const MIME = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.json': 'application/json', '.txt': 'text/plain', '.svg': 'image/svg+xml', '.woff2': 'font/woff2', '.png': 'image/png', '.ico': 'image/x-icon' }
const root = resolve(exportDir)
const server = createServer(async (req, res) => {
  const p = decodeURIComponent(new URL(req.url, 'http://x').pathname).replace(/^\/admin/, '') || '/'
  for (const c of [p, `${p}.html`, join(p, 'index.html')]) {
    const f = join(root, c)
    if (f.startsWith(root) && existsSync(f) && !f.endsWith('/')) {
      try {
        const b = await readFile(f)
        res.writeHead(200, { 'content-type': MIME[extname(f)] ?? 'application/octet-stream' })
        return res.end(b)
      } catch {}
    }
  }
  res.writeHead(404).end('nf')
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const base = `http://127.0.0.1:${server.address().port}/admin`

const b64 = (o) => Buffer.from(JSON.stringify(o)).toString('base64url')
const token = `${b64({ alg: 'none', typ: 'JWT' })}.${b64({ exp: 4102444800, sub: 'acme-shop/owner', owner: 'acme-shop', orgs: [{ org: 'acme-shop', role: 'admin' }], name: 'Fixture Admin', email: 'admin@example.test' })}.x`
const json = (status, body) => ({ status, contentType: 'application/json', body: JSON.stringify(body) })
const err = (status, message) => json(status, { error: { type: 'api-error', message } })

// Fixture rows. Names are neutral; none is a real merchant, vehicle, part or person.
const vehicles = [
  { id: 'acme.roadster.r1', make: 'Acme', model: 'Roadster', generation: 'R1', trim: 'Sport', yearFrom: 2019, yearTo: 2022 },
  { id: 'acme.roadster.r2', make: 'Acme', model: 'Roadster', generation: 'R2', yearFrom: 2023 },
]
const products = [
  { id: 'prod_splitter', name: 'Front splitter' },
  { id: 'prod_diffuser', name: 'Rear diffuser' },
  { id: 'prod_mirror', name: 'Mirror caps' },
]
const at = '2026-11-20T10:00:00Z'
const freshFitment = () => [
  {
    id: 'fit_splitter_r1', productId: 'prod_splitter', vehicleId: 'acme.roadster.r1', verdict: 'verified', recordedBy: 'reviewer-a',
    evidence: [{ seq: 1, kind: 'test_fit_photo', source: 's3://fixture/originals/splitter-r1.jpg', note: 'Mounted on a fixture car', recordedBy: 'reviewer-a', recordedAt: at }],
    revisions: [{ seq: 1, verdict: 'verified', recordedBy: 'reviewer-a', recordedAt: at }],
  },
  {
    id: 'fit_diffuser_r1', productId: 'prod_diffuser', vehicleId: 'acme.roadster.r1', verdict: 'unknown', recordedBy: 'reviewer-a',
    evidence: [],
    revisions: [{ seq: 1, verdict: 'unknown', recordedBy: 'reviewer-a', recordedAt: at }],
  },
  {
    id: 'fit_mirror_r1', productId: 'prod_mirror', vehicleId: 'acme.roadster.r1', verdict: 'conditional', conditions: 'Sport trim only', recordedBy: 'reviewer-a',
    evidence: [{ seq: 1, kind: 'supplier_spec', source: 'https://example.test/drawing-7.pdf', recordedBy: 'reviewer-a', recordedAt: at }],
    revisions: [{ seq: 1, verdict: 'conditional', conditions: 'Sport trim only', recordedBy: 'reviewer-a', recordedAt: at }],
  },
]

// The one assessment rule this run exercises, with the kinds read out of the Go rules
// (models/fitment/rules.go `Verifies`) rather than copied, so the fixture cannot drift.
const rules = await readFile(new URL('../../../models/fitment/rules.go', import.meta.url), 'utf8')
const goConst = (n) => rules.match(new RegExp(`\\b${n}\\s*=\\s*"([^"]+)"`))[1]
const VERIFYING = rules.match(/func Verifies[\s\S]*?case ([^:]+):/)[1].split(',').map((n) => goConst(n.trim()))
assert.equal(VERIFYING.length, 4, 'the verifying kinds were read from rules.go')
function assessRefusal(f, verdict) {
  if (verdict === 'verified' && !f.evidence.some((e) => VERIFYING.includes(e.kind))) return `Assess fitment: evidence: a verified fit needs at least one item of kind ${VERIFYING.join(', ')}`
  return null
}

// PW_CHANNEL=chrome runs the installed Chrome where Playwright's own browsers are not downloaded.
const browser = await chromium.launch(process.env.PW_CHANNEL ? { channel: process.env.PW_CHANNEL } : {})
const seen = []

async function session({ w, h }, { mounted = true } = {}) {
  const fitment = freshFitment()
  const ctx = await browser.newContext({ viewport: { width: w, height: h }, deviceScaleFactor: 2 })
  await ctx.addInitScript((t) => {
    for (const area of [localStorage, sessionStorage]) {
      area.setItem('hanzo_iam_access_token', t)
      area.setItem('hanzo_iam_expires_at', String(4102444800000))
    }
    localStorage.removeItem('hanzo_commerce_active_org')
  }, token)
  const page = await ctx.newPage()
  if (process.env.DEBUG_SHOTS) {
    page.on('console', (m) => console.log('console', m.type(), m.text().slice(0, 200)))
    page.on('pageerror', (e) => console.log('pageerror', e.message.slice(0, 300)))
  }
  await page.route((u) => !u.href.startsWith(base) && !u.href.startsWith('https://api.hanzo.ai/'), (r) => r.abort())
  await page.route('https://api.hanzo.ai/**', (route) => {
    const req = route.request()
    const url = new URL(req.url())
    const p = url.pathname
    const m = req.method()
    if (m === 'OPTIONS') return route.fulfill({ status: 204 })
    const body = req.postData() ? JSON.parse(req.postData()) : undefined
    seen.push({ m, p, q: url.search, body, org: req.headers()['x-org-id'] })
    if (p === '/v1/iam/organizations') return route.fulfill(json(200, []))
    if (!mounted) return route.fulfill(err(404, 'not found'))
    if (m === 'GET' && p === '/v1/commerce/vehicle') return route.fulfill(json(200, vehicles))
    if (m === 'GET' && p === '/v1/commerce/product') return route.fulfill(json(200, { models: products, count: products.length }))
    if (m === 'GET' && p === '/v1/commerce/fitment') {
      const v = url.searchParams.get('vehicleId')
      if (!v) return route.fulfill(err(400, 'vehicleId or productId is required'))
      return route.fulfill(json(200, fitment.filter((f) => f.vehicleId === v)))
    }
    const mm = p.match(/^\/v1\/commerce\/fitment\/([^/]+)\/(assess|evidence)$/)
    if (m === 'POST' && mm) {
      const f = fitment.find((x) => x.id === mm[1])
      if (!f) return route.fulfill(err(404, 'Get fitment: not found'))
      const now = '2026-12-03T09:00:00Z'
      if (mm[2] === 'assess') {
        const why = assessRefusal(f, body.verdict)
        if (why) return route.fulfill(err(400, why))
        f.verdict = body.verdict
        // The server omits empty conditions (omitempty): a verdict without them has no key.
        if (body.conditions) f.conditions = body.conditions
        else delete f.conditions
        f.revisions = [...f.revisions, { seq: f.revisions.length + 1, verdict: body.verdict, conditions: body.conditions, note: body.note, recordedBy: 'acme-shop/owner', recordedAt: now }]
        return route.fulfill(json(200, f))
      }
      f.evidence = [...f.evidence, { seq: f.evidence.length + 1, kind: body.kind, source: body.source, note: body.note, recordedBy: 'acme-shop/owner', recordedAt: now }]
      return route.fulfill(json(201, f))
    }
    return route.fulfill(err(404, 'not found'))
  })
  const caption = (c) =>
    page.evaluate((c) => {
      document.getElementById('fixture-caption')?.remove()
      const d = document.createElement('div')
      d.id = 'fixture-caption'
      d.textContent = c
      d.style.cssText = 'position:fixed;left:0;right:0;bottom:0;z-index:2147483647;background:#F2C300;color:#000;font:600 11px/1.3 system-ui;padding:4px 8px;pointer-events:none'
      document.body.appendChild(d)
    }, `test fixture data, not a live store · ${c}`)
  return { ctx, page, caption, fitment }
}

/** The input under a FieldRow's label text (FieldRow does not wire label to input). */
const field = (page, label) => page.locator(`xpath=//*[normalize-space(text())="${label}"]/following::input[1]`)
/** FieldSelect is a native <select> after its label. */
const select = (page, label) => page.locator(`xpath=//*[normalize-space(text())="${label}"]/following::select[1]`)

const shot = async (s, name, tag) => {
  await s.caption(name)
  await mkdir(outDir, { recursive: true })
  await s.page.screenshot({ path: join(outDir, `${name}-${tag}.png`) })
}

for (const [w, h, tag] of [[375, 812, '375'], [768, 1024, '768'], [1280, 800, '1280']]) {
  let s = await session({ w, h })
  await s.page.goto(`${base}/vehicles`, { waitUntil: 'load' })
  await s.page.getByText('Acme Roadster R2 (2023–)', { exact: true }).waitFor()
  await shot(s, '01-fitment-vehicles', tag)

  // Open the R1 review: unsettled first (unknown, conditional, then verified).
  await s.page.getByRole('button', { name: /^Review fitment for Acme Roadster R1/ }).click()
  await s.page.getByText('Rear diffuser').waitFor()
  const names = await s.page.locator('[role="dialog"]').getByText(/^(Front splitter|Rear diffuser|Mirror caps)$/).allInnerTexts()
  assert.deepEqual(names, ['Rear diffuser', 'Mirror caps', 'Front splitter'], 'review starts with the unsettled rows')
  await shot(s, '02-fitment-review', tag)

  // Expand the unknown row: no evidence yet. Try to verify it: the server refuses, nothing changes.
  await s.page.getByRole('button', { name: 'Open Rear diffuser' }).click()
  await s.page.getByText('No evidence recorded.').waitFor()
  await select(s.page, 'Verdict').selectOption('verified')
  await s.page.getByRole('button', { name: 'Record verdict' }).click()
  await s.page.getByText(/a verified fit needs at least one item of kind/).waitFor()
  await shot(s, '03-fitment-verify-refused', tag)
  assert.deepEqual(s.fitment[1], freshFitment()[1], 'a refused assessment changes nothing')

  // Add the evidence, then verify: both answered by the server, both in the lineage.
  await select(s.page, 'Kind').selectOption('oem_part_number_match')
  await field(s.page, 'Source').fill('OEM 51-11-0000000')
  await s.page.getByRole('button', { name: 'Add evidence' }).click()
  await s.page.getByText('Evidence 1 recorded.').waitFor()
  assert.equal(await field(s.page, 'Source').inputValue(), '', 'a recorded item clears its form, so a second press adds nothing')
  await s.page.getByRole('button', { name: 'Record verdict' }).click()
  await s.page.getByText('Recorded as verified, revision 2.').waitFor()
  await s.page.getByText('OEM 51-11-0000000').scrollIntoViewIfNeeded()
  await shot(s, '04-fitment-verified-lineage', tag)
  await s.ctx.close()

  // Not mounted: the honest state on the list, no rows, no review.
  s = await session({ w, h }, { mounted: false })
  await s.page.goto(`${base}/vehicles`, { waitUntil: 'load' })
  await s.page.waitForTimeout(1500)
  assert.equal(await s.page.getByRole('button', { name: /^Review fitment/ }).count(), 0)
  await shot(s, '05-fitment-not-mounted', tag)
  await s.ctx.close()
}

// The requests the screen sent, exactly (first viewport; the others repeat them).
const fitReads = seen.filter((r) => r.m === 'GET' && r.p === '/v1/commerce/fitment')
assert.equal(fitReads[0].q, '?vehicleId=acme.roadster.r1', 'the review reads one vehicle, never an unbounded list')
const posts = seen.filter((r) => r.m === 'POST')
assert.deepEqual(
  posts.slice(0, 3).map((r) => [r.p, r.body]),
  [
    ['/v1/commerce/fitment/fit_diffuser_r1/assess', { verdict: 'verified' }],
    ['/v1/commerce/fitment/fit_diffuser_r1/evidence', { kind: 'oem_part_number_match', source: 'OEM 51-11-0000000' }],
    ['/v1/commerce/fitment/fit_diffuser_r1/assess', { verdict: 'verified' }],
  ],
)
assert.ok(seen.every((r) => r.p === '/v1/iam/organizations' || r.org === 'acme-shop'), 'every commerce call is scoped to the active org')
console.log('requests ok:', posts.length, 'POSTs asserted')
await browser.close()
server.close()
