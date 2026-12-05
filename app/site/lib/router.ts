import { useMemo, useSyncExternalStore } from "react"

export type Move = "push" | "replace" | "stay" | "leave"

export function internal(href: string): boolean {
  return href.startsWith("/") && !href.startsWith("//")
}

export function normalizePath(pathname: string): string {
  const clean = (pathname || "/").split(/[?#]/)[0] || "/"
  if (clean.length > 1 && clean.endsWith("/")) {
    return clean.replace(/\/+$/, "") || "/"
  }
  return clean.startsWith("/") ? clean : `/${clean}`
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
let historyPatched = false

function notifyAll() {
  for (const fn of listeners) fn()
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

export function navigate(
  href: string,
  kind: "push" | "replace" = "push",
  scroll = true,
): void {
  if (typeof window === "undefined") return
  ensureHistoryPatched()

  // Same-page hash navigation
  if (href.startsWith("#")) {
    window.history.pushState(null, "", `${window.location.pathname}${window.location.search}${href}`)
    const target = document.getElementById(href.slice(1))
    target?.scrollIntoView()
    return
  }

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
    case "push": {
      window.history.pushState(null, "", href)
      const hashIdx = href.indexOf("#")
      if (hashIdx >= 0) {
        const id = href.slice(hashIdx + 1)
        requestAnimationFrame(() => document.getElementById(id)?.scrollIntoView())
      } else if (scroll) {
        window.scrollTo(0, 0)
      }
      return
    }
  }
}

export function usePathname(): string {
  return useSyncExternalStore(
    subscribe,
    () => (typeof window !== "undefined" ? normalizePath(window.location.pathname) : "/"),
    () => "/",
  )
}

export function useSearchParams(): URLSearchParams {
  const search = useSyncExternalStore(
    subscribe,
    () => (typeof window !== "undefined" ? window.location.search : ""),
    () => "",
  )
  return useMemo(() => new URLSearchParams(search), [search])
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
      refresh: () => notifyAll(),
      prefetch: () => {},
    }
  }, [])
}
