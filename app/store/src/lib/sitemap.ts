import { resolveSeo } from "./seo.ts"
import type { RuntimeEnv } from "./runtime-env.ts"

/** sitemaps.org limit; a shop larger than this needs a sitemap index, which is not built until needed. */
export const MAX_URLS = 50000

export type Entry = { loc: string; lastmod?: string }

const esc = (s: string) =>
  s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;")

const day = (iso?: string) => (iso && /^\d{4}-\d{2}-\d{2}/.test(iso) ? iso.slice(0, 10) : undefined)

export const buildSitemap = (entries: Entry[]): string => {
  if (entries.length > MAX_URLS) {
    throw new Error(`sitemap has ${entries.length} URLs; the limit is ${MAX_URLS}`)
  }
  const body = entries
    .map((e) => {
      const m = day(e.lastmod)
      return `<url><loc>${esc(e.loc)}</loc>${m ? `<lastmod>${m}</lastmod>` : ""}</url>`
    })
    .join("\n")
  return `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n${body}\n</urlset>\n`
}

/** A shop not marked indexable is closed to every crawler. */
export const CLOSED_ROBOTS = "User-agent: *\nDisallow: /\n"

export const buildRobots = (siteOrigin: string): string =>
  [
    "User-agent: *",
    "Allow: /",
    ...["cart", "checkout", "account", "order"].flatMap((p) => [`Disallow: /${p}`, `Disallow: /*/${p}`]),
    `Sitemap: ${siteOrigin}/sitemap.xml`,
    "",
  ].join("\n")

export type Catalog = {
  products: { handle: string; updated_at?: string; metadata?: Record<string, unknown> | null }[]
  collections: { handle: string; updated_at?: string }[]
}

/**
 * Only pages that resolve to a canonical URL are listed, through the same
 * decision the page itself makes, so the sitemap and the page head cannot
 * disagree. A noindex page is never listed.
 */
export const sitemapEntries = ({
  siteOrigin,
  region,
  env,
  catalog,
}: {
  siteOrigin: string
  region: string
  env: RuntimeEnv
  catalog: Catalog
}): Entry[] => {
  const out: Entry[] = []
  const add = (path: string, lastmod?: string, meta?: Record<string, unknown> | null) => {
    const seo = resolveSeo({ pathname: path, selfOrigin: siteOrigin, env, productMeta: meta })
    if ("canonical" in seo) out.push({ loc: `${siteOrigin}${path}`, lastmod })
  }
  add(`/${region}`)
  add(`/${region}/store`)
  for (const c of catalog.collections) add(`/${region}/collections/${encodeURIComponent(c.handle)}`, c.updated_at)
  for (const p of catalog.products) add(`/${region}/products/${encodeURIComponent(p.handle)}`, p.updated_at, p.metadata)
  return out
}
