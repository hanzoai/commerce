#!/usr/bin/env node
/**
 * Inventory + fulfilment screens against a FIXTURE. Nothing talks to a backend.
 *
 * Every API response is a Playwright route fulfilled from the tables below; a path
 * not listed is a 404, and any host but the local server and api.hanzo.ai is
 * refused. The sign-in is a hand-made unsigned token. A picture taken here is
 * "test fixture data, not a live store". The script also ASSERTS the requests the
 * screens send (path, method, body), because the picture alone does not prove them.
 *
 *   node e2e/fulfil.mjs <exportDir> <outDir>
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
if (!exportDir || !outDir) throw new Error('usage: fulfil.mjs <exportDir> <outDir>')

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

// Fixture rows. Names are neutral; none is a real merchant, SKU or location.
const locations = [
  { id: 'loc_a', name: 'Main warehouse', city: 'Dublin', country: 'IE' },
  { id: 'loc_b', name: 'Pop-up shop', city: 'Cork', country: 'IE' },
]
const freshLevels = () => [
  { id: 'lvl_1', inventoryItemId: 'item_widget', locationId: 'loc_a', stockedQuantity: 40, reservedQuantity: 6, incomingQuantity: 0 },
  { id: 'lvl_2', inventoryItemId: 'item_gadget', locationId: 'loc_a', stockedQuantity: 3, reservedQuantity: 3, incomingQuantity: 20 },
  { id: 'lvl_3', inventoryItemId: 'item_widget', locationId: 'loc_b', stockedQuantity: 12, reservedQuantity: 0, incomingQuantity: 0 },
]
const freshFulfilments = () => [
  { id: 'ful_1', orderId: 'ord_1001', locationId: 'loc_a' },
  { id: 'ful_2', orderId: 'ord_1002', locationId: 'loc_a', shippedAt: '2026-11-20T10:00:00Z', labels: [{ trackingNumber: 'TRK-0001' }] },
  { id: 'ful_3', orderId: 'ord_1003', locationId: 'loc_b', canceledAt: '2026-11-21T09:30:00Z' },
  { id: 'ful_4', orderId: 'ord_1004', locationId: 'loc_b' },
]

const browser = await chromium.launch(process.env.PW_CHANNEL ? { channel: process.env.PW_CHANNEL } : {})
const seen = []

/** One session: fresh fixture state, every API request recorded. `mounted: false` makes the commerce kinds 404. */
async function session({ w, h }, { mounted = true } = {}) {
  const levels = freshLevels()
  const fulfilments = freshFulfilments()
  const ctx = await browser.newContext({ viewport: { width: w, height: h }, deviceScaleFactor: 2 })
  await ctx.addInitScript((t) => {
    for (const area of [localStorage, sessionStorage]) {
      area.setItem('hanzo_iam_access_token', t)
      area.setItem('hanzo_iam_expires_at', String(4102444800000))
    }
    localStorage.removeItem('hanzo_commerce_active_org')
  }, token)
  const page = await ctx.newPage()
  await page.route((u) => !u.href.startsWith(base) && !u.href.startsWith('https://api.hanzo.ai/'), (r) => r.abort())
  await page.route('https://api.hanzo.ai/**', (route) => {
    const req = route.request()
    const p = new URL(req.url()).pathname
    const m = req.method()
    if (m === 'OPTIONS') return route.fulfill({ status: 204 })
    const body = req.postData() ? JSON.parse(req.postData()) : undefined
    seen.push({ m, p, body, org: req.headers()['x-org-id'] })
    if (p === '/v1/iam/organizations') return route.fulfill(json(200, []))
    if (!mounted) return route.fulfill(err(404, 'not found'))
    if (m === 'GET' && p === '/v1/commerce/stocklocation') return route.fulfill(json(200, { models: locations, count: locations.length }))
    if (m === 'GET' && p === '/v1/commerce/inventorylevel') return route.fulfill(json(200, { models: levels, count: levels.length }))
    if (m === 'GET' && p === '/v1/commerce/fulfillment') return route.fulfill(json(200, { models: fulfilments, count: fulfilments.length }))
    let mm = p.match(/^\/v1\/commerce\/inventorylevel\/([^/]+)\/adjust$/)
    if (m === 'POST' && mm) {
      const l = levels.find((x) => x.id === mm[1])
      if (!l) return route.fulfill(err(404, 'Inventory level not found'))
      const s = l.stockedQuantity + (body.stockedQuantity ?? 0)
      if (s - l.reservedQuantity < 0) return route.fulfill(err(409, 'insufficient available stock'))
      Object.assign(l, { stockedQuantity: s, incomingQuantity: l.incomingQuantity + (body.incomingQuantity ?? 0) })
      return route.fulfill(json(200, l))
    }
    mm = p.match(/^\/v1\/commerce\/fulfillment\/([^/]+)\/(ship|cancel)$/)
    if (m === 'POST' && mm) {
      const f = fulfilments.find((x) => x.id === mm[1])
      if (!f) return route.fulfill(err(404, 'No fulfillment found with id: ' + mm[1]))
      if (f.canceledAt) return route.fulfill(err(400, mm[2] === 'ship' ? 'Fulfillment has been canceled' : 'Fulfillment is already canceled'))
      if (mm[2] === 'cancel' && f.shippedAt) return route.fulfill(err(409, 'Fulfillment has shipped and cannot be canceled'))
      const now = '2026-11-29T12:00:00Z'
      if (mm[2] === 'ship') {
        f.shippedAt = now
        if (body?.labels) f.labels = [...(f.labels ?? []), ...body.labels]
      } else f.canceledAt = now
      return route.fulfill(json(200, f))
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
  return { ctx, page, caption, state: () => ({ levels, fulfilments }) }
}

/** The input under a FieldRow's label text (FieldRow does not wire label to input, so getByLabel finds nothing). */
const field = (page, label) => page.locator(`xpath=//*[normalize-space(text())="${label}"]/following::input[1]`)

const shot = async (s, name, tag) => {
  await s.caption(name)
  await mkdir(outDir, { recursive: true })
  await s.page.screenshot({ path: join(outDir, `${name}-${tag}.png`) })
}

for (const [w, h, tag] of [[375, 812, '375'], [1440, 900, '1440']]) {
  // --- Inventory: list, a refused adjust (409), an accepted one.
  let s = await session({ w, h })
  if (process.env.DEBUG_SHOTS) { s.page.on('console', (m) => console.log('console', m.type(), m.text().slice(0, 200))); s.page.on('pageerror', (e) => console.log('pageerror', e.message.slice(0, 300))) }
  await s.page.goto(`${base}/inventory`, { waitUntil: 'load' })
  await s.page.getByText('Main warehouse').first().waitFor()
  await shot(s, '01-inventory-list', tag)

  // lvl_2 holds 3 in stock, 3 reserved: removing one from stock would take available below zero, so the server refuses (409).
  await s.page.getByRole('button', { name: /^Adjust stock of/ }).nth(1).click()
  await field(s.page, 'Change in stock').fill('-1')
  await s.page.getByRole('button', { name: 'Apply' }).click()
  await s.page.getByText('insufficient available stock').waitFor()
  await shot(s, '02-inventory-adjust-refused', tag)
  assert.deepEqual(s.state().levels[1], freshLevels()[1], 'a refused adjust changes nothing')
  await s.page.getByText('Cancel', { exact: true }).click()

  await s.page.getByRole('button', { name: /^Adjust stock of/ }).nth(0).click()
  await field(s.page, 'Change in stock').fill('5')
  await s.page.getByRole('button', { name: 'Apply' }).click()
  await s.page.getByText(/Now 45 in stock, 6 reserved, 39 available/).waitFor()
  await shot(s, '03-inventory-adjust-done', tag)
  await s.page.getByRole('button', { name: 'Close' }).click()
  await s.page.getByText('45', { exact: true }).first().waitFor()
  await shot(s, '04-inventory-after', tag)
  await s.ctx.close()

  // --- Fulfilments: list, ship with tracking, cancel.
  s = await session({ w, h })
  await s.page.goto(`${base}/fulfilments`, { waitUntil: 'load' })
  await s.page.getByText('ord_1001').waitFor()
  await shot(s, '05-fulfilments-list', tag)

  await s.page.getByRole('button', { name: /^Ship order/ }).first().click()
  await s.page.getByPlaceholder('Optional').fill('TRK-4242')
  await s.page.getByRole('button', { name: 'Mark shipped' }).click()
  await s.page.getByText(/^Shipped 2026-11-29/).waitFor()
  await shot(s, '06-fulfilment-shipped-answer', tag)
  await s.page.getByRole('button', { name: 'Close' }).click()
  await s.page.getByText('TRK-4242').waitFor()
  await shot(s, '07-fulfilments-after-ship', tag)

  await s.page.getByRole('button', { name: /^Cancel fulfilment of order/ }).last().click()
  await shot(s, '08-fulfilment-cancel-confirm', tag)
  await s.page.getByRole('button', { name: 'Cancel fulfilment', exact: true }).click()
  await s.page.getByText(/^Canceled 2026-11-29/).waitFor()
  await s.page.getByRole('button', { name: 'Close' }).click()
  await s.ctx.close()

  // --- Not mounted: the honest state, no rows, no actions.
  s = await session({ w, h }, { mounted: false })
  await s.page.goto(`${base}/fulfilments`, { waitUntil: 'load' })
  await s.page.waitForTimeout(1500)
  assert.equal(await s.page.getByRole('button', { name: /^Ship order/ }).count(), 0)
  await shot(s, '09-fulfilments-not-mounted', tag)
  await s.ctx.close()
}

// The requests the screens sent, exactly (first viewport; the second repeats them).
const posts = seen.filter((r) => r.m === 'POST')
assert.deepEqual(
  posts.slice(0, 4).map((r) => [r.p, r.body]),
  [
    ['/v1/commerce/inventorylevel/lvl_2/adjust', { stockedQuantity: -1 }],
    ['/v1/commerce/inventorylevel/lvl_1/adjust', { stockedQuantity: 5 }],
    ['/v1/commerce/fulfillment/ful_1/ship', { labels: [{ trackingNumber: 'TRK-4242', trackingUrl: '', labelUrl: '' }] }],
    ['/v1/commerce/fulfillment/ful_4/cancel', undefined],
  ],
)
assert.ok(posts.every((r) => r.org === 'acme-shop'), 'every action is scoped to the active org')
console.log('requests ok:', posts.length, 'POSTs asserted')
await browser.close()
server.close()
