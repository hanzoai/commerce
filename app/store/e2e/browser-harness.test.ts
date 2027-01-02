import { expect, test } from 'bun:test'
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join, resolve } from 'node:path'
import {
  _createHarnessPageForTest,
  BunCdpClient,
  type CdpTransport,
  matchRoutePattern,
} from './browser-harness'

const REPO_ROOT = resolve(import.meta.dirname, '../../..')

const FORBIDDEN_TOKENS = [
  ['play', 'wright'].join(''),
  ['puppe', 'teer'].join(''),
  ['sele', 'nium'].join(''),
  ['web', 'driverio'].join(''),
  ['cy', 'press'].join(''),
  ['browser', '-use'].join(''),
  ['stage', 'hand'].join(''),
  ['chrome', 'driver'].join(''),
  ['gecko', 'driver'].join(''),
  ['mcr.microsoft.com/', 'play', 'wright'].join(''),
  ['ms-', 'play', 'wright'].join(''),
]

const FORBIDDEN_RE = new RegExp(FORBIDDEN_TOKENS.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'i')

class FakeCdp implements CdpTransport {
  readonly calls: { method: string; params: Record<string, unknown>; sessionId?: string }[] = []
  readonly listeners = new Map<string, Set<(params: Record<string, unknown>, sessionId?: string) => void>>()
  private readonly disconnectFns = new Set<() => void>()

  async send(method: string, params: Record<string, unknown> = {}, sessionId?: string): Promise<Record<string, unknown>> {
    this.calls.push({ method, params, sessionId })
    return {}
  }

  onEvent(method: string, listener: (params: Record<string, unknown>, sessionId?: string) => void): () => void {
    let set = this.listeners.get(method)
    if (!set) { set = new Set(); this.listeners.set(method, set) }
    set.add(listener)
    return () => { set?.delete(listener); if (set && set.size === 0) this.listeners.delete(method) }
  }

  onDisconnected(listener: () => void): () => void {
    this.disconnectFns.add(listener)
    return () => this.disconnectFns.delete(listener)
  }

  emit(method: string, params: Record<string, unknown>, sessionId?: string): void {
    for (const fn of [...(this.listeners.get(method) ?? [])]) fn(params, sessionId)
  }

  async close(): Promise<void> {
    for (const fn of [...this.disconnectFns]) fn()
    this.listeners.clear()
    this.disconnectFns.clear()
  }
}

function walkFiles(roots: string[]): string[] {
  const out: string[] = []
  const walk = (p: string) => {
    if (!existsSync(p)) return
    const st = statSync(p)
    if (st.isDirectory()) {
      for (const name of readdirSync(p)) {
        if (name === '.git' || name === 'node_modules' || name === '.next' || name === 'dist') continue
        walk(join(p, name))
      }
      return
    }
    if (/\.(ts|tsx|js|mjs|cjs|json|yaml|yml|go|md)$/.test(p) || p.endsWith('.gitignore')) out.push(p)
  }
  for (const r of roots) walk(r)
  return out
}

test('zero competing browser automation deps or references remain across hanzoai/commerce', () => {
  const storePkg = JSON.parse(readFileSync(join(REPO_ROOT, 'app/store/package.json'), 'utf8')) as {
    devDependencies?: Record<string, string>
  }
  expect(storePkg.devDependencies?.['@hanzo/browser']).toBeDefined()

  const files = walkFiles([
    join(REPO_ROOT, 'app/package.json'),
    join(REPO_ROOT, 'app/pnpm-workspace.yaml'),
    join(REPO_ROOT, 'app/pnpm-lock.yaml'),
    join(REPO_ROOT, 'app/store/package.json'),
    join(REPO_ROOT, 'app/store/.gitignore'),
    join(REPO_ROOT, 'app/store/e2e'),
    join(REPO_ROOT, 'api/billing/spend_cap_test.go'),
  ])
  const hits: string[] = []
  for (const file of files) {
    if (file.endsWith('browser-harness.test.ts')) continue
    const m = FORBIDDEN_RE.exec(readFileSync(file, 'utf8'))
    if (m) hits.push(`${file.replace(REPO_ROOT + '/', '')}: matched "${m[0]}"`)
  }
  expect(hits).toEqual([])
})

test('browser harness fails closed on route handler throw/unsettled, supports unroute(RegExp), and evicts requests', async () => {
  const cdp = new FakeCdp()
  const page = _createHarnessPageForTest(cdp, 'sid-commerce-1')

  expect(matchRoutePattern(/\/store\/products/, 'http://127.0.0.1:3410/store/products')).toBe(true)

  await page.route(/\/store\/products/, () => { throw new Error('boom') })
  cdp.emit('Fetch.requestPaused', { requestId: 'r1', request: { url: 'http://127.0.0.1:3410/store/products', method: 'GET', headers: {} } }, 'sid-commerce-1')
  await new Promise((r) => setTimeout(r, 25))
  expect(cdp.calls.filter((c) => c.method === 'Fetch.failRequest').length).toBe(1)

  await page.unroute(/\/store\/products/)
  cdp.emit('Fetch.requestPaused', { requestId: 'r2', request: { url: 'http://127.0.0.1:3410/store/products', method: 'GET', headers: {} } }, 'sid-commerce-1')
  await new Promise((r) => setTimeout(r, 25))
  expect(cdp.calls.filter((c) => c.method === 'Fetch.continueRequest').length).toBe(1)

  cdp.emit('Network.requestWillBeSent', { requestId: 'n1', request: { url: 'http://127.0.0.1:3410/a', method: 'GET', headers: {} } }, 'sid-commerce-1')
  expect(page._trackedRequestCount()).toBe(1)
  cdp.emit('Network.loadingFinished', { requestId: 'n1' }, 'sid-commerce-1')
  expect(page._trackedRequestCount()).toBe(0)

  await page.close()
  expect(cdp.listeners.size).toBe(0)
})

test('page.goto rejects on timeout, defaults viewport to 1280x720, and BunCdpClient closes cleanly on WS drop', async () => {
  const cdp = new FakeCdp()
  const page = _createHarnessPageForTest(cdp, 'sid-commerce-2')
  await page._init({})
  const metrics = cdp.calls.find((c) => c.method === 'Emulation.setDeviceMetricsOverride')
  expect(metrics?.params).toEqual({ width: 1280, height: 720, deviceScaleFactor: 1, mobile: false })

  let err: Error | null = null
  try { await page.goto('http://127.0.0.1:3410/slow', { timeout: 60 }) } catch (e) { err = e as Error }
  expect(err).not.toBeNull()
  expect(err!.message).toContain('timed out')
  expect(cdp.listeners.get('Page.loadEventFired')?.size ?? 0).toBe(0)
  await page.close()

  const server = Bun.serve({
    port: 0,
    fetch(req, srv) { if (srv.upgrade(req)) return undefined; return new Response('ok') },
    websocket: {
      message(ws, raw) {
        const msg = JSON.parse(String(raw)) as { id: number; method: string }
        if (msg.method === 'Browser.getVersion') ws.send(JSON.stringify({ id: msg.id, result: { product: 'HanzoBrowser/Commerce' } }))
        else if (msg.method === 'Drop') ws.close()
      },
    },
  })
  const client = new BunCdpClient()
  let disconnects = 0
  client.onDisconnected(() => { disconnects += 1 })
  try {
    await client.connect(`ws://127.0.0.1:${server.port}`)
    expect((await client.send('Browser.getVersion')).product).toBe('HanzoBrowser/Commerce')
    let dropped: Error | null = null
    try { await client.send('Drop') } catch (e) { dropped = e as Error }
    expect(dropped).not.toBeNull()
    expect(disconnects).toBe(1)
  } finally {
    await client.close()
    server.stop(true)
  }
})
