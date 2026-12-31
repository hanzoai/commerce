// Writes dist/sitemap.xml and dist/robots.txt from the live catalogue.
// Configuration is the storefront's own environment (see src/lib/seo.ts); with no
// STORE_SITE_URL there is no origin to put in a sitemap, so nothing is written.
// A catalogue that cannot be read fails the build: an empty or stale sitemap is worse than none.
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { brotliCompressSync, gzipSync } from "node:zlib"
import { resolveCommerceApiUrl, resolveDefaultRegion, resolvePublishableKey } from "../src/lib/config-url.ts"
import { indexable } from "../src/lib/seo.ts"
import { buildRobots, buildSitemap, CLOSED_ROBOTS, sitemapEntries } from "../src/lib/sitemap.ts"

const env = process.env
const dist = process.argv[2] ?? "dist"
if (!indexable(env)) {
  writeFileSync(join(dist, "robots.txt"), CLOSED_ROBOTS)
  console.log("seo: STORE_INDEXABLE is not true; robots.txt disallows everything, no sitemap.xml")
  process.exit(0)
}
const site = env.STORE_SITE_URL?.trim().replace(/\/+$/, "")
// A live shop with no address cannot name its pages: stop, rather than ship one half open.
if (!site) throw new Error("seo: STORE_INDEXABLE is true and STORE_SITE_URL is not set")

const api = new URL(resolveCommerceApiUrl(env), site).toString().replace(/\/+$/, "")
const key = resolvePublishableKey(env)
const LIMIT = 100

async function all(path, field) {
  const items = []
  for (let offset = 0; ; offset += LIMIT) {
    const res = await fetch(`${api}${path}?limit=${LIMIT}&offset=${offset}`, {
      headers: key ? { "x-publishable-api-key": key } : {},
      signal: AbortSignal.timeout(30000),
    })
    if (!res.ok) throw new Error(`${path} answered ${res.status}`)
    const body = await res.json()
    const page = body[field]
    if (!Array.isArray(page) || typeof body.count !== "number") throw new Error(`${path}: unexpected shape`)
    items.push(...page)
    if (!page.length || items.length >= body.count) return items
  }
}

const catalog = {
  products: await all("/store/products", "products"),
  collections: await all("/store/collections", "collections"),
}
if (!catalog.products.length) throw new Error("catalogue has no products; refusing to write an empty sitemap")

const entries = sitemapEntries({ siteOrigin: site, region: resolveDefaultRegion(env), env, catalog })
writeFileSync(join(dist, "sitemap.xml"), buildSitemap(entries))
writeFileSync(join(dist, "robots.txt"), buildRobots(site))
console.log(`seo: ${entries.length} URLs from ${catalog.products.length} products and ${catalog.collections.length} collections`)

// The built page is closed until here: a crawler may never run the script that
// would reopen it. The precompressed copies are what is served, so they are
// written again from the same text.
const page = join(dist, "index.html")
const tag = /[ \t]*<meta name="robots" content="noindex, follow" \/>\n?/
const html = readFileSync(page, "utf8")
if (!tag.test(html)) throw new Error("seo: the built page has no noindex tag to remove")
const open = html.replace(tag, "")
writeFileSync(page, open)
for (const [ext, pack] of [[".gz", gzipSync], [".br", brotliCompressSync]]) {
  if (existsSync(page + ext)) writeFileSync(page + ext, pack(open))
}
