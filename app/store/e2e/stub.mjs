#!/usr/bin/env node
/**
 * The JSON stub the storefront is driven against when the check needs a
 * browser and not a backend: `node e2e/stub.mjs` then `next start` with
 * HANZO_COMMERCE_API_URL=http://127.0.0.1:9800 and
 * HANZO_COMMERCE_STOREFRONT_TOKEN=stub-token. The Go catalogue and fitment
 * routes (/v1/store/*, /v1/vehicle, /v1/fitment) and enough Medusa cart surface for
 * the home, shop-all, product and cart pages to render fully styled — which
 * is exactly what `gui-css-check --render` measures (Gui drops unknown props
 * silently, so only a rendered page proves anything).
 */
import { createServer } from "node:http"

const PORT = Number(process.env.STUB_PORT || 9800)

// The storefront token every Go read needs, as the real API does.
const TOKEN = "stub-token"

// ---- The published catalogue, shaped like api/store/catalogue.go answers.
// Test fixture data, not a live catalogue. Money is in cents.
const store = { id: "store_1", name: "Stub Store", slug: "stub-store", currency: "usd", countries: ["us"] }

const product = (n) => ({
  id: `prod_${n}`,
  slug: `sample-${n}`,
  sku: `SKU-${n}`,
  name: `Sample Product ${n}`,
  description: "A product the stub serves so the storefront draws.",
  media: [],
  // every third product cannot be bought, so the grid draws a sold-out state
  available: n % 3 !== 0,
  currency: "usd",
  price: 1900 + n * 100,
  options: [{ name: "Size", values: ["One Size"] }],
  variants: [
    {
      id: `var_${n}`,
      productId: `prod_${n}`,
      sku: `VAR-${n}`,
      name: "One Size",
      available: n % 3 !== 0,
      options: [{ name: "Size", value: "One Size" }],
      currency: "usd",
      price: 1900 + n * 100,
    },
  ],
})

const NOUNS = ["Brake Pad Set", "Oil Filter", "Wheel Spacer", "Coilover Kit", "Air Intake", "Exhaust Tip"]
// 30 products across two collections, so paging (12 per page) is exercised.
// Listed newest first, as the API lists them.
const products = Array.from({ length: 30 }, (_, i) => {
  const n = i + 1
  const p = product(n)
  p.name = `${NOUNS[i % NOUNS.length]} ${n}`
  p.createdAt = new Date(Date.UTC(2026, 0, 1) + n * 86400000).toISOString()
  return p
}).reverse()
const collections = [
  { id: "col_1", slug: "featured", name: "Featured", published: true, productIds: products.filter((_, i) => i % 2).map((p) => p.id) },
  { id: "col_2", slug: "performance", name: "Performance", published: true, productIds: products.filter((_, i) => !(i % 2)).map((p) => p.id) },
]

const catalogueRoute = (path, q) => {
  if (path === "/v1/store/current") return [200, { store }]
  const m = path.match(/^\/v1\/store\/([^/]+)\/(product|collection)(?:\/([^/]+))?$/)
  if (!m) return undefined
  if (m[1] !== store.id) return [404, { error: { message: "store not found" } }]
  if (m[2] === "collection") {
    if (!m[3]) return [200, { models: collections, count: collections.length }]
    const c = collections.find((x) => x.id === m[3] || x.slug === m[3])
    return c ? [200, c] : [404, { error: { message: "no published collection" } }]
  }
  // honours q, slug, id, collection, limit and offset like the real list
  const terms = (q.get("q") || "").toLowerCase().split(/\s+/).filter(Boolean)
  const ids = q.get("id") ? q.get("id").split(",") : null
  let held = null
  if (q.get("collection")) {
    const c = collections.find((x) => x.id === q.get("collection") || x.slug === q.get("collection"))
    if (!c) return [404, { error: { message: "no published collection" } }]
    held = c.productIds
  }
  const list = products.filter(
    (p) =>
      (!q.get("slug") || p.slug === q.get("slug")) &&
      (!ids || ids.includes(p.id)) &&
      (!held || held.includes(p.id)) &&
      terms.every((t) => [p.name, p.slug, p.sku].some((h) => h.toLowerCase().includes(t)))
  )
  const off = Number(q.get("offset") || 0)
  const lim = Number(q.get("limit") || 12)
  return [200, { models: list.slice(off, off + lim), count: list.length, decimals: { usd: 2 } }]
}
// ---- END catalogue

// The cart and checkout surfaces are still Medusa-shaped; this region is theirs.
const region = {
  id: "store_1",
  name: "Stub Store",
  currency_code: "usd",
  countries: [{ id: "us", iso_2: "us", iso_3: "usa", display_name: "United States", region_id: "store_1" }],
}

const routes = {
  "/store/customers/me": null, // 401 below
}

// A cart for the cart and checkout pages: two lines, one holding 14 (more than
// the select's usual 1-10), a destination, and a manual payment session. The
// manual provider keeps Stripe (and any key) out of the picture.
const line = (id, n, quantity) => {
  const p = products.find((x) => x.id === `prod_${n}`)
  const v = p.variants[0]
  const unit = v.price / 100
  return {
    id,
    title: v.name,
    product_title: p.name,
    product_handle: p.slug,
    variant_id: v.id,
    variant: { id: v.id, title: v.name, options: [{ id: "o", option_id: "opt_Size", value: "One Size", option: { title: "Size" } }], product: { id: p.id, title: p.name, handle: p.slug } },
    quantity,
    unit_price: unit,
    subtotal: unit * quantity,
    total: unit * quantity,
    original_total: unit * quantity,
    thumbnail: null,
    metadata: {},
  }
}
const cart = {
  id: "cart_1",
  region_id: "store_1",
  region,
  currency_code: "usd",
  email: "fixture@example.com",
  items: [line("li_1", 1, 2), line("li_2", 2, 14)],
  item_subtotal: 20 * 2 + 21 * 14,
  subtotal: 20 * 2 + 21 * 14,
  shipping_subtotal: 0,
  tax_total: 0,
  discount_total: 0,
  gift_card_total: 0,
  total: 20 * 2 + 21 * 14,
  promotions: [],
  shipping_address: { first_name: "Test", last_name: "Fixture", address_1: "1 Fixture St", city: "Dublin", postal_code: "D01", country_code: "us", phone: "" },
  billing_address: { first_name: "Test", last_name: "Fixture", address_1: "1 Fixture St", city: "Dublin", postal_code: "D01", country_code: "us", phone: "" },
  shipping_methods: [{ id: "sm_1", name: "Standard", amount: 0, shipping_option_id: "so_1" }],
  payment_collection: { id: "pc_1", payment_sessions: [{ id: "ps_1", provider_id: "pp_system_default", status: "pending", data: {} }] },
}
routes["/store/carts/cart_1"] = { cart }
routes["/store/shipping-options"] = { shipping_options: [{ id: "so_1", name: "Standard", amount: 0, price_type: "flat", service_zone: { fulfillment_set: { type: "shipping" } }, insufficient_inventory: false }] }
routes["/store/payment-providers"] = { payment_providers: [{ id: "pp_system_default" }] }

// ---- BEGIN fitment fixtures (CFE-02): /v1/vehicle and /v1/fitment, shaped like
// api/fitment/handlers.go answers. Test fixture data, not the live catalogue.
// Like the Go API, every read needs a bearer token.
const veh = (id, v) => ({ id, createdAt: "2026-01-01T00:00:00Z", updatedAt: "2026-01-01T00:00:00Z", ...v })
const vehicles = [
  veh("examplar.series-3.g80.saloon.sport.sport-bumper", {
    make: "Examplar", model: "Series 3", generation: "G80", bodyStyle: "Saloon",
    trim: "Sport", bumperVariant: "Sport bumper", yearFrom: 2019,
  }),
  veh("examplar.series-3.g80.saloon.base", {
    make: "Examplar", model: "Series 3", generation: "G80", bodyStyle: "Saloon",
    trim: "Base", yearFrom: 2019, yearTo: 2022,
  }),
  veh("examplar.series-3.f30", {
    make: "Examplar", model: "Series 3", generation: "F30", yearFrom: 2012, yearTo: 2019,
  }),
  veh("examplar.series-5.g60", { make: "Examplar", model: "Series 5", generation: "G60", yearFrom: 2023 }),
  veh("sampleco.roadster.r1", { make: "Sampleco", model: "Roadster", generation: "R1", yearFrom: 2018, yearTo: 2021 }),
]
const eligibleRows = (vehicleId) =>
  vehicleId === vehicles[0].id
    ? [
        { id: `prod_1:*:${vehicleId}`, productId: "prod_1", verdict: "verified", evidence: 2 },
        {
          id: `prod_2:*:${vehicleId}`, productId: "prod_2", verdict: "conditional", evidence: 1,
          conditions: "Fits cars built after 03/2021 only; earlier cars need the longer bracket.",
        },
        { id: `prod_3:*:${vehicleId}`, productId: "prod_3", verdict: "unknown", evidence: 0 },
        { id: `prod_999:*:${vehicleId}`, productId: "prod_999", verdict: "verified", evidence: 1 },
      ]
    : []
const fitmentRoute = (path, query, auth) => {
  if (!path.startsWith("/v1/vehicle") && !path.startsWith("/v1/fitment")) return undefined
  if (auth !== `Bearer ${TOKEN}`) return [401, { error: { type: "api-error", message: "No access token provided." } }]
  if (path === "/v1/vehicle") return [200, vehicles]
  if (path === "/v1/fitment/eligible") {
    const v = vehicles.find((x) => x.id === query.get("vehicle"))
    if (!v) return [404, { error: { type: "api-error", message: "Eligibility: not found" } }]
    const include = query.get("includeUnknown") === "true"
    const items = eligibleRows(v.id).filter((r) => include || r.verdict !== "unknown")
    return [200, { vehicleId: v.id, includeUnknown: include, count: items.length, items, vehicle: v }]
  }
  return [404, { error: { type: "api-error", message: "stub: no fitment route" } }]
}
// ---- END fitment fixtures

createServer((req, res) => {
  const url = new URL(req.url, "http://x")
  const path = url.pathname
  const q = url.searchParams
  const fit = fitmentRoute(path, q, req.headers.authorization)
  if (fit) {
    res.writeHead(fit[0], { "content-type": "application/json" })
    return res.end(JSON.stringify(fit[1]))
  }
  const cat = catalogueRoute(path, q)
  if (cat) {
    const [status, body] = req.headers.authorization === `Bearer ${TOKEN}` ? cat : [401, { error: { message: "No access token provided." } }]
    res.writeHead(status, { "content-type": "application/json" })
    return res.end(JSON.stringify(body))
  }
  const body = routes[path]
  if (path === "/store/customers/me") {
    res.writeHead(401, { "content-type": "application/json" })
    return res.end(JSON.stringify({ message: "unauthorized" }))
  }
  if (body === undefined) {
    res.writeHead(404, { "content-type": "application/json" })
    return res.end(JSON.stringify({ message: `stub: no route ${path}` }))
  }
  res.writeHead(200, { "content-type": "application/json" })
  res.end(JSON.stringify(body))
}).listen(PORT, () => console.log(`commerce stub on :${PORT}`))
