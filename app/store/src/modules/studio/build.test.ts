import { test } from "node:test"
import assert from "node:assert/strict"

import {
  MAX_PARTS,
  areaOf,
  buildQuery,
  chosenParts,
  parseBuild,
  partOptions,
  photoOf,
  toggle,
  totals,
  type PartProduct,
} from "./build.ts"
import type { EligibleRow } from "../garage/verdict.ts"

const VEH = "examplar.series-3.g80.saloon.sport"

const variant = (id: string, amount?: number, currency = "eur") => ({
  id,
  title: id,
  calculated_price:
    amount === undefined ? null : { calculated_amount: amount, currency_code: currency },
})

const product = (id: string, variants: ReturnType<typeof variant>[], area?: string): PartProduct => ({
  id,
  title: `Part ${id}`,
  handle: id,
  thumbnail: null,
  images: [],
  metadata: area === undefined ? {} : { area },
  variants,
})

const row = (productId: string, verdict: string, extra: Partial<EligibleRow> = {}): EligibleRow => ({
  id: `${productId}:${extra.variantId ?? "*"}:${VEH}`,
  productId,
  verdict,
  evidence: 1,
  ...extra,
})

test("parseBuild reads vehicle, parts and budget", () => {
  assert.deepEqual(parseBuild({ v: VEH, p: "var_1,var_2", b: "1500" }), {
    vehicle: VEH,
    parts: ["var_1", "var_2"],
    budget: 1500,
  })
})

test("parseBuild drops what is malformed instead of guessing", () => {
  assert.deepEqual(parseBuild({ v: "<script>", p: "var_1,,var 2,var_1,../x", b: "-5" }), {
    vehicle: null,
    parts: ["var_1"],
    budget: null,
  })
  assert.equal(parseBuild({ b: "12.5" }).budget, null)
  assert.equal(parseBuild({ b: "0" }).budget, null)
  assert.equal(parseBuild({ b: "99999999" }).budget, null)
  assert.deepEqual(parseBuild({}), { vehicle: null, parts: [], budget: null })
})

test("parseBuild takes the first of a repeated parameter", () => {
  assert.equal(parseBuild({ v: [VEH, "other"] }).vehicle, VEH)
})

test("parseBuild caps the parts it reads", () => {
  const many = Array.from({ length: MAX_PARTS + 5 }, (_, i) => `var_${i}`).join(",")
  assert.equal(parseBuild({ p: many }).parts.length, MAX_PARTS)
})

test("buildQuery is the one spelling and round-trips", () => {
  const b = { vehicle: VEH, parts: ["var_1", "var_2"], budget: 900 }
  const q = buildQuery(b)
  assert.equal(q, `?v=${VEH}&p=var_1%2Cvar_2&b=900`)
  assert.deepEqual(parseBuild(Object.fromEntries(new URLSearchParams(q.slice(1)))), b)
  assert.equal(buildQuery({ vehicle: null, parts: [], budget: null }), "")
})

test("toggle adds then removes, and stops at the cap", () => {
  const b = { vehicle: VEH, parts: [] as string[], budget: null }
  const added = toggle(b, "var_1")
  assert.deepEqual(added.parts, ["var_1"])
  assert.deepEqual(toggle(added, "var_1").parts, [])
  const full = { ...b, parts: Array.from({ length: MAX_PARTS }, (_, i) => `v${i}`) }
  assert.equal(toggle(full, "another"), full)
})

test("areaOf reads only the areas the page knows", () => {
  assert.equal(areaOf({ metadata: { area: " Front " } }), "front")
  assert.equal(areaOf({ metadata: { area: "roof" } }), null)
  assert.equal(areaOf({ metadata: { area: 3 } }), null)
  assert.equal(areaOf({ metadata: null }), null)
})

test("photoOf prefers the thumbnail, then the first image with a url", () => {
  assert.equal(photoOf({ thumbnail: "t.jpg", images: [{ url: "i.jpg" }] }), "t.jpg")
  assert.equal(photoOf({ thumbnail: null, images: [{ url: null }, { url: "i.jpg" }] }), "i.jpg")
  assert.equal(photoOf({ thumbnail: null, images: null }), null)
})

test("partOptions offers verified and conditional fits only", () => {
  const products = new Map([
    ["p1", product("p1", [variant("v1", 100)], "front")],
    ["p2", product("p2", [variant("v2", 200)], "rear")],
    ["p3", product("p3", [variant("v3", 300)])],
    ["p4", product("p4", [variant("v4", 400)])],
  ])
  const rows = [
    row("p1", "verified"),
    row("p2", "conditional", { conditions: "After 03/2021" }),
    row("p3", "unknown"),
    row("p4", "incompatible"),
    row("missing", "verified"),
  ]
  const opts = partOptions(rows, products)
  assert.deepEqual(
    opts.map((o) => [o.product.id, o.area, o.variants.map((v) => v.id)]),
    [
      ["p1", "front", ["v1"]],
      ["p2", "rear", ["v2"]],
    ]
  )
})

test("a product row leaves out its excepted variants; a variant row covers only its variant", () => {
  const products = new Map([
    ["p1", product("p1", [variant("a", 1), variant("b", 2), variant("c", 3)])],
    ["p2", product("p2", [variant("x", 1), variant("y", 2)])],
    ["p3", product("p3", [variant("only", 1)])],
  ])
  const opts = partOptions(
    [
      row("p1", "verified", { exceptVariants: ["b"] }),
      row("p2", "verified", { variantId: "y" }),
      row("p3", "verified", { exceptVariants: ["only"] }),
    ],
    products
  )
  assert.deepEqual(
    opts.map((o) => o.variants.map((v) => v.id)),
    [["a", "c"], ["y"]]
  )
})

test("a variant listed by two rows is offered once", () => {
  const products = new Map([["p1", product("p1", [variant("a", 1)])]])
  const opts = partOptions(
    [row("p1", "verified", { variantId: "a" }), row("p1", "verified")],
    products
  )
  assert.equal(opts.length, 1)
})

test("chosenParts keeps build order and counts what is no longer a fit", () => {
  const products = new Map([
    ["p1", product("p1", [variant("v1", 100)])],
    ["p2", product("p2", [variant("v2", 200)])],
  ])
  const opts = partOptions([row("p1", "verified"), row("p2", "verified")], products)
  const { chosen, dropped } = chosenParts(
    { vehicle: VEH, parts: ["v2", "gone", "v1"], budget: null },
    opts
  )
  assert.deepEqual(chosen.map((c) => c.variant.id), ["v2", "v1"])
  assert.equal(dropped, 1)
})

test("totals sums one currency and compares with the budget", () => {
  const t = totals([{ variant: variant("a", 1999.99) }, { variant: variant("b", 0.01) }], 1500)
  assert.deepEqual(t, { currency: "eur", total: 2000, unpriced: 0, mixed: false, remaining: -500 })
  assert.equal(totals([{ variant: variant("a", 100) }], 250).remaining, 150)
  assert.equal(totals([{ variant: variant("a", 100) }], null).remaining, null)
})

test("an unpriced part is counted, never treated as free", () => {
  const t = totals([{ variant: variant("a", 100) }, { variant: variant("b") }], 500)
  assert.equal(t.total, 100)
  assert.equal(t.unpriced, 1)
})

test("prices in two currencies give no total", () => {
  const t = totals([{ variant: variant("a", 100, "eur") }, { variant: variant("b", 100, "usd") }], 500)
  assert.equal(t.mixed, true)
  assert.equal(t.currency, null)
  assert.equal(t.remaining, null)
})

test("an empty build has no currency and no remaining", () => {
  assert.deepEqual(totals([], 500), {
    currency: null,
    total: 0,
    unpriced: 0,
    mixed: false,
    remaining: null,
  })
})

test("a variant's own row beats its product's row, in the order the API sends them", () => {
  // GET /v1/fitment/eligible orders the product row first, and a product
  // row's exceptVariants names only variants whose own row is NOT eligible.
  const products = new Map([["p1", product("p1", [variant("a", 1), variant("b", 2), variant("c", 3)])]])
  const opts = partOptions(
    [
      row("p1", "verified"),
      row("p1", "conditional", { variantId: "b", conditions: "Needs the long bracket" }),
    ],
    products
  )
  assert.deepEqual(
    opts.map((o) => [o.row.verdict, o.row.conditions ?? null, o.variants.map((v) => v.id)]),
    [
      ["verified", null, ["a", "c"]],
      ["conditional", "Needs the long bracket", ["b"]],
    ]
  )
  // and the other way round: a verified variant does not inherit the product's conditions
  const reverse = partOptions(
    [row("p1", "conditional", { conditions: "Facelift only" }), row("p1", "verified", { variantId: "a" })],
    products
  )
  assert.deepEqual(
    reverse.map((o) => [o.row.verdict, o.variants.map((v) => v.id)]),
    [
      ["conditional", ["b", "c"]],
      ["verified", ["a"]],
    ]
  )
})

test("totals round to the currency's own minor unit", () => {
  assert.equal(totals([{ variant: variant("a", 1.005, "kwd") }, { variant: variant("b", 1.005, "kwd") }], null).total, 2.01)
  assert.equal(totals([{ variant: variant("a", 1000.4, "jpy") }], null).total, 1000)
  assert.equal(totals([{ variant: variant("a", 1.005, "kwd") }], null).total, 1.005)
})
