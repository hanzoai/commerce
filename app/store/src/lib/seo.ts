import type { RuntimeEnv } from "./runtime-env.ts"

/**
 * Search-engine identity of a page. A storefront is indexed only when its
 * configuration says the shop is live: until then robots.txt disallows
 * everything and every page is noindex. A storefront that is a second front for a
 * shop whose canonical site lives elsewhere must not compete with it: every
 * page either points at its counterpart there (rel=canonical) or asks not to be
 * indexed. Nothing is guessed; a page with no configured counterpart is noindex.
 *
 *   STORE_INDEXABLE             "true" once the shop is live and may be indexed
 *   STORE_SITE_URL              origin this deployment is served from (sitemap, self-canonical)
 *   STORE_CANONICAL_ORIGIN      origin of the canonical shop; unset = this site is canonical
 *   STORE_CANONICAL_ROUTES      JSON [{"from":"/collections/:handle","to":"/collections/:handle"}]
 *                               path here (country prefix removed) -> path on the canonical origin
 *   STORE_CANONICAL_PRODUCT_KEY product metadata key holding the product's canonical URL; a
 *                               product without it, or on another origin, is noindex
 *
 * Cart, checkout, account and order pages are never indexed.
 */

export type Seo = { canonical: string } | { noindex: true }

export type CanonicalRoute = { from: string; to: string }

const NOINDEX: Seo = { noindex: true }
const PRIVATE = new Set(["cart", "checkout", "account", "order"])
const COUNTRY = /^[a-z]{2}$/

const isRoute = (v: unknown): v is CanonicalRoute =>
  !!v &&
  typeof (v as CanonicalRoute).from === "string" &&
  typeof (v as CanonicalRoute).to === "string" &&
  (v as CanonicalRoute).from.startsWith("/") &&
  (v as CanonicalRoute).to.startsWith("/")

/** A malformed value is ignored, not guessed at: no routes. */
export const parseRoutes = (raw: string | undefined): CanonicalRoute[] => {
  if (!raw) return []
  try {
    const v: unknown = JSON.parse(raw)
    return Array.isArray(v) && v.every(isRoute) ? v : []
  } catch {
    return []
  }
}

const segments = (path: string) => path.split("/").filter(Boolean)

/** The path as the shop sees it: without the country prefix. */
export const shopSegments = (pathname: string): string[] => {
  const segs = segments(pathname)
  return segs.length && COUNTRY.test(segs[0].toLowerCase()) ? segs.slice(1) : segs
}

const match = (pattern: string, segs: string[]): Record<string, string> | null => {
  const want = segments(pattern)
  if (want.length !== segs.length) return null
  const params: Record<string, string> = {}
  for (let i = 0; i < want.length; i++) {
    if (want[i].startsWith(":")) params[want[i].slice(1)] = segs[i]
    else if (want[i] !== segs[i]) return null
  }
  return params
}

const fill = (template: string, params: Record<string, string>) =>
  template.replace(/:(\w+)/g, (_, k: string) => encodeURIComponent(decodeURIComponent(params[k] ?? "")))

const origin = (raw: string | undefined): string | null => {
  const v = raw?.trim()
  if (!v) return null
  try {
    const u = new URL(v)
    return u.protocol === "https:" || u.protocol === "http:" ? u.origin : null
  } catch {
    return null
  }
}

export type SeoInput = {
  pathname: string
  /** where this page is served from; used only when this site is canonical */
  selfOrigin: string
  env: RuntimeEnv
  /** metadata of the product shown, for a product page */
  productMeta?: Record<string, unknown> | null
}

export const indexable = (env: RuntimeEnv): boolean => env.STORE_INDEXABLE?.trim() === "true"

export const resolveSeo = ({ pathname, selfOrigin, env, productMeta }: SeoInput): Seo => {
  const segs = shopSegments(pathname)
  if (!indexable(env) || (segs.length && PRIVATE.has(segs[0]))) return NOINDEX

  const configured = env.STORE_CANONICAL_ORIGIN?.trim()
  if (!configured) {
    const self = origin(env.STORE_SITE_URL) ?? selfOrigin
    return { canonical: `${self}${pathname === "/" ? "/" : pathname.replace(/\/+$/, "")}` }
  }
  const canon = origin(configured)
  if (!canon) return NOINDEX

  const key = env.STORE_CANONICAL_PRODUCT_KEY?.trim()
  if (key && segs.length === 2 && segs[0] === "products") {
    const url = productMeta?.[key]
    if (typeof url !== "string") return NOINDEX
    try {
      const u = new URL(url)
      return u.origin === canon ? { canonical: `${u.origin}${u.pathname}` } : NOINDEX
    } catch {
      return NOINDEX
    }
  }

  for (const route of parseRoutes(env.STORE_CANONICAL_ROUTES)) {
    const params = match(route.from, segs)
    if (params) return { canonical: `${canon}${fill(route.to, params)}` }
  }
  return NOINDEX
}

/** Writes the decision into the document head, replacing the previous page's. */
export const applySeo = (doc: Document, seo: Seo): void => {
  const head = doc.head
  let link = head.querySelector<HTMLLinkElement>('link[rel="canonical"]')
  let robots = head.querySelector<HTMLMetaElement>('meta[name="robots"]')
  if ("canonical" in seo) {
    if (!link) {
      link = doc.createElement("link")
      link.rel = "canonical"
      head.appendChild(link)
    }
    link.href = seo.canonical
    robots?.remove()
    return
  }
  link?.remove()
  if (!robots) {
    robots = doc.createElement("meta")
    robots.name = "robots"
    head.appendChild(robots)
  }
  robots.content = "noindex, follow"
}
