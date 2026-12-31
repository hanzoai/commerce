#!/usr/bin/env node
/**
 * The JSON stub the storefront is driven against when the check needs a
 * browser and not a backend: `node e2e/stub.mjs` then `next start` with
 * HANZO_COMMERCE_API_URL=http://127.0.0.1:9800. Enough /store/* surface for
 * the home, shop-all, product and cart pages to render fully styled — which
 * is exactly what `gui-css-check --render` measures (Gui drops unknown props
 * silently, so only a rendered page proves anything).
 */
import { createServer } from "node:http"
import { deflateSync } from "node:zlib"

const PORT = Number(process.env.STUB_PORT || 9800)

const region = {
  id: "reg_us",
  name: "United States",
  currency_code: "usd",
  countries: [{ id: "us", iso_2: "us", iso_3: "usa", display_name: "United States", region_id: "reg_us" }],
}

const price = (amount) => ({
  calculated_amount: amount,
  original_amount: amount,
  currency_code: "usd",
  calculated_price: { price_list_type: "sale" },
})

const product = (n, collection_id = "col_1") => ({
  id: `prod_${n}`,
  title: `Sample Product ${n}`,
  subtitle: null,
  handle: `sample-${n}`,
  description: "A product the stub serves so the storefront draws.",
  thumbnail: null,
  images: [],
  collection_id,
  options: [{ id: `opt_${n}`, title: "Size", values: [{ id: `optv_${n}`, value: "One Size" }] }],
  tags: [],
  variants: [
    {
      id: `var_${n}`,
      title: "One Size",
      // every third product is out of stock, the rest stocked, so the grid
      // draws both states; every fifth manages no inventory (no stock line)
      manage_inventory: n % 5 !== 0,
      allow_backorder: false,
      inventory_quantity: n % 3 === 0 ? 0 : 4 + n,
      options: [{ option_id: `opt_${n}`, value: "One Size" }],
      calculated_price: price(1900 + n * 100),
    },
  ],
})

const NOUNS = ["Brake Pad Set", "Oil Filter", "Wheel Spacer", "Coilover Kit", "Air Intake", "Exhaust Tip"]
// 30 products across two collections, so paging (12 per page) is exercised.
const products = Array.from({ length: 30 }, (_, i) => {
  const n = i + 1
  const p = product(n, n % 2 ? "col_1" : "col_2")
  p.title = `${NOUNS[i % NOUNS.length]} ${n}`
  p.created_at = new Date(Date.UTC(2026, 0, 1) + n * 86400000).toISOString()
  return p
})
// One product with a second option, so a fit that excludes an option is drawn.
{
  const p7 = products[6]
  p7.options[0].values.push({ id: "optv_7_lhd", value: "Left-hand drive" })
  p7.variants.push({
    ...p7.variants[0],
    id: "var_7_lhd",
    title: "Left-hand drive",
    options: [{ option_id: "opt_7", value: "Left-hand drive" }],
  })
}
// ---- BEGIN build fixtures (CFE-06): where each fitted part sits, one fixture
// photograph (a flat grey PNG drawn here, not a picture of any real part; a
// data URL), and a side part with two variants.
// Test fixture data, not the live catalogue.
products[0].metadata = { area: "front" }
products[1].metadata = { area: "rear" }
products[3].metadata = { area: "side" }
products[3].options[0].values.push({ id: "optv_4b", value: "Gloss" })
products[3].variants.push({
  ...products[3].variants[0],
  id: "var_4b",
  title: "Gloss",
  options: [{ option_id: "opt_4", value: "Gloss" }],
  calculated_price: price(2600),
})
// A flat grey PNG, encoded here so the fixture needs no binary file.
const fixturePng = (() => {
  const w = 64, h = 64
  const crcTable = Array.from({ length: 256 }, (_, n) => {
    let c = n
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1
    return c >>> 0
  })
  const crc = (buf) => {
    let c = 0xffffffff
    for (const b of buf) c = crcTable[(c ^ b) & 0xff] ^ (c >>> 8)
    return (c ^ 0xffffffff) >>> 0
  }
  const chunk = (type, data) => {
    const len = Buffer.alloc(4); len.writeUInt32BE(data.length)
    const td = Buffer.concat([Buffer.from(type), data])
    const c = Buffer.alloc(4); c.writeUInt32BE(crc(td))
    return Buffer.concat([len, td, c])
  }
  const ihdr = Buffer.alloc(13)
  ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 0
  const raw = Buffer.alloc((w + 1) * h, 0x9a)
  for (let y = 0; y < h; y++) raw[y * (w + 1)] = 0
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk("IHDR", ihdr),
    chunk("IDAT", deflateSync(raw)),
    chunk("IEND", Buffer.alloc(0)),
  ])
})()
products[0].thumbnail = `data:image/png;base64,${fixturePng.toString("base64")}`
// ---- END build fixtures
products[0].material = "Carbon fibre"
products[6].material = "Forged carbon"
const collection = { id: "col_1", handle: "featured", title: "Featured", products: products.filter((p) => p.collection_id === "col_1") }
const collection2 = { id: "col_2", handle: "performance", title: "Performance", products: products.filter((p) => p.collection_id === "col_2") }

const category = { id: "cat_1", handle: "wheels", name: "Wheels", description: null, parent_category: null, category_children: [], products: products.filter((p) => p.collection_id === "col_1") }

const routes = {
  "/store/regions": { regions: [region] },
  "/store/regions/reg_us": { region },
  "/store/collections": { collections: [collection, collection2], count: 2 },
  "/store/collections/col_1": { collection },
  "/store/product-categories": { product_categories: [category] },
  "/store/customers/me": null, // 401 below
}

// A cart for the cart and checkout pages: two lines, one holding 14 (more than
// the select's usual 1-10), a destination, and a manual payment session. The
// manual provider keeps Stripe (and any key) out of the picture.
const line = (id, n, quantity) => {
  const p = products[n - 1]
  const unit = p.variants[0].calculated_price.calculated_amount
  return {
    id,
    title: p.variants[0].title,
    product_title: p.title,
    product_handle: p.handle,
    variant_id: p.variants[0].id,
    variant: { ...p.variants[0], options: [{ id: "o", option_id: `opt_${n}`, value: "One Size", option: { title: "Size" } }], product: p },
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
  region_id: "reg_us",
  region,
  currency_code: "usd",
  email: "fixture@example.com",
  items: [line("li_1", 1, 2), line("li_2", 2, 14)],
  item_subtotal: 2000 * 2 + 2100 * 14,
  subtotal: 2000 * 2 + 2100 * 14,
  shipping_subtotal: 0,
  tax_total: 0,
  discount_total: 0,
  gift_card_total: 0,
  total: 2000 * 2 + 2100 * 14,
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
const FITMENT_TOKEN = "stub-token"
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
        { id: `prod_4:*:${vehicleId}`, productId: "prod_4", verdict: "verified", evidence: 1 },
        { id: `prod_999:*:${vehicleId}`, productId: "prod_999", verdict: "verified", evidence: 1 },
        { id: `prod_4:var_4:${vehicleId}`, productId: "prod_4", variantId: "var_4", verdict: "verified", evidence: 1 },
        {
          id: `prod_7:*:${vehicleId}`, productId: "prod_7", verdict: "verified", evidence: 2,
          exceptVariants: ["var_7_lhd"],
        },
        {
          id: `prod_7:var_7:${vehicleId}`, productId: "prod_7", variantId: "var_7", verdict: "conditional", evidence: 1,
          conditions: "Needs the extended clip kit.",
        },
        // The product row fits, but its one option's own row does not: no
        // option fits, so the part is not offered.
        { id: `prod_9:*:${vehicleId}`, productId: "prod_9", verdict: "verified", evidence: 1, exceptVariants: ["var_9"] },
      ]
    : vehicleId === vehicles[1].id
      ? [{ id: `prod_5:*:${vehicleId}`, productId: "prod_5", verdict: "verified", evidence: 1 }]
      : []
// Every recorded fitment, as GET /v1/fitment?productId= answers it: the full
// row, evidence sources, notes and recorders included, so a check can prove the
// storefront never shows them. Kept consistent with eligibleRows above.
const ev = (seq, kind) => ({
  seq, kind, source: `internal-source-${kind}`, note: "internal note text",
  recordedBy: "staff@example.test", recordedAt: "2026-01-01T00:00:00Z",
})
const [SPORT, BASE] = [vehicles[0].id, vehicles[1].id]
const fitments = [
  { productId: "prod_1", vehicleId: SPORT, verdict: "verified", evidence: [ev(1, "test_fit_photo"), ev(2, "supplier_spec"), ev(3, "internal_note")] },
  { productId: "prod_1", vehicleId: BASE, verdict: "incompatible", evidence: [ev(1, "internal_note")] },
  { productId: "prod_2", vehicleId: SPORT, verdict: "conditional", evidence: [ev(1, "supplier_spec")],
    conditions: "Fits cars built after 03/2021 only; earlier cars need the longer bracket." },
  { productId: "prod_3", vehicleId: SPORT, verdict: "unknown", evidence: [] },
  { productId: "prod_4", variantId: "var_4", vehicleId: SPORT, verdict: "verified", evidence: [ev(1, "oem_part_number_match")] },
  { productId: "prod_5", vehicleId: BASE, verdict: "verified", evidence: [ev(1, "customer_confirmed_install")] },
  { productId: "prod_7", vehicleId: SPORT, verdict: "verified", evidence: [ev(1, "test_fit_photo"), ev(2, "oem_part_number_match")] },
  { productId: "prod_7", variantId: "var_7", vehicleId: SPORT, verdict: "conditional", evidence: [ev(1, "supplier_spec")],
    conditions: "Needs the extended clip kit." },
  { productId: "prod_7", variantId: "var_7_lhd", vehicleId: SPORT, verdict: "incompatible", evidence: [ev(1, "supplier_spec")] },
].map((f) => ({
  id: `${f.productId}:${f.variantId ?? "*"}:${f.vehicleId}`, recordedBy: "staff@example.test",
  revisions: [{ verdict: f.verdict, recordedBy: "staff@example.test" }], ...f,
}))

const fitmentRoute = (path, query, auth) => {
  if (!path.startsWith("/v1/vehicle") && !path.startsWith("/v1/fitment")) return undefined
  if (auth !== `Bearer ${FITMENT_TOKEN}`) return [401, { error: { type: "api-error", message: "No access token provided." } }]
  if (path === "/v1/vehicle") return [200, book === "0" ? [] : vehicles]
  if (path === "/v1/fitment" && query.get("productId")) {
    return [200, fitments.filter((f) => f.productId === query.get("productId"))]
  }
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

const added = []
// `/__stub/cart-route?on=0` makes the cart answer 404, as the Go API does today
// (no /store/carts route); `on=1` restores it.
let cartRoute = true
// `/__stub/vehicles?on=0` makes this a shop with no car book, so no fitment;
// `on=fail` makes the fitment API fail, as when it is down.
let book = "1"

createServer((req, res) => {
  // The built SPA is served from its own origin and calls this one directly.
  res.setHeader("access-control-allow-origin", "*")
  res.setHeader("access-control-allow-headers", "*")
  if (req.method === "OPTIONS") {
    res.writeHead(204)
    return res.end()
  }
  const url = new URL(req.url, "http://x")
  const path = url.pathname
  const q = url.searchParams
  // Cart writes (CFE-06 add-to-cart): every create answers cart_1, and each
  // line-item POST is recorded so a check can read back what was added.
  if (path === "/__stub/cart-route") {
    cartRoute = q.get("on") !== "0"
    res.writeHead(204)
    return res.end()
  }
  if (!cartRoute && req.method === "POST" && path.startsWith("/store/carts")) {
    res.writeHead(404, { "content-type": "application/json" })
    return res.end(JSON.stringify({ message: "stub: no route " + path }))
  }
  if (req.method === "POST" && (path === "/store/carts" || path === "/store/carts/cart_1/line-items")) {
    let body = ""
    req.on("data", (c) => (body += c))
    req.on("end", () => {
      if (path.endsWith("/line-items")) added.push(JSON.parse(body || "{}").variant_id)
      res.writeHead(200, { "content-type": "application/json" })
      res.end(JSON.stringify({ cart }))
    })
    return
  }
  if (path === "/__stub/vehicles") {
    book = q.get("on") ?? "1"
    res.writeHead(204)
    return res.end()
  }
  if (path === "/__stub/line-items") {
    res.writeHead(200, { "content-type": "application/json" })
    return res.end(JSON.stringify(added))
  }
  const fit =
    book === "fail" && /^\/v1\/(vehicle|fitment)/.test(path)
      ? [503, { error: { type: "api-error", message: "stub: fitment is down" } }]
      : fitmentRoute(path, q, req.headers.authorization)
  if (fit) {
    res.writeHead(fit[0], { "content-type": "application/json" })
    return res.end(JSON.stringify(fit[1]))
  }
  if (path === "/store/collections" && q.get("handle")) {
    const hit = [collection, collection2].filter((c) => c.handle === q.get("handle"))
    res.writeHead(200, { "content-type": "application/json" })
    return res.end(JSON.stringify({ collections: hit, count: hit.length }))
  }
  if (path === "/store/product-categories" && q.get("handle")) {
    const hit = [category].filter((c) => c.handle === q.get("handle"))
    res.writeHead(200, { "content-type": "application/json" })
    return res.end(JSON.stringify({ product_categories: hit, count: hit.length }))
  }
  if (path === "/store/products") {
    // honours q, id, collection_id, order, limit and offset like the real list
    const needle = (q.get("q") || "").toLowerCase()
    const ids = [...q.entries()].filter(([k]) => /^id(\[\d*\])?$/.test(k)).map(([, v]) => v)
    const cols = [...q.entries()].filter(([k]) => k.startsWith("collection_id")).map(([, v]) => v)
    const handles = [...q.entries()].filter(([k]) => k.startsWith("handle")).map(([, v]) => v)
    let list = products.filter(
      (p) =>
        (!handles.length || handles.includes(p.handle)) &&
        (!ids.length || ids.includes(p.id)) &&
        (!needle || p.title.toLowerCase().includes(needle)) &&
        (!cols.length || cols.includes(p.collection_id))
    )
    if (q.get("order") === "-created_at") list = [...list].reverse()
    const off = Number(q.get("offset") || 0)
    const lim = Number(q.get("limit") || 12)
    res.writeHead(200, { "content-type": "application/json" })
    return res.end(JSON.stringify({ products: list.slice(off, off + lim), count: list.length }))
  }
  const body =
    routes[path] ??
    (path.startsWith("/store/products/")
      ? (() => {
          const hit = products.find((p) => p.id === path.split("/").pop())
          return hit ? { product: hit } : undefined
        })()
      : undefined)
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
