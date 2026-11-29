import { test } from "node:test"
import assert from "node:assert/strict"
import { buildProductJsonLd, jsonLdScript, type JsonLdProduct } from "./structured-data.ts"
import { specifications } from "./details.ts"
import { priceOf, lowestPrice } from "./price.ts"

const price = (amount: number, extra = {}) => ({
  calculated_amount: amount,
  original_amount: amount,
  currency_code: "eur",
  ...extra,
})
const url = "https://shop.example/ie/products/wheel"

const product: JsonLdProduct = {
  id: "prod_1",
  title: "Wheel",
  handle: "wheel",
  description: "Forged.",
  material: "Carbon",
  thumbnail: "https://cdn.example/a.jpg",
  images: [{ url: "https://cdn.example/a.jpg" }, { url: "https://cdn.example/b.jpg" }],
  variants: [
    { id: "v1", sku: "W-1", manage_inventory: true, inventory_quantity: 2,
      calculated_price: price(1000, { is_calculated_price_tax_inclusive: true }) },
    { id: "v2", sku: "W-2", manage_inventory: true, inventory_quantity: 0,
      calculated_price: price(1500, { is_calculated_price_tax_inclusive: true }) },
  ],
}

test("emits a Product with real name, images (deduplicated), material", () => {
  const ld = buildProductJsonLd({ product, url }) as any
  assert.equal(ld["@type"], "Product")
  assert.equal(ld.name, "Wheel")
  assert.deepEqual(ld.image, ["https://cdn.example/a.jpg", "https://cdn.example/b.jpg"])
  assert.equal(ld.material, "Carbon")
})

test("several variants become an AggregateOffer with one Offer per variant id", () => {
  const ld = buildProductJsonLd({ product, url }) as any
  assert.equal(ld.offers["@type"], "AggregateOffer")
  assert.equal(ld.offers.lowPrice, 1000)
  assert.equal(ld.offers.highPrice, 1500)
  assert.equal(ld.offers.offerCount, 2)
  assert.equal(ld.offers.priceCurrency, "EUR")
  assert.equal(ld.offers.offers[1].url, `${url}?v_id=v2`)
  assert.equal(ld.offers.offers[0].availability, "https://schema.org/InStock")
  assert.equal(ld.offers.offers[1].availability, "https://schema.org/OutOfStock")
  assert.equal(ld.offers.offers[0].priceSpecification.valueAddedTaxIncluded, true)
})

test("one variant is a single Offer and carries the sku", () => {
  const ld = buildProductJsonLd({ product: { ...product, variants: [product.variants![0]] }, url }) as any
  assert.equal(ld.offers["@type"], "Offer")
  assert.equal(ld.sku, "W-1")
})

test("nothing is invented: no price, brand, rating, image or description when absent", () => {
  const ld = buildProductJsonLd({
    product: { id: "p", title: "Bare", handle: "bare", variants: [{ id: "v", calculated_price: null }] },
    url,
  }) as any
  assert.deepEqual(Object.keys(ld).sort(), ["@context", "@type", "name", "url"])
})

test("tax is stated only when the API says so", () => {
  const ld = buildProductJsonLd({
    product: { id: "p", title: "T", handle: "t", variants: [{ id: "v", calculated_price: price(10) }] },
    url,
  }) as any
  assert.equal(ld.offers.priceSpecification, undefined)
  assert.equal(priceOf({ id: "v", calculated_price: price(10, { is_calculated_price_tax_inclusive: false }) })?.tax, "excluded")
})

test("brand appears only when configured", () => {
  assert.equal((buildProductJsonLd({ product, url, brand: "House" }) as any).brand.name, "House")
  assert.equal((buildProductJsonLd({ product, url }) as any).brand, undefined)
})

test("the script payload cannot close its own tag", () => {
  const s = jsonLdScript({ name: "</script><b>" })
  assert.ok(!s.includes("</script"))
  assert.equal(JSON.parse(s).name, "</script><b>")
})

test("lowestPrice picks the cheapest variant", () => {
  assert.equal(lowestPrice(product.variants as any)?.amount, 1000)
})

test("no base URL means no url anywhere, never a localhost", () => {
  const ld = buildProductJsonLd({ product, url: null }) as any
  assert.equal(ld.url, undefined)
  assert.equal(ld.offers.offers[0].url, undefined)
  assert.ok(!JSON.stringify(ld).includes("localhost"))
})

test("a sale shows an original price only for a sale price list", () => {
  const list = (type: string) =>
    priceOf({ id: "v", calculated_price: { calculated_amount: 80, original_amount: 100, currency_code: "usd", calculated_price: { price_list_type: type } } })
  assert.equal(list("sale")?.onSale, true)
  assert.equal(list("sale")?.originalAmount, 100)
  assert.equal(list("override")?.onSale, false)
  assert.equal(list("override")?.originalAmount, null)
  assert.equal(priceOf({ id: "v", calculated_price: { calculated_amount: 80, original_amount: 100, currency_code: "usd" } })?.onSale, false)
})

test("amounts are major units, carried unscaled to display and structured data", () => {
  const p = { id: "p", title: "T", handle: "t", variants: [{ id: "v", calculated_price: price(1999.99) }] }
  assert.equal(priceOf(p.variants[0])?.amount, 1999.99)
  assert.equal((buildProductJsonLd({ product: p, url }) as any).offers.price, 1999.99)
})

test("details: absent facts are absent, never defaulted", () => {
  assert.deepEqual(specifications({}), [])
  assert.deepEqual(
    specifications({ material: "Carbon", origin_country: "IE", type: { value: "Wheel" }, weight: 900, length: 1, width: 2, height: 3 })
      .map((d) => [d.label, d.value]),
    [["Material", "Carbon"], ["Country of origin", "IE"], ["Type", "Wheel"], ["Weight", "900 g"], ["Dimensions", "1L x 2W x 3H"]]
  )
})
