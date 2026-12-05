import { useMemo, useSyncExternalStore } from 'react'
import { BASE_PATH } from './basepath.ts'

export type Move = 'push' | 'replace' | 'stay' | 'leave'

export function internal(href: string): boolean {
  return href.startsWith('/') && !href.startsWith('//')
}

/** Strip BASE_PATH and trailing slash (except root `/`) from a browser pathname. */
export function stripBase(pathname: string, base: string = BASE_PATH): string {
  let p = pathname || '/'
  if (base && (p === base || p.startsWith(`${base}/`))) {
    p = p.slice(base.length) || '/'
  }
  if (p.length > 1 && p.endsWith('/')) {
    p = p.replace(/\/+$/, '') || '/'
  }
  return p.startsWith('/') ? p : `/${p}`
}

/** Prepend BASE_PATH to an internal app-relative href unless already prefixed. */
export function withBase(href: string, base: string = BASE_PATH): string {
  if (!internal(href)) return href
  if (!base) return href
  const match = /^([^?#]*)(.*)$/.exec(href)
  const rawPath = match ? match[1] : href
  const suffix = match ? match[2] : ''
  if (rawPath === base || rawPath.startsWith(`${base}/`)) {
    return `${rawPath}${suffix}`
  }
  const normalized = rawPath === '/' ? '/' : rawPath
  return `${base}${normalized}${suffix}`
}

export function move(href: string, at: string, kind: 'push' | 'replace'): Move {
  if (!internal(href)) return 'leave'
  const target = withBase(href)
  if (kind === 'push' && target === at) return 'stay'
  return kind
}

function at(): string {
  const { pathname, search, hash } = window.location
  return `${pathname}${search}${hash}`
}

const listeners = new Set<() => void>()
let historyPatched = false

function notifyAll() {
  for (const fn of listeners) fn()
}

function ensureHistoryPatched() {
  if (historyPatched || typeof window === 'undefined') return
  historyPatched = true
  const origPush = window.history.pushState.bind(window.history)
  const origReplace = window.history.replaceState.bind(window.history)
  window.history.pushState = function (...args) {
    origPush(...args)
    notifyAll()
  }
  window.history.replaceState = function (...args) {
    origReplace(...args)
    notifyAll()
  }
  window.addEventListener('popstate', notifyAll)
}

function subscribe(listener: () => void): () => void {
  ensureHistoryPatched()
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

export function navigate(
  href: string,
  kind: 'push' | 'replace' = 'push',
  scroll = true,
): void {
  if (typeof window === 'undefined') return
  ensureHistoryPatched()
  switch (move(href, at(), kind)) {
    case 'leave':
      if (kind === 'replace') window.location.replace(href)
      else window.location.assign(href)
      return
    case 'stay':
      return
    case 'replace':
      window.history.replaceState(null, '', withBase(href))
      if (scroll) window.scrollTo(0, 0)
      return
    case 'push':
      window.history.pushState(null, '', withBase(href))
      if (scroll) window.scrollTo(0, 0)
      return
  }
}

export function usePathname(): string {
  return useSyncExternalStore(
    subscribe,
    () => (typeof window !== 'undefined' ? stripBase(window.location.pathname) : '/'),
    () => '/',
  )
}

export function useSearchParams(): URLSearchParams {
  const search = useSyncExternalStore(
    subscribe,
    () => (typeof window !== 'undefined' ? window.location.search : ''),
    () => '',
  )
  return useMemo(() => new URLSearchParams(search), [search])
}

export function useRouter() {
  return useMemo(() => {
    ensureHistoryPatched()
    return {
      push: (href: string, opts?: { scroll?: boolean }) =>
        navigate(href, 'push', opts?.scroll !== false),
      replace: (href: string, opts?: { scroll?: boolean }) =>
        navigate(href, 'replace', opts?.scroll !== false),
      back: () => {
        if (typeof window !== 'undefined') window.history.back()
      },
      forward: () => {
        if (typeof window !== 'undefined') window.history.forward()
      },
      refresh: () => notifyAll(),
      prefetch: () => {},
    }
  }, [])
}
