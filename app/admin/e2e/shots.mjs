#!/usr/bin/env node
/**
 * Screenshots of every API answer the admin renders. TEST FIXTURE ONLY.
 *
 * Every API response here is a Playwright route fulfilled from the table below;
 * nothing talks to a backend, and the sign-in is a hand-made unsigned token in
 * sessionStorage. A picture taken here is "test fixture data, not a live store".
 *
 *   node e2e/shots.mjs <exportDir> <outDir> [label]
 *
 * <exportDir> is the `next build` export (app/admin/out), served under /admin.
 */
import { createServer } from 'node:http'
import { readFile, mkdir } from 'node:fs/promises'
import { existsSync } from 'node:fs'
import { join, extname, resolve } from 'node:path'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const { chromium } = require('playwright')

const [exportDir, outDir, label = 'after'] = process.argv.slice(2)
if (!exportDir || !outDir) throw new Error('usage: shots.mjs <exportDir> <outDir> [label]')

const MIME = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.json': 'application/json', '.txt': 'text/plain', '.svg': 'image/svg+xml', '.woff2': 'font/woff2', '.png': 'image/png', '.ico': 'image/x-icon' }
const root = resolve(exportDir)
const server = createServer(async (req, res) => {
  let p = decodeURIComponent(new URL(req.url, 'http://x').pathname).replace(/^\/admin/, '') || '/'
  const cands = [p, `${p}.html`, join(p, 'index.html')]
  for (const c of cands) {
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
const token = (claims) => `${b64({ alg: 'none', typ: 'JWT' })}.${b64({ exp: 4102444800, ...claims })}.x`
const admin = token({ sub: 'acme-shop/owner', owner: 'acme-shop', orgs: [{ org: 'acme-shop', role: 'admin' }], name: 'Fixture Admin', email: 'admin@example.test' })
const member = token({ sub: 'acme-shop/staff', owner: 'acme-shop', orgs: [{ org: 'acme-shop', role: 'member' }], name: 'Fixture Member', email: 'member@example.test' })
const noOrg = token({ name: 'Fixture Nobody', email: 'nobody@example.test' })

const json = (status, body) => ({ status, contentType: 'application/json', body: JSON.stringify(body) })
const store = { id: 'st_fixture', name: 'Fixture Store', slug: 'fixture', domain: 'shop.example.test', currency: 'eur', email: 'hello@example.test', timezone: 'Europe/Dublin' }
const today = new Date().toISOString()
const orders = [{ id: 'o1', createdAt: today, total: 4200 }, { id: 'o2', createdAt: today, total: 1900 }, { id: 'o3', createdAt: '2020-01-01T10:00:00Z', total: 500 }]

/** Each scenario: who signs in and what /v1 answers. A path not listed is a 404, or the scenario's `rest` (a 401 refuses everywhere). */
const unmocked = json(404, { error: 'not_found' })
const SCENARIOS = {
  '01-ready': { tok: admin, store: json(200, { store }), access: json(200, { allowed: true, status: 'active' }), orders: json(200, { orders, count: 3 }) },
  '02-store-401': { tok: admin, store: json(401, { error: 'unauthorized' }), access: json(401, { error: 'unauthorized' }), orders: json(401, { error: 'unauthorized' }), rest: json(401, { error: 'unauthorized' }) },
  '10-no-store': { tok: admin, store: json(200, { store }), access: json(200, { allowed: false, status: 'store_required' }), orders: json(200, { orders: [], count: 0 }) },
  '03-store-403-forbidden': { tok: admin, store: json(403, { error: 'forbidden' }), access: json(200, { allowed: true, status: 'active' }), orders: json(403, { error: 'forbidden' }) },
  '04-store-409-currency': { tok: admin, store: json(409, { error: 'currency_required' }), access: json(200, { allowed: true, status: 'active' }), orders: json(200, { orders: [], count: 0 }) },
  '05-store-503-unavailable': { tok: admin, store: json(503, { status: 'unavailable' }), access: json(200, { allowed: true, status: 'active' }), orders: json(200, { orders: [], count: 0 }) },
  '06-entitlement-refused': { tok: admin, store: json(200, { store }), access: json(200, { allowed: false, status: 'payment_required' }), orders: json(402, { error: 'subscription_required' }) },
  '07-no-org': { tok: noOrg, store: json(403, { code: 'org_required' }), access: json(403, { code: 'org_required' }), orders: json(403, { code: 'org_required' }) },
  '08-member-nav': { tok: member, store: json(200, { store }), access: json(200, { allowed: true, status: 'active' }), orders: json(403, { error: 'forbidden' }) },
  '09-no-orders': { tok: admin, store: json(200, { store }), access: json(200, { allowed: true, status: 'active' }), orders: json(200, { orders: [], count: 0 }) },
}

const browser = await chromium.launch()
for (const [name, sc] of Object.entries(SCENARIOS)) {
  for (const [w, h, tag] of [[375, 812, '375'], [1440, 900, '1440']]) {
    const ctx = await browser.newContext({ viewport: { width: w, height: h }, deviceScaleFactor: 2 })
    await ctx.addInitScript((t) => {
      // @hanzo/iam keeps the session in localStorage when it is usable.
      for (const area of [localStorage, sessionStorage]) {
        area.setItem('hanzo_iam_access_token', t)
        area.setItem('hanzo_iam_expires_at', String(4102444800000))
      }
      localStorage.removeItem('hanzo_commerce_active_org')
    }, sc.tok)
    const page = await ctx.newPage()
    // Nothing leaves the machine: any host that is not the local server or a fixture below is refused.
    await page.route((u) => !u.href.startsWith(base) && !u.href.startsWith('https://api.hanzo.ai/'), (r) => r.abort())
    await page.route('https://api.hanzo.ai/**', (route) => {
      const p = new URL(route.request().url()).pathname
      if (p.endsWith('/store/current')) return route.fulfill(sc.store)
      if (p.endsWith('/store/access')) return route.fulfill(sc.access)
      if (p.endsWith('/commerce/order')) return route.fulfill(sc.orders)
      if (p === '/v1/iam/organizations') return route.fulfill(sc.rest ?? json(200, []))
      return route.fulfill(sc.rest ?? unmocked)
    })
    if (process.env.DEBUG_SHOTS) { page.on('console', (m) => console.log('console', m.type(), m.text().slice(0, 200))); page.on('pageerror', (e) => console.log('pageerror', e.message.slice(0, 300))) }
    await page.goto(`${base}/overview`, { waitUntil: 'load' })
    await page.waitForTimeout(1500)
    if (process.env.DEBUG_SHOTS) console.log(page.url(), (await page.evaluate(() => document.body.innerText)).slice(0, 200))
    // Caption on the image itself: this is fixture data.
    await page.evaluate((c) => {
      const d = document.createElement('div')
      d.textContent = c
      d.style.cssText = 'position:fixed;left:0;right:0;bottom:0;z-index:99999;background:#F2C300;color:#000;font:600 11px/1.3 system-ui;padding:4px 8px'
      document.body.appendChild(d)
    }, `test fixture data, not a live store · ${name} · ${label}`)
    await mkdir(outDir, { recursive: true })
    await page.screenshot({ path: join(outDir, `${name}-${tag}.png`) })
    await ctx.close()
  }
}
await browser.close()
server.close()
