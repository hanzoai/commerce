import assert from "node:assert/strict"
import { test } from "node:test"

import {
  catalogueQuery,
  regionOf,
  toMajor,
  toStoreCollection,
  toStoreProduct,
} from "./catalogue.ts"

const product = {
  id: "p1",
  slug: "m3-front-lip",
  sku: "LIP",
  name: "M3 Front Lip",
  headline: "Dry carbon",
  description: "A lip.",
  media: [
    { type: "video", url: "https://cdn/v.mp4" },
    { type: "image", url: "https://cdn/a.jpg" },
    { type: "image", url: "https://cdn/b.jpg" },
  ],
  available: true,
  currency: "eur",
  price: 0,
  options: [{ name: "Finish", values: ["Gloss", "Matte"] }],
  variants: [
    {
      id: "v1",
      sku: "LIP-G",
      name: "Gloss",
      available: true,
      options: [{ name: "Finish", value: "Gloss" }],
      currency: "eur",
      price: 64900,
      msrp: 72000,
    },
    {
      id: "v2",
      sku: "LIP-M",
      name: "Matte",
      available: false,
      options: [{ name: "Finish", value: "Matte" }],
      price: 69900,
    },
  ],
  createdAt: "2026-12-01T00:00:00Z",
}

// The digits the catalogue page sends with its products.
const decimals = { eur: 2 }

test("money: minor units become major by the digits the API sent, never a table of our own", () => {
  const sent = { eur: 2, jpy: 0, isk: 2, btc: 8 }
  assert.equal(toMajor(64900, "eur", sent), 649)
  assert.equal(toMajor(64900, "jpy", sent), 64900)
  // Intl would say 0 for ISK and 2 for BTC; the API's rule is what holds.
  assert.equal(toMajor(64900, "isk", sent), 649)
  assert.equal(toMajor(150_000_000, "btc", sent), 1.5)
  assert.throws(() => toMajor(100, "usd", sent), /no decimals for currency "usd"/)
})

test("a product reads as the storefront renders it", () => {
  const p = toStoreProduct(product, decimals)
  assert.equal(p.id, "p1")
  assert.equal(p.handle, "m3-front-lip")
  assert.equal(p.title, "M3 Front Lip")
  assert.equal(p.subtitle, "Dry carbon")
  // only images, in order; the first is the thumbnail
  assert.deepEqual(p.images?.map((i) => i.url), ["https://cdn/a.jpg", "https://cdn/b.jpg"])
  assert.equal(p.thumbnail, "https://cdn/a.jpg")
  // the Go API serves no collection on a product: none is claimed
  assert.equal(p.collection_id, null)
})

test("the product's own image comes first, and no image twice", () => {
  const p = toStoreProduct(
    { ...product, image: { type: "image", url: "https://cdn/main.jpg" }, media: [...product.media, { type: "image", url: "https://cdn/main.jpg" }] },
    decimals
  )
  assert.deepEqual(p.images?.map((i) => i.url), ["https://cdn/main.jpg", "https://cdn/a.jpg", "https://cdn/b.jpg"])
  assert.equal(p.thumbnail, "https://cdn/main.jpg")
  // an unset image (Go's zero Media) is no image
  assert.equal(toStoreProduct({ ...product, image: { type: "", url: "" } }, decimals).thumbnail, "https://cdn/a.jpg")
})

test("options and variant values share ids, so a selection names one variant", () => {
  const p = toStoreProduct(product, decimals)
  assert.deepEqual(
    p.options?.map((o) => [o.id, o.title, o.values?.map((v) => v.value)]),
    [["opt_Finish", "Finish", ["Gloss", "Matte"]]]
  )
  assert.deepEqual(
    p.variants?.map((v) => v.options?.map((o) => [o.option_id, o.value])),
    [[["opt_Finish", "Gloss"]], [["opt_Finish", "Matte"]]]
  )
})

test("a variant's price is its own, in its currency, else the product's currency", () => {
  const [gloss, matte] = toStoreProduct(product, decimals).variants ?? []
  assert.equal(gloss.calculated_price?.calculated_amount, 649)
  assert.equal(gloss.calculated_price?.original_amount, 720) // msrp above price
  assert.equal(gloss.calculated_price?.currency_code, "eur")
  assert.equal(gloss.calculated_price?.calculated_price?.price_list_type, null)
  assert.equal(matte.calculated_price?.calculated_amount, 699)
  assert.equal(matte.calculated_price?.original_amount, 699)
  assert.equal(matte.calculated_price?.currency_code, "eur")
})

test("a variant with no price shows none", () => {
  const p = toStoreProduct({ ...product, variants: [{ ...product.variants[0], price: 0 }] }, decimals)
  assert.equal(p.variants?.[0].calculated_price, undefined)
})

test("stock: an unbuyable variant is sold out; a buyable one claims no count", () => {
  const [gloss, matte] = toStoreProduct(product, decimals).variants ?? []
  assert.deepEqual(
    [gloss.manage_inventory, gloss.allow_backorder, gloss.inventory_quantity],
    [null, null, null]
  )
  assert.deepEqual(
    [matte.manage_inventory, matte.allow_backorder, matte.inventory_quantity],
    [true, false, 0]
  )
  const gone = toStoreProduct({ ...product, available: false }, decimals).variants ?? []
  assert.ok(gone.every((v) => v.inventory_quantity === 0))
})

test("a product without variants is bought as itself", () => {
  const p = toStoreProduct({ ...product, variants: [], price: 12000 }, decimals)
  assert.equal(p.variants?.length, 1)
  assert.equal(p.variants?.[0].id, "p1")
  assert.equal(p.variants?.[0].sku, "LIP")
  assert.equal(p.variants?.[0].calculated_price?.calculated_amount, 120)
})

test("a variant with no id cannot be put in a cart, so it is not offered", () => {
  const { id: _, ...noId } = product.variants[1]
  const p = toStoreProduct({ ...product, variants: [product.variants[0], noId] }, decimals)
  assert.deepEqual(p.variants?.map((v) => v.id), ["v1"])
  // none with an id: the product is bought as itself
  const alone = toStoreProduct({ ...product, variants: [noId], price: 12000 }, decimals)
  assert.deepEqual(alone.variants?.map((v) => v.id), ["p1"])
})

test("collections", () => {
  assert.deepEqual(
    toStoreCollection({ id: "c1", slug: "bmw", name: "BMW", published: true }),
    { id: "c1", title: "BMW", handle: "bmw", created_at: "", updated_at: "", deleted_at: null, metadata: null }
  )
})

test("the region is the store: its currency and the countries it sells to", () => {
  const r = regionOf({ id: "s1", name: "Carbon", slug: "carbon", currency: "EUR", countries: ["ie", "gb"] })
  assert.equal(r.id, "s1")
  assert.equal(r.currency_code, "eur")
  assert.deepEqual(
    r.countries?.map((c) => [c.iso_2, c.display_name]),
    [["ie", "Ireland"], ["gb", "United Kingdom"]]
  )
  assert.deepEqual(regionOf({ id: "s", name: "S", slug: "s", currency: "eur" }).countries, [])
})

test("list params: the storefront's names become the catalogue's", () => {
  assert.deepEqual(
    catalogueQuery({ handle: "lip", q: "m3", collection_id: ["c1"], id: ["a", "b"], limit: 12, offset: 24 }),
    { q: "m3", slug: "lip", id: ["a", "b"], collection: "c1", limit: 12, offset: 24 }
  )
  assert.deepEqual(catalogueQuery({ id: "a" }), { id: ["a"] })
  assert.deepEqual(catalogueQuery({ id: [] }), { id: [] })
  assert.deepEqual(catalogueQuery({}), {})
})
