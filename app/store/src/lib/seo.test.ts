import { test } from "node:test"
import { readFileSync } from "node:fs"
import assert from "node:assert/strict"

import { applySeo, parseRoutes, resolveSeo } from "./seo.ts"
import { buildRobots, buildSitemap, CLOSED_ROBOTS, MAX_URLS, sitemapEntries } from "./sitemap.ts"

const SELF = "https://shop.example"
const ROUTES = JSON.stringify([
  { from: "/", to: "/" },
  { from: "/collections/:handle", to: "/collections/:handle" },
  { from: "/products/:handle", to: "/products/:handle" },
])
const live = { STORE_INDEXABLE: "true" }
const shadow = {
  ...live,
  STORE_SITE_URL: SELF,
  STORE_CANONICAL_ORIGIN: "https://canon.example/",
  STORE_CANONICAL_ROUTES: ROUTES,
}
const seo = (pathname: string, env: Record<string, string> = shadow, productMeta?: Record<string, unknown>) =>
  resolveSeo({ pathname, selfOrigin: SELF, env, productMeta })

test("with no canonical origin the site is canonical to itself, query and trailing slash removed", () => {
  assert.deepEqual(seo("/ie/store/", live), { canonical: `${SELF}/ie/store` })
  assert.deepEqual(seo("/", { ...live, STORE_SITE_URL: "https://x.example/" }), { canonical: "https://x.example/" })
})

test("a page with a counterpart points at the canonical origin, without the country prefix", () => {
  assert.deepEqual(seo("/ie"), { canonical: "https://canon.example/" })
  assert.deepEqual(seo("/ie/collections/spoilers"), { canonical: "https://canon.example/collections/spoilers" })
  assert.deepEqual(seo("/ie/products/a-b"), { canonical: "https://canon.example/products/a-b" })
})

test("a page with no configured counterpart is noindex", () => {
  for (const p of ["/ie/store", "/ie/garage", "/ie/garage/build", "/ie/categories/x/y", "/ie/collections"]) {
    assert.deepEqual(seo(p), { noindex: true }, p)
  }
})

test("cart, checkout, account and order are noindex whether or not this site is canonical", () => {
  for (const env of [shadow, live]) {
    for (const p of ["/ie/cart", "/ie/checkout", "/ie/account/orders", "/ie/order/o_1/confirmed"]) {
      assert.deepEqual(seo(p, env), { noindex: true }, p)
    }
  }
})

test("a canonical origin with no routes, or an unparsable one, makes everything noindex", () => {
  assert.deepEqual(seo("/ie", { ...live, STORE_CANONICAL_ORIGIN: "https://canon.example" }), { noindex: true })
  assert.deepEqual(seo("/ie", { ...shadow, STORE_CANONICAL_ORIGIN: "not a url" }), { noindex: true })
  assert.deepEqual(seo("/ie", { ...shadow, STORE_CANONICAL_ORIGIN: "javascript:alert(1)" }), { noindex: true })
})

test("malformed routes are ignored, not guessed", () => {
  for (const raw of ["{nope", '"x"', '[{"from":"products"}]', '[{"from":"/a","to":"b"}]', undefined]) {
    assert.deepEqual(parseRoutes(raw), [])
  }
})

test("a product uses its own canonical URL from metadata, only on the canonical origin", () => {
  const env = { ...shadow, STORE_CANONICAL_PRODUCT_KEY: "source_url" }
  const path = "/ie/products/p"
  assert.deepEqual(seo(path, env, { source_url: "https://canon.example/products/p?x=1" }), {
    canonical: "https://canon.example/products/p",
  })
  assert.deepEqual(seo(path, env, { source_url: "https://other.example/products/p" }), { noindex: true })
  assert.deepEqual(seo(path, env, { source_url: 5 }), { noindex: true })
  assert.deepEqual(seo(path, env, {}), { noindex: true })
  assert.deepEqual(seo(path, env, undefined), { noindex: true })
})

test("applySeo swaps canonical and robots in the head and never leaves both", () => {
  const els: Record<string, any> = {}
  const mk = (tag: string) => ({ tag, removed: false, remove() { this.removed = true; delete els[this.tag] } })
  const head = {
    querySelector: (sel: string) => els[sel.startsWith("link") ? "link" : "meta"] ?? null,
    appendChild: (el: any) => { els[el.tag] = el },
  }
  const doc = { head, createElement: (tag: string) => mk(tag) } as unknown as Document
  applySeo(doc, { noindex: true })
  assert.equal(els.meta.content, "noindex, follow")
  assert.equal(els.link, undefined)
  applySeo(doc, { canonical: "https://canon.example/" })
  assert.equal(els.link.href, "https://canon.example/")
  assert.equal(els.meta, undefined)
  applySeo(doc, { noindex: true })
  assert.equal(els.link, undefined)
  assert.equal(els.meta.content, "noindex, follow")
})

const catalog = {
  products: [
    { handle: "a", updated_at: "2026-12-04T17:59:38Z", metadata: { source_url: "https://canon.example/products/a" } },
    { handle: "hanzo only", metadata: {} },
    { handle: "c&d", metadata: { source_url: "https://canon.example/products/c%26d" } },
  ],
  collections: [{ handle: "spoilers", updated_at: "2026-12-03T19:11:46Z" }],
}

test("the sitemap lists only pages whose head will carry a canonical, with escaping and dates", () => {
  const env = { ...shadow, STORE_CANONICAL_PRODUCT_KEY: "source_url" }
  const entries = sitemapEntries({ siteOrigin: SELF, region: "ie", env, catalog })
  assert.deepEqual(entries.map((e) => e.loc), [
    `${SELF}/ie`,
    `${SELF}/ie/collections/spoilers`,
    `${SELF}/ie/products/a`,
    `${SELF}/ie/products/c%26d`,
  ])
  const xml = buildSitemap([{ loc: `${SELF}/a?b=1&c=<2>`, lastmod: "2026-12-04T17:59:38Z" }, { loc: `${SELF}/b`, lastmod: "soon" }])
  assert.match(xml, /<loc>https:\/\/shop\.example\/a\?b=1&amp;c=&lt;2&gt;<\/loc><lastmod>2026-12-04<\/lastmod>/)
  assert.match(xml, /<url><loc>https:\/\/shop\.example\/b<\/loc><\/url>/)
})

test("a self-canonical site lists its own storefront pages and the catalogue", () => {
  const entries = sitemapEntries({ siteOrigin: SELF, region: "ie", env: { ...live, STORE_SITE_URL: SELF }, catalog })
  assert.equal(entries.length, 2 + 1 + 3)
})

test("a sitemap over the protocol limit throws instead of truncating", () => {
  assert.throws(() => buildSitemap(Array.from({ length: MAX_URLS + 1 }, (_, i) => ({ loc: `${SELF}/${i}` }))), /limit/)
})

test("robots.txt keeps private pages out under any country prefix and names the sitemap", () => {
  const r = buildRobots(SELF)
  for (const p of ["cart", "checkout", "account", "order"]) {
    assert.ok(r.includes(`Disallow: /${p}\n`) && r.includes(`Disallow: /*/${p}\n`), p)
  }
  assert.ok(r.includes(`Sitemap: ${SELF}/sitemap.xml\n`))
  assert.ok(r.startsWith("User-agent: *\nAllow: /\n"))
})

test("a shop not marked indexable is noindex on every page, canonical or not", () => {
  const off = { ...shadow, STORE_INDEXABLE: "" }
  for (const env of [off, {}, { ...shadow, STORE_INDEXABLE: "yes" }]) {
    for (const p of ["/", "/ie", "/ie/collections/spoilers", "/ie/products/a-b"]) {
      assert.deepEqual(seo(p, env), { noindex: true }, p)
    }
  }
  assert.deepEqual(
    sitemapEntries({ siteOrigin: SELF, region: "ie", env: off, catalog: { products: [{ handle: "a" }], collections: [] } }),
    []
  )
  assert.equal(CLOSED_ROBOTS, "User-agent: *\nDisallow: /\n")
})

test("the robots file the build ships closes the shop", () => {
  assert.equal(readFileSync(new URL("../../public/robots.txt", import.meta.url), "utf8"), CLOSED_ROBOTS)
})
