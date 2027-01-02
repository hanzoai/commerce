import { spawn, type ChildProcess } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

const DEFAULT_TIMEOUT_MS = 10_000
const DEFAULT_POLL_MS = 50
const MAX_TRACKED_REQUESTS = 1024

export interface ViewportSize {
  width: number
  height: number
}

export interface CookieInput {
  name: string
  value: string
  domain?: string
  path?: string
  url?: string
  expires?: number
  httpOnly?: boolean
  secure?: boolean
  sameSite?: 'Strict' | 'Lax' | 'None'
}

export interface ContextOptions {
  viewport?: ViewportSize
  deviceScaleFactor?: number
  colorScheme?: 'light' | 'dark' | 'no-preference'
  isMobile?: boolean
  hasTouch?: boolean
}

export interface LaunchOptions {
  executablePath?: string
  channel?: string
  headless?: boolean | 'new'
  args?: string[]
}

export type RoutePattern = string | RegExp | ((url: URL) => boolean)
export type RouteHandler = (route: Route) => unknown | Promise<unknown>

export interface CdpTransport {
  send(method: string, params?: Record<string, unknown>, sessionId?: string): Promise<Record<string, unknown>>
  onEvent(method: string, listener: (params: Record<string, unknown>, sessionId?: string) => void): () => void
  onDisconnected(listener: () => void): () => void
  close(): Promise<void>
}

interface PendingRpc {
  resolve: (value: Record<string, unknown>) => void
  reject: (err: Error) => void
  timer: ReturnType<typeof setTimeout>
}

/**
 * Native Bun WebSocket CDP client using `globalThis.WebSocket` directly
 * (avoids Node `http.request` WS upgrade quirks under Bun 1.3.x).
 */
export class BunCdpClient implements CdpTransport {
  private ws: WebSocket | null = null
  private nextId = 1
  private readonly pending = new Map<number, PendingRpc>()
  private readonly events = new Map<string, Set<(params: Record<string, unknown>, sessionId?: string) => void>>()
  private readonly disconnectListeners = new Set<() => void>()
  private disconnected = false
  private onMessageRef: ((ev: MessageEvent) => void) | null = null
  private onCloseRef: (() => void) | null = null
  private onErrorRef: ((ev: Event) => void) | null = null

  async connect(wsUrl: string, timeoutMs = 15_000): Promise<void> {
    await new Promise<void>((resolve, reject) => {
      const ws = new globalThis.WebSocket(wsUrl)
      this.ws = ws
      let settled = false
      const cleanup = () => {
        ws.removeEventListener('open', onOpen)
        ws.removeEventListener('error', onEarlyError)
      }
      const timer = setTimeout(() => {
        if (settled) return
        settled = true
        cleanup()
        try { ws.close() } catch {}
        reject(new Error(`CDP WebSocket connect timed out after ${timeoutMs}ms: ${wsUrl}`))
      }, timeoutMs)
      const onOpen = () => {
        if (settled) return
        settled = true
        clearTimeout(timer)
        cleanup()
        this.attachRuntimeListeners(ws)
        resolve()
      }
      const onEarlyError = () => {
        if (settled) return
        settled = true
        clearTimeout(timer)
        cleanup()
        reject(new Error(`CDP WebSocket connect failed: ${wsUrl}`))
      }
      ws.addEventListener('open', onOpen)
      ws.addEventListener('error', onEarlyError)
    })
  }

  private attachRuntimeListeners(ws: WebSocket): void {
    this.onMessageRef = (ev: MessageEvent) => {
      let msg: { id?: number; method?: string; params?: Record<string, unknown>; result?: Record<string, unknown>; error?: { message?: string }; sessionId?: string }
      try {
        msg = JSON.parse(typeof ev.data === 'string' ? ev.data : String(ev.data))
      } catch { return }
      if (typeof msg.id === 'number') {
        const p = this.pending.get(msg.id)
        if (!p) return
        this.pending.delete(msg.id)
        clearTimeout(p.timer)
        if (msg.error) p.reject(new Error(msg.error.message ?? `CDP error for id ${msg.id}`))
        else p.resolve(msg.result ?? {})
        return
      }
      if (msg.method) {
        const listeners = this.events.get(msg.method)
        if (!listeners) return
        for (const fn of [...listeners]) {
          try { fn(msg.params ?? {}, msg.sessionId) } catch {}
        }
      }
    }
    this.onCloseRef = () => this.handleDisconnect(new Error('CDP WebSocket closed'))
    this.onErrorRef = () => this.handleDisconnect(new Error('CDP WebSocket error'))
    ws.addEventListener('message', this.onMessageRef)
    ws.addEventListener('close', this.onCloseRef)
    ws.addEventListener('error', this.onErrorRef)
  }

  private detachRuntimeListeners(): void {
    const ws = this.ws
    if (!ws) return
    if (this.onMessageRef) ws.removeEventListener('message', this.onMessageRef)
    if (this.onCloseRef) ws.removeEventListener('close', this.onCloseRef)
    if (this.onErrorRef) ws.removeEventListener('error', this.onErrorRef)
    this.onMessageRef = null
    this.onCloseRef = null
    this.onErrorRef = null
  }

  private handleDisconnect(reason: Error): void {
    if (this.disconnected) return
    this.disconnected = true
    this.detachRuntimeListeners()
    for (const [id, p] of this.pending) {
      this.pending.delete(id)
      clearTimeout(p.timer)
      p.reject(reason)
    }
    for (const fn of [...this.disconnectListeners]) { try { fn() } catch {} }
    this.events.clear()
    this.disconnectListeners.clear()
  }

  async send(method: string, params: Record<string, unknown> = {}, sessionId?: string, timeoutMs = 30_000): Promise<Record<string, unknown>> {
    const ws = this.ws
    if (!ws || this.disconnected || ws.readyState !== globalThis.WebSocket.OPEN) {
      throw new Error(`CDP connection is closed (method: ${method})`)
    }
    const id = this.nextId++
    const payload: Record<string, unknown> = { id, method, params }
    if (sessionId) payload.sessionId = sessionId
    return new Promise<Record<string, unknown>>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id)
        reject(new Error(`CDP call ${method} timed out after ${timeoutMs}ms`))
      }, timeoutMs)
      this.pending.set(id, { resolve, reject, timer })
      try { ws.send(JSON.stringify(payload)) } catch (err) {
        this.pending.delete(id)
        clearTimeout(timer)
        reject(err instanceof Error ? err : new Error(String(err)))
      }
    })
  }

  onEvent(method: string, listener: (params: Record<string, unknown>, sessionId?: string) => void): () => void {
    let set = this.events.get(method)
    if (!set) { set = new Set(); this.events.set(method, set) }
    set.add(listener)
    return () => { set?.delete(listener); if (set && set.size === 0) this.events.delete(method) }
  }

  onDisconnected(listener: () => void): () => void {
    if (this.disconnected) { listener(); return () => {} }
    this.disconnectListeners.add(listener)
    return () => this.disconnectListeners.delete(listener)
  }

  async close(): Promise<void> {
    const ws = this.ws
    this.ws = null
    this.handleDisconnect(new Error('CDP client closed'))
    if (ws && (ws.readyState === globalThis.WebSocket.OPEN || ws.readyState === globalThis.WebSocket.CONNECTING)) {
      try { ws.close() } catch {}
    }
  }
}

export class Request {
  constructor(
    private readonly _url: string,
    private readonly _method: string,
    private readonly _headers: Record<string, string>,
    private readonly _resourceType = 'Other',
  ) {}
  url(): string { return this._url }
  method(): string { return this._method }
  headers(): Record<string, string> { return { ...this._headers } }
  isNavigationRequest(): boolean { return this._resourceType.toLowerCase() === 'document' }
}

export class Response {
  constructor(
    private readonly _url: string,
    private readonly _status: number,
    private readonly _headers: Record<string, string>,
    private readonly _request: Request,
    private readonly _readBody: () => Promise<string>,
  ) {}
  url(): string { return this._url }
  status(): number { return this._status }
  ok(): boolean { return this._status >= 200 && this._status < 300 }
  headers(): Record<string, string> { return { ...this._headers } }
  request(): Request { return this._request }
  text(): Promise<string> { return this._readBody() }
  async json(): Promise<any> { return JSON.parse(await this.text()) }
}

export class Route {
  private _handled = false
  constructor(
    private readonly cdp: CdpTransport,
    private readonly sessionId: string | undefined,
    private readonly requestId: string,
    private readonly req: Request,
  ) {}
  get handled(): boolean { return this._handled }
  request(): Request { return this.req }
  async fulfill(opts: { status?: number; contentType?: string; headers?: Record<string, string>; body?: string | Buffer } = {}): Promise<void> {
    if (this._handled) return
    this._handled = true
    const headersMap: Record<string, string> = { ...(opts.headers ?? {}) }
    if (opts.contentType && !Object.keys(headersMap).some((k) => k.toLowerCase() === 'content-type')) {
      headersMap['content-type'] = opts.contentType
    }
    const bodyBuf = opts.body === undefined ? Buffer.alloc(0) : Buffer.isBuffer(opts.body) ? opts.body : Buffer.from(opts.body, 'utf8')
    await this.cdp.send('Fetch.fulfillRequest', {
      requestId: this.requestId,
      responseCode: opts.status ?? 200,
      responseHeaders: Object.entries(headersMap).map(([name, value]) => ({ name, value })),
      body: bodyBuf.toString('base64'),
    }, this.sessionId)
  }
  async abort(errorReason = 'Aborted'): Promise<void> {
    if (this._handled) return
    this._handled = true
    await this.cdp.send('Fetch.failRequest', { requestId: this.requestId, errorReason }, this.sessionId)
  }
  async continue(): Promise<void> {
    if (this._handled) return
    this._handled = true
    await this.cdp.send('Fetch.continueRequest', { requestId: this.requestId }, this.sessionId)
  }
}

type LocatorStep =
  | { kind: 'css'; selector: string }
  | { kind: 'testid'; id: string }
  | { kind: 'role'; role: string; name?: string | RegExp; exact?: boolean }
  | { kind: 'text'; text: string | RegExp; exact?: boolean }
  | { kind: 'nth'; index: number }
  | { kind: 'filter'; visible?: boolean; hasText?: string | RegExp; has?: LocatorStep[] }

function serializePattern(p: string | RegExp | undefined): { source: string; flags: string } | string | undefined {
  if (p === undefined) return undefined
  if (typeof p === 'string') return p
  return { source: p.source, flags: p.flags }
}

function serializeSteps(steps: LocatorStep[]): unknown[] {
  return steps.map((s) => {
    if (s.kind === 'role') return { kind: 'role', role: s.role, name: serializePattern(s.name), exact: Boolean(s.exact) }
    if (s.kind === 'text') return { kind: 'text', text: serializePattern(s.text), exact: Boolean(s.exact) }
    if (s.kind === 'filter') return { kind: 'filter', visible: s.visible, hasText: serializePattern(s.hasText), has: s.has ? serializeSteps(s.has) : undefined }
    return s
  })
}

const RESOLVE_ELEMENTS_FN = `function __resolveSteps(root, steps) {
  function matchPattern(value, pat, exact) {
    if (pat === undefined || pat === null) return true;
    const text = String(value ?? '').replace(/\\s+/g, ' ').trim();
    if (typeof pat === 'object' && pat && typeof pat.source === 'string') return new RegExp(pat.source, pat.flags || '').test(text);
    const needle = String(pat).replace(/\\s+/g, ' ').trim();
    return exact ? text === needle : text.toLowerCase().includes(needle.toLowerCase());
  }
  function isVisible(el) {
    if (!el || !el.isConnected) return false;
    const st = window.getComputedStyle(el);
    if (!st || st.display === 'none' || st.visibility === 'hidden' || parseFloat(st.opacity) === 0) return false;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0;
  }
  function implicitRole(el) {
    const explicit = el.getAttribute && el.getAttribute('role');
    if (explicit) return explicit.trim().toLowerCase().split(/\\s+/)[0];
    const tag = (el.tagName || '').toLowerCase();
    if (tag === 'button') return 'button';
    if (tag === 'a' && el.hasAttribute('href')) return 'link';
    if (tag === 'input') return 'textbox';
    if (tag === 'select') return 'combobox';
    return '';
  }
  function queryCss(roots, rawSel) {
    const parts = rawSel.split(' ').filter(Boolean);
    let cur = roots;
    // Handle ':visible' pseudo-class anywhere in a compound or descendant selector
    if (rawSel.includes(':visible')) {
      const segments = rawSel.trim().split(/\\s+/);
      for (const seg of segments) {
        const mustVis = seg.endsWith(':visible');
        const clean = mustVis ? seg.slice(0, -8) : seg;
        const out = []; const seen = new Set();
        for (const r of cur) {
          for (const el of r.querySelectorAll(clean || '*')) {
            if (seen.has(el)) continue;
            if (mustVis && !isVisible(el)) continue;
            seen.add(el); out.push(el);
          }
        }
        cur = out;
      }
      return cur;
    }
    const out = []; const seen = new Set();
    for (const r of cur) {
      for (const el of r.querySelectorAll(rawSel)) {
        if (!seen.has(el)) { seen.add(el); out.push(el); }
      }
    }
    return out;
  }
  let current = [root];
  for (const step of steps) {
    if (step.kind === 'css') {
      current = queryCss(current, step.selector);
    } else if (step.kind === 'testid') {
      current = queryCss(current, '[data-testid="' + CSS.escape(step.id) + '"]');
    } else if (step.kind === 'role') {
      const out = []; const seen = new Set();
      for (const r of current) {
        for (const el of r.querySelectorAll('*')) {
          if (seen.has(el) || implicitRole(el) !== step.role.toLowerCase()) continue;
          const name = el.getAttribute('aria-label') || el.textContent || '';
          if (step.name !== undefined && !matchPattern(name, step.name, step.exact)) continue;
          seen.add(el); out.push(el);
        }
      }
      current = out;
    } else if (step.kind === 'text') {
      const out = []; const seen = new Set();
      for (const r of current) {
        for (const el of r.querySelectorAll('*')) {
          if (seen.has(el) || !matchPattern(el.textContent || '', step.text, step.exact)) continue;
          if (!Array.from(el.children).some((c) => matchPattern(c.textContent || '', step.text, step.exact))) { seen.add(el); out.push(el); }
        }
      }
      current = out;
    } else if (step.kind === 'nth') {
      const idx = step.index < 0 ? current.length + step.index : step.index;
      current = idx >= 0 && idx < current.length ? [current[idx]] : [];
    } else if (step.kind === 'filter') {
      current = current.filter((el) => {
        if (step.visible !== undefined && isVisible(el) !== step.visible) return false;
        if (step.hasText !== undefined && !matchPattern(el.textContent || '', step.hasText, false)) return false;
        if (step.has && __resolveSteps(el, step.has).length === 0) return false;
        return true;
      });
    }
  }
  return current;
}`

function globToRegExp(pattern: string): RegExp {
  let out = '^'
  for (let i = 0; i < pattern.length; i++) {
    const ch = pattern[i]
    if (ch === '*' && pattern[i + 1] === '*') {
      if (pattern[i + 2] === '/') { out += '(?:.*/)?'; i += 2 }
      else { out += '.*'; i += 1 }
    } else if (ch === '*') out += '[^/]*'
    else if (ch === '?') out += '.'
    else if ('\\^$.|+()[]{}'.includes(ch)) out += '\\' + ch
    else out += ch
  }
  return new RegExp(out + '$')
}

export function matchRoutePattern(pattern: RoutePattern, urlStr: string): boolean {
  if (typeof pattern === 'function') {
    try { return Boolean(pattern(new URL(urlStr))) } catch { return false }
  }
  if (pattern instanceof RegExp) return pattern.test(urlStr)
  return globToRegExp(pattern).test(urlStr)
}

function samePattern(a: RoutePattern, b: RoutePattern): boolean {
  if (a === b) return true
  if (a instanceof RegExp && b instanceof RegExp) return a.source === b.source && a.flags === b.flags
  return false
}

export class Locator {
  constructor(private readonly page: Page, readonly _steps: LocatorStep[]) {}

  locator(selector: string): Locator { return new Locator(this.page, [...this._steps, { kind: 'css', selector }]) }
  getByTestId(id: string): Locator { return new Locator(this.page, [...this._steps, { kind: 'testid', id }]) }
  getByRole(role: string, opts?: { name?: string | RegExp; exact?: boolean }): Locator {
    return new Locator(this.page, [...this._steps, { kind: 'role', role, name: opts?.name, exact: opts?.exact }])
  }
  getByText(text: string | RegExp, opts?: { exact?: boolean }): Locator {
    return new Locator(this.page, [...this._steps, { kind: 'text', text, exact: opts?.exact }])
  }
  first(): Locator { return this.nth(0) }
  nth(index: number): Locator { return new Locator(this.page, [...this._steps, { kind: 'nth', index }]) }
  filter(opts: { visible?: boolean; hasText?: string | RegExp; has?: Locator }): Locator {
    return new Locator(this.page, [...this._steps, { kind: 'filter', visible: opts.visible, hasText: opts.hasText, has: opts.has?._steps }])
  }

  async count(): Promise<number> { return this.page._evalSteps<number>(this._steps, `return els.length;`) }
  async isVisible(): Promise<boolean> {
    return this.page._evalSteps<boolean>(
      this._steps,
      `const el = els[0]; if (!el || !el.isConnected) return false;
      const st = window.getComputedStyle(el);
      if (!st || st.display === 'none' || st.visibility === 'hidden' || parseFloat(st.opacity) === 0) return false;
      const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0;`,
    )
  }
  async isDisabled(): Promise<boolean> {
    return this.page._evalSteps<boolean>(this._steps, `const el = els[0]; return !!el && (Boolean(el.disabled) || el.getAttribute('aria-disabled') === 'true');`)
  }
  async waitFor(opts?: { state?: 'attached' | 'detached' | 'visible' | 'hidden'; timeout?: number }): Promise<void> {
    const state = opts?.state ?? 'visible'
    const deadline = Date.now() + (opts?.timeout ?? DEFAULT_TIMEOUT_MS)
    while (Date.now() <= deadline) {
      const n = await this.count().catch(() => 0)
      if (state === 'attached' && n > 0) return
      if (state === 'detached' && n === 0) return
      if (state === 'visible' && n > 0 && (await this.isVisible().catch(() => false))) return
      if (state === 'hidden' && (n === 0 || !(await this.isVisible().catch(() => false)))) return
      await sleep(DEFAULT_POLL_MS)
    }
    throw new Error(`Locator.waitFor(${state}) timed out`)
  }
  async focus(): Promise<void> {
    await this.waitFor({ state: 'attached' })
    await this.page._evalSteps(this._steps, `const el = els[0]; if (el && el.focus) el.focus();`)
  }
  async click(opts?: { timeout?: number }): Promise<void> {
    await this.waitFor({ state: 'visible', timeout: opts?.timeout })
    await this.page._evalSteps(this._steps, `const el = els[0]; if (el && el.scrollIntoView) el.scrollIntoView({ block: 'center', inline: 'center' });`)
    const box = await this.page._evalSteps<{ x: number; y: number; width: number; height: number } | null>(
      this._steps,
      `const el = els[0]; if (!el) return null; const r = el.getBoundingClientRect(); return (r.width === 0 && r.height === 0) ? null : { x: r.x, y: r.y, width: r.width, height: r.height };`,
    )
    if (box) {
      const x = box.x + box.width / 2
      const y = box.y + box.height / 2
      await this.page._cdpSend('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y })
      await this.page._cdpSend('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', clickCount: 1 })
      await this.page._cdpSend('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', clickCount: 1 })
      return
    }
    await this.page._evalSteps(this._steps, `const el = els[0]; if (!el) throw new Error('Element not found'); el.click();`)
  }
  async fill(value: string): Promise<void> {
    await this.waitFor({ state: 'visible' })
    await this.page._evalSteps(
      this._steps,
      `const el = els[0]; if (!el) throw new Error('Element not found');
      el.focus();
      const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
      if (setter) setter.call(el, arg); else el.value = arg;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));`,
      value,
    )
  }
  async press(key: string): Promise<void> { await this.focus(); await this.page.keyboard.press(key) }
  async innerText(): Promise<string> { return this.page._evalSteps<string>(this._steps, `const el = els[0]; return el ? (el.innerText ?? el.textContent ?? '') : '';`) }
  async allInnerTexts(): Promise<string[]> { return this.page._evalSteps<string[]>(this._steps, `return els.map((e) => e.innerText ?? e.textContent ?? '');`) }
  async allTextContents(): Promise<string[]> { return this.page._evalSteps<string[]>(this._steps, `return els.map((e) => e.textContent ?? '');`) }
  async inputValue(): Promise<string> { return this.page._evalSteps<string>(this._steps, `const el = els[0]; return el && 'value' in el ? String(el.value ?? '') : '';`) }
  async getAttribute(name: string): Promise<string | null> { return this.page._evalSteps<string | null>(this._steps, `const el = els[0]; return el ? el.getAttribute(arg) : null;`, name) }
  async evaluate<R, Arg = unknown>(fn: (el: HTMLElement, arg: Arg) => R | Promise<R>, arg?: Arg): Promise<R> {
    return this.page._evalSteps<R>(this._steps, `const el = els[0]; if (!el) throw new Error('Element not found'); return (${fn.toString()})(el, arg);`, arg)
  }
  async evaluateAll<R, Arg = unknown>(fn: (els: Element[], arg: Arg) => R | Promise<R>, arg?: Arg): Promise<R> {
    return this.page._evalSteps<R>(this._steps, `return (${fn.toString()})(els, arg);`, arg)
  }
}

export class Keyboard {
  constructor(private readonly page: Page) {}
  async press(key: string): Promise<void> {
    const map: Record<string, { code: string; keyCode: number; text?: string }> = {
      Enter: { code: 'Enter', keyCode: 13, text: '\r' },
      Escape: { code: 'Escape', keyCode: 27 },
      Tab: { code: 'Tab', keyCode: 9 },
      ArrowDown: { code: 'ArrowDown', keyCode: 40 },
      ArrowUp: { code: 'ArrowUp', keyCode: 38 },
      ArrowLeft: { code: 'ArrowLeft', keyCode: 37 },
      ArrowRight: { code: 'ArrowRight', keyCode: 39 },
    }
    const spec = map[key] ?? { code: key, keyCode: key.length === 1 ? key.toUpperCase().charCodeAt(0) : 0, text: key.length === 1 ? key : undefined }
    await this.page._cdpSend('Input.dispatchKeyEvent', { type: 'keyDown', key, code: spec.code, windowsVirtualKeyCode: spec.keyCode, nativeVirtualKeyCode: spec.keyCode, ...(spec.text ? { text: spec.text } : {}) })
    await this.page._cdpSend('Input.dispatchKeyEvent', { type: 'keyUp', key, code: spec.code, windowsVirtualKeyCode: spec.keyCode, nativeVirtualKeyCode: spec.keyCode })
  }
  async type(text: string): Promise<void> { await this.page._cdpSend('Input.insertText', { text }) }
}

export class Page {
  readonly keyboard: Keyboard
  private readonly emitter = new EventEmitter()
  private readonly routes: { pattern: RoutePattern; handler: RouteHandler }[] = []
  private readonly requestsById = new Map<string, Request>()
  private readonly cleanups: (() => void)[] = []
  private fetchEnabled = false
  private currentUrl = 'about:blank'
  private deviceScaleFactor = 1
  private isMobile = false
  private inFlightRequests = 0
  private closed = false

  constructor(
    private readonly cdp: CdpTransport,
    private readonly sessionId: string | undefined,
    private readonly targetId: string | undefined,
  ) {
    this.keyboard = new Keyboard(this)
    this.bindEvents()
  }

  private bindEvents(): void {
    this.cleanups.push(
      this.cdp.onEvent('Network.requestWillBeSent', (params, sid) => {
        if (sid !== this.sessionId) return
        const requestId = String(params.requestId ?? '')
        const rawReq = (params.request ?? {}) as Record<string, unknown>
        const headers: Record<string, string> = {}
        for (const [k, v] of Object.entries((rawReq.headers ?? {}) as Record<string, unknown>)) headers[k.toLowerCase()] = String(v)
        const req = new Request(String(rawReq.url ?? ''), String(rawReq.method ?? 'GET'), headers, String(params.type ?? 'Other'))
        this.inFlightRequests += 1
        if (this.requestsById.size >= MAX_TRACKED_REQUESTS) {
          const oldest = this.requestsById.keys().next().value
          if (oldest !== undefined) this.requestsById.delete(oldest)
        }
        if (requestId) this.requestsById.set(requestId, req)
      }),
    )
    this.cleanups.push(
      this.cdp.onEvent('Network.responseReceived', (params, sid) => {
        if (sid !== this.sessionId) return
        const requestId = String(params.requestId ?? '')
        const rawResp = (params.response ?? {}) as Record<string, unknown>
        const headers: Record<string, string> = {}
        for (const [k, v] of Object.entries((rawResp.headers ?? {}) as Record<string, unknown>)) headers[k.toLowerCase()] = String(v)
        const req = this.requestsById.get(requestId) ?? new Request(String(rawResp.url ?? ''), 'GET', {}, String(params.type ?? 'Other'))
        const resp = new Response(String(rawResp.url ?? ''), Number(rawResp.status ?? 0), headers, req, async () => {
          const res = await this._cdpSend('Network.getResponseBody', { requestId }).catch(
            (): Record<string, unknown> => ({ body: '', base64Encoded: false }),
          )
          const body = String(res.body ?? '')
          return Boolean(res.base64Encoded) ? Buffer.from(body, 'base64').toString('utf8') : body
        })
        this.emitter.emit('response', resp)
      }),
    )
    const evict = (params: Record<string, unknown>, sid?: string) => {
      if (sid !== this.sessionId) return
      const requestId = String(params.requestId ?? '')
      if (requestId && this.requestsById.delete(requestId)) this.inFlightRequests = Math.max(0, this.inFlightRequests - 1)
    }
    this.cleanups.push(this.cdp.onEvent('Network.loadingFinished', evict))
    this.cleanups.push(this.cdp.onEvent('Network.loadingFailed', evict))
    this.cleanups.push(
      this.cdp.onEvent('Page.frameNavigated', (params, sid) => {
        if (sid !== this.sessionId) return
        const frame = (params.frame ?? {}) as Record<string, unknown>
        if (!frame.parentId && typeof frame.url === 'string') this.currentUrl = frame.url
      }),
    )
    this.cleanups.push(
      this.cdp.onEvent('Page.navigatedWithinDocument', (params, sid) => {
        if (sid !== this.sessionId) return
        if (typeof params.url === 'string') this.currentUrl = params.url
      }),
    )
    this.cleanups.push(
      this.cdp.onEvent('Fetch.requestPaused', (params, sid) => {
        if (sid !== this.sessionId) return
        void this.handlePaused(params)
      }),
    )
  }

  private async handlePaused(params: Record<string, unknown>): Promise<void> {
    const requestId = String(params.requestId ?? '')
    const rawReq = (params.request ?? {}) as Record<string, unknown>
    const url = String(rawReq.url ?? '')
    const headers: Record<string, string> = {}
    for (const [k, v] of Object.entries((rawReq.headers ?? {}) as Record<string, unknown>)) headers[k.toLowerCase()] = String(v)
    const route = new Route(this.cdp, this.sessionId, requestId, new Request(url, String(rawReq.method ?? 'GET'), headers))
    for (let i = this.routes.length - 1; i >= 0; i--) {
      if (!matchRoutePattern(this.routes[i].pattern, url)) continue
      try {
        await this.routes[i].handler(route)
        if (!route.handled) await route.abort('Aborted').catch(() => {})
      } catch {
        if (!route.handled) await route.abort('Aborted').catch(() => {})
      }
      return
    }
    await route.continue().catch(() => {})
  }

  async _init(opts: ContextOptions): Promise<void> {
    await this._cdpSend('Page.enable')
    await this._cdpSend('Runtime.enable')
    await this._cdpSend('DOM.enable')
    await this._cdpSend('Network.enable')
    this.deviceScaleFactor = opts.deviceScaleFactor ?? 1
    this.isMobile = Boolean(opts.isMobile)
    await this.setViewportSize(opts.viewport ?? { width: 1280, height: 720 }, { deviceScaleFactor: this.deviceScaleFactor, mobile: this.isMobile })
  }

  async _cdpSend(method: string, params: Record<string, unknown> = {}): Promise<Record<string, unknown>> {
    return this.cdp.send(method, params, this.sessionId)
  }

  _trackedRequestCount(): number { return this.requestsById.size }
  url(): string { return this.currentUrl }
  async content(): Promise<string> { return this.evaluate(() => document.documentElement.outerHTML) }

  async route(pattern: RoutePattern, handler: RouteHandler): Promise<void> {
    if (!this.fetchEnabled) {
      this.fetchEnabled = true
      await this._cdpSend('Fetch.enable', { patterns: [{ urlPattern: '*' }] })
    }
    this.routes.push({ pattern, handler })
  }

  async unroute(pattern: RoutePattern): Promise<void> {
    for (let i = this.routes.length - 1; i >= 0; i--) {
      if (samePattern(this.routes[i].pattern, pattern)) this.routes.splice(i, 1)
    }
  }

  async setViewportSize(size: ViewportSize, extra?: { deviceScaleFactor?: number; mobile?: boolean }): Promise<void> {
    if (extra?.deviceScaleFactor !== undefined) this.deviceScaleFactor = extra.deviceScaleFactor
    if (extra?.mobile !== undefined) this.isMobile = extra.mobile
    await this._cdpSend('Emulation.setDeviceMetricsOverride', {
      width: size.width,
      height: size.height,
      deviceScaleFactor: this.deviceScaleFactor,
      mobile: this.isMobile,
    })
  }

  async goto(url: string, opts?: { timeout?: number; waitUntil?: 'load' | 'domcontentloaded' | 'networkidle' }): Promise<Response> {
    const timeout = opts?.timeout ?? 30_000
    const eventName = opts?.waitUntil === 'domcontentloaded' ? 'Page.domContentEventFired' : 'Page.loadEventFired'
    let timer: ReturnType<typeof setTimeout> | undefined
    let off: (() => void) | undefined
    let navResp: Response | null = null
    const onResp = (r: Response) => { if (r.request().isNavigationRequest()) navResp = r }
    this.emitter.on('response', onResp)
    const loadPromise = new Promise<void>((resolve, reject) => {
      off = this.cdp.onEvent(eventName, (_p, sid) => { if (sid === this.sessionId) resolve() })
      timer = setTimeout(() => reject(new Error(`page.goto(${url}) timed out after ${timeout}ms`)), timeout)
    })
    loadPromise.catch(() => {})
    try {
      const nav = await this._cdpSend('Page.navigate', { url })
      if (typeof nav.errorText === 'string' && nav.errorText.length > 0) throw new Error(`page.goto(${url}) failed: ${nav.errorText}`)
      this.currentUrl = url
      await loadPromise
      if (opts?.waitUntil === 'networkidle') {
        const idleDeadline = Date.now() + Math.min(timeout, 10_000)
        let quiet = this.inFlightRequests === 0 ? Date.now() : 0
        while (Date.now() <= idleDeadline) {
          if (this.inFlightRequests === 0) {
            if (!quiet) quiet = Date.now()
            if (Date.now() - quiet >= 400) break
          } else { quiet = 0 }
          await sleep(DEFAULT_POLL_MS)
        }
      }
      return navResp ?? new Response(url, 200, {}, new Request(url, 'GET', {}, 'Document'), () => this.content())
    } finally {
      this.emitter.off('response', onResp)
      if (timer !== undefined) clearTimeout(timer)
      if (off) off()
    }
  }

  async reload(opts?: { timeout?: number; waitUntil?: 'load' | 'networkidle' }): Promise<void> {
    const timeout = opts?.timeout ?? 30_000
    let timer: ReturnType<typeof setTimeout> | undefined
    let off: (() => void) | undefined
    const loadPromise = new Promise<void>((resolve, reject) => {
      off = this.cdp.onEvent('Page.loadEventFired', (_p, sid) => { if (sid === this.sessionId) resolve() })
      timer = setTimeout(() => reject(new Error(`page.reload() timed out after ${timeout}ms`)), timeout)
    })
    loadPromise.catch(() => {})
    try {
      await this._cdpSend('Page.reload', {})
      await loadPromise
      if (opts?.waitUntil === 'networkidle') await sleep(300)
    } finally {
      if (timer !== undefined) clearTimeout(timer)
      if (off) off()
    }
  }

  async waitForURL(pattern: RoutePattern, opts?: { timeout?: number }): Promise<void> {
    const deadline = Date.now() + (opts?.timeout ?? DEFAULT_TIMEOUT_MS)
    while (Date.now() <= deadline) {
      const href = await this.evaluate(() => window.location.href).catch(() => this.currentUrl)
      this.currentUrl = href
      if (matchRoutePattern(pattern, href)) return
      await sleep(DEFAULT_POLL_MS)
    }
    throw new Error(`page.waitForURL timed out (current: ${this.currentUrl})`)
  }

  async waitForSelector(selector: string, opts?: { timeout?: number }): Promise<void> {
    await this.locator(selector).first().waitFor({ state: 'visible', timeout: opts?.timeout })
  }

  async waitForFunction(fn: ((...args: any[]) => unknown) | string, arg?: unknown, opts?: { timeout?: number }): Promise<void> {
    const deadline = Date.now() + (opts?.timeout ?? DEFAULT_TIMEOUT_MS)
    const expr = typeof fn === 'string' ? `Boolean(${fn})` : `Boolean((${fn.toString()})(${arg === undefined ? 'undefined' : JSON.stringify(arg)}))`
    while (Date.now() <= deadline) {
      if (await this.evaluate<boolean>(expr).catch(() => false)) return
      await sleep(DEFAULT_POLL_MS)
    }
    throw new Error('page.waitForFunction timed out')
  }

  locator(selector: string): Locator { return new Locator(this, [{ kind: 'css', selector }]) }
  getByTestId(id: string): Locator { return new Locator(this, [{ kind: 'testid', id }]) }
  getByRole(role: string, opts?: { name?: string | RegExp; exact?: boolean }): Locator {
    return new Locator(this, [{ kind: 'role', role, name: opts?.name, exact: opts?.exact }])
  }
  getByText(text: string | RegExp, opts?: { exact?: boolean }): Locator {
    return new Locator(this, [{ kind: 'text', text, exact: opts?.exact }])
  }

  async evaluate<R, Arg = unknown>(fn: ((arg: Arg) => R | Promise<R>) | string, arg?: Arg): Promise<R> {
    const expression = typeof fn === 'string' ? fn : `(${fn.toString()})(${arg === undefined ? 'undefined' : JSON.stringify(arg)})`
    const res = await this._cdpSend('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
    if (res.exceptionDetails) {
      const desc = ((res.exceptionDetails as Record<string, unknown>).exception as Record<string, unknown> | undefined)?.description
      throw new Error(String(desc ?? 'Runtime.evaluate exception'))
    }
    return ((res.result ?? {}) as { value?: R }).value as R
  }

  async screenshot(opts?: { path?: string; fullPage?: boolean }): Promise<Buffer> {
    const res = await this._cdpSend('Page.captureScreenshot', { format: 'png', ...(opts?.fullPage ? { captureBeyondViewport: true } : {}) })
    const buf = Buffer.from(String(res.data ?? ''), 'base64')
    if (opts?.path) { mkdirSync(dirname(opts.path), { recursive: true }); writeFileSync(opts.path, buf) }
    return buf
  }

  async _evalSteps<R>(steps: LocatorStep[], body: string, arg?: unknown): Promise<R> {
    const expression = `(() => {
      ${RESOLVE_ELEMENTS_FN}
      const els = __resolveSteps(document, ${JSON.stringify(serializeSteps(steps))});
      const arg = ${arg === undefined ? 'undefined' : JSON.stringify(arg)};
      ${body}
    })()`
    return this.evaluate<R>(expression)
  }

  async close(): Promise<void> {
    if (this.closed) return
    this.closed = true
    for (const off of this.cleanups.splice(0)) off()
    this.routes.length = 0
    this.requestsById.clear()
    this.emitter.removeAllListeners()
    if (this.targetId) await this.cdp.send('Target.closeTarget', { targetId: this.targetId }).catch(() => {})
  }
}

export class BrowserContext {
  private readonly pages = new Set<Page>()
  private readonly pendingCookies: CookieInput[] = []
  private closed = false
  constructor(private readonly cdp: CdpTransport, private readonly browserContextId: string | undefined, private readonly opts: ContextOptions) {}
  async addCookies(cookies: CookieInput[]): Promise<void> {
    this.pendingCookies.push(...cookies)
    for (const p of this.pages) await p._cdpSend('Network.setCookies', { cookies })
  }
  async newPage(): Promise<Page> {
    const params: Record<string, unknown> = { url: 'about:blank' }
    if (this.browserContextId) params.browserContextId = this.browserContextId
    const created = await this.cdp.send('Target.createTarget', params)
    const targetId = String(created.targetId ?? '')
    const attached = await this.cdp.send('Target.attachToTarget', { targetId, flatten: true })
    const sessionId = String(attached.sessionId ?? '')
    const page = new Page(this.cdp, sessionId, targetId)
    await page._init(this.opts)
    this.pages.add(page)
    if (this.pendingCookies.length > 0) await page._cdpSend('Network.setCookies', { cookies: this.pendingCookies }).catch(() => {})
    return page
  }
  async close(): Promise<void> {
    if (this.closed) return
    this.closed = true
    for (const p of [...this.pages]) { this.pages.delete(p); await p.close().catch(() => {}) }
    if (this.browserContextId) await this.cdp.send('Target.disposeBrowserContext', { browserContextId: this.browserContextId }).catch(() => {})
  }
}

export class Browser {
  private readonly contexts = new Set<BrowserContext>()
  private closed = false
  constructor(private readonly cdp: BunCdpClient, private readonly proc: ChildProcess, private readonly profileDir: string) {}
  async newContext(opts: ContextOptions = {}): Promise<BrowserContext> {
    let browserContextId: string | undefined
    try {
      const res = await this.cdp.send('Target.createBrowserContext', { disposeOnDetach: true })
      if (typeof res.browserContextId === 'string') browserContextId = res.browserContextId
    } catch { browserContextId = undefined }
    const ctx = new BrowserContext(this.cdp, browserContextId, opts)
    this.contexts.add(ctx)
    return ctx
  }
  async newPage(opts: ContextOptions = {}): Promise<Page> {
    const ctx = await this.newContext(opts)
    return ctx.newPage()
  }
  async close(): Promise<void> {
    if (this.closed) return
    this.closed = true
    try {
      for (const ctx of [...this.contexts]) { this.contexts.delete(ctx); await ctx.close().catch(() => {}) }
      await this.cdp.close().catch(() => {})
    } finally {
      await terminateProcess(this.proc)
      rmSync(this.profileDir, { recursive: true, force: true })
    }
  }
}

async function terminateProcess(proc: ChildProcess): Promise<void> {
  if (proc.exitCode !== null || proc.killed) return
  await new Promise<void>((resolve) => {
    let done = false
    const finish = () => { if (done) return; done = true; clearTimeout(killTimer); resolve() }
    proc.once('exit', finish)
    try { proc.kill('SIGTERM') } catch { finish(); return }
    const killTimer = setTimeout(() => { try { proc.kill('SIGKILL') } catch {} finish() }, 2000)
  })
}

export async function launchBrowser(opts: LaunchOptions = {}): Promise<Browser> {
  const {
    buildEngineArgs,
    findChromeExecutable,
    findFreePort,
    getCdpVersion,
  } = await import('@hanzo/browser')
  const executable = findChromeExecutable(opts.executablePath || process.env.CHROMIUM_PATH || process.env.CHROME)
  if (!executable) throw new Error('@hanzo/browser could not find a Chromium/Chrome executable on this machine')
  const port = await findFreePort()
  const profileDir = mkdtempSync(join(tmpdir(), 'hanzo-browser-commerce-'))
  const args = [...buildEngineArgs({ port, headless: opts.headless !== false, userDataDir: profileDir }), ...(opts.args ?? [])]
  const proc = spawn(executable, args, { stdio: ['ignore', 'ignore', 'ignore'] })
  const cdp = new BunCdpClient()
  try {
    const deadline = Date.now() + 15_000
    let wsUrl = ''
    while (Date.now() < deadline) {
      if (proc.exitCode !== null) throw new Error(`Chromium exited prematurely with code ${proc.exitCode}`)
      try {
        const version = await getCdpVersion(`http://127.0.0.1:${port}`)
        if (version?.webSocketDebuggerUrl) { wsUrl = version.webSocketDebuggerUrl; break }
      } catch {}
      await sleep(100)
    }
    if (!wsUrl) throw new Error(`Timed out waiting for Chromium CDP on port ${port}`)
    await cdp.connect(wsUrl)
    return new Browser(cdp, proc, profileDir)
  } catch (err) {
    await cdp.close().catch(() => {})
    await terminateProcess(proc)
    rmSync(profileDir, { recursive: true, force: true })
    throw err
  }
}

export const chromium = { launch: (opts?: LaunchOptions) => launchBrowser(opts) }

export function _createHarnessPageForTest(cdp: CdpTransport, sessionId = 'test-session'): Page {
  return new Page(cdp, sessionId, undefined)
}

function sleep(ms: number): Promise<void> { return new Promise((resolve) => setTimeout(resolve, ms)) }
