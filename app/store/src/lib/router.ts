import React, { createContext, useContext, useMemo, useSyncExternalStore } from "react"

export type Move = "push" | "replace" | "stay" | "leave"

export function internal(href: string): boolean {
  return href.startsWith("/") && !href.startsWith("//")
}

export function move(href: string, at: string, kind: "push" | "replace"): Move {
  if (!internal(href)) return "leave"
  if (kind === "push" && href === at) return "stay"
  return kind
}

function at(): string {
  const { pathname, search, hash } = window.location
  return `${pathname}${search}${hash}`
}

const listeners = new Set<() => void>()
const refreshListeners = new Set<() => void>()
let refreshVersion = 0
let historyPatched = false

function notifyAll() {
  for (const fn of listeners) fn()
}

function notifyRefresh() {
  refreshVersion += 1
  for (const fn of refreshListeners) fn()
  notifyAll()
}

function ensureHistoryPatched() {
  if (historyPatched || typeof window === "undefined") return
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
  window.addEventListener("popstate", notifyAll)
}

function subscribe(listener: () => void): () => void {
  ensureHistoryPatched()
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

function subscribeRefresh(listener: () => void): () => void {
  refreshListeners.add(listener)
  return () => {
    refreshListeners.delete(listener)
  }
}

export function navigate(
  href: string,
  kind: "push" | "replace" = "push",
  scroll = true
): void {
  if (typeof window === "undefined") return
  ensureHistoryPatched()
  switch (move(href, at(), kind)) {
    case "leave":
      if (kind === "replace") window.location.replace(href)
      else window.location.assign(href)
      return
    case "stay":
      return
    case "replace":
      window.history.replaceState(null, "", href)
      if (scroll) window.scrollTo(0, 0)
      return
    case "push":
      window.history.pushState(null, "", href)
      if (scroll) window.scrollTo(0, 0)
      return
  }
}

export function redirect(url: string): void {
  navigate(url, "replace", true)
}

export function usePathname(): string {
  return useSyncExternalStore(
    subscribe,
    () => (typeof window !== "undefined" ? window.location.pathname || "/" : "/"),
    () => "/"
  )
}

export function useSearchParams(): URLSearchParams {
  const search = useSyncExternalStore(
    subscribe,
    () => (typeof window !== "undefined" ? window.location.search : ""),
    () => ""
  )
  return useMemo(() => new URLSearchParams(search), [search])
}

export function useRefreshVersion(): number {
  return useSyncExternalStore(
    subscribeRefresh,
    () => refreshVersion,
    () => 0
  )
}

export type RouteParams = Record<string, string | string[] | undefined>

export const RouteParamsContext = createContext<RouteParams>({})

export function RouteParamsProvider({
  params,
  children,
}: {
  params: RouteParams
  children: React.ReactNode
}) {
  return React.createElement(RouteParamsContext.Provider, { value: params }, children)
}

export function useParams<T extends RouteParams = RouteParams>(): T {
  const ctx = useContext(RouteParamsContext)
  const pathname = usePathname()
  return useMemo(() => {
    if (ctx && Object.keys(ctx).length > 0) return ctx as T
    const first = pathname.split("/").filter(Boolean)[0]
    return (first ? { countryCode: first } : {}) as T
  }, [ctx, pathname])
}

export function useRouter() {
  return useMemo(() => {
    ensureHistoryPatched()
    return {
      push: (href: string, opts?: { scroll?: boolean }) =>
        navigate(href, "push", opts?.scroll !== false),
      replace: (href: string, opts?: { scroll?: boolean }) =>
        navigate(href, "replace", opts?.scroll !== false),
      back: () => {
        if (typeof window !== "undefined") window.history.back()
      },
      forward: () => {
        if (typeof window !== "undefined") window.history.forward()
      },
      refresh: () => notifyRefresh(),
      prefetch: () => {},
    }
  }, [])
}
