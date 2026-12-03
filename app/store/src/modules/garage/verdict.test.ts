import { test } from "node:test"
import assert from "node:assert/strict"

import { fitCard, fitsByProduct, offered, verdictView, type EligibleRow } from "./verdict.ts"

const row = (verdict: string, o: Partial<EligibleRow> = {}): EligibleRow => ({
  id: `p:*:v:${verdict}`,
  productId: `p-${verdict}`,
  verdict,
  evidence: 1,
  ...o,
})

test("verified is a fit, conditional carries its conditions, unknown is not confirmed", () => {
  assert.deepEqual(verdictView({ verdict: "verified" }), { label: "Verified fit", tone: "fit" })
  assert.deepEqual(verdictView({ verdict: "conditional", conditions: " Needs the 2022+ bracket " }), {
    label: "Fits with conditions",
    tone: "conditional",
    conditions: "Needs the 2022+ bracket",
  })
  assert.deepEqual(verdictView({ verdict: "unknown" }), { label: "Fit not confirmed", tone: "unconfirmed" })
})

test("incompatible and unrecognised verdicts have no fit label at all", () => {
  assert.equal(verdictView({ verdict: "incompatible" }), null)
  assert.equal(verdictView({ verdict: "probably" }), null)
  assert.equal(verdictView({ verdict: "" }), null)
})

test("offered never includes an incompatible row, even if the server sent one", () => {
  const rows = [row("verified"), row("incompatible"), row("conditional", { conditions: "x" }), row("unknown")]
  assert.deepEqual(offered(rows, false).map((r) => r.verdict), ["verified", "conditional"])
  assert.deepEqual(offered(rows, true).map((r) => r.verdict), ["verified", "conditional", "unknown"])
})

test("a null item list (how Go serialises none) is empty", () => {
  assert.deepEqual(offered(null, true), [])
  assert.deepEqual(offered(undefined, false), [])
})

test("fitsByProduct: a product's own row speaks for it, with its exclusions", () => {
  const fits = fitsByProduct(
    [
      row("verified", { productId: "p1", exceptVariants: ["v9"] }),
      row("verified", { id: "p1:v2", productId: "p1", variantId: "v2" }),
    ],
    false
  )
  assert.deepEqual(fits.get("p1"), {
    view: { label: "Verified fit", tone: "fit" },
    exceptVariants: ["v9"],
  })
})

test("fitsByProduct: variant-only fits name the variants and show the best verdict", () => {
  const fits = fitsByProduct(
    [
      row("conditional", {
        id: "a",
        productId: "p2",
        variantId: "v1",
        conditions: "LCI only",
      }),
      row("verified", { id: "b", productId: "p2", variantId: "v2" }),
    ],
    false
  )
  assert.equal(fits.get("p2")?.view.tone, "fit")
  assert.deepEqual(fits.get("p2")?.variantIds, ["v1", "v2"])
})

test("fitsByProduct: incompatible never fits; unknown only when asked", () => {
  const rows = [
    row("incompatible", { productId: "p3" }),
    row("unknown", { productId: "p4" }),
  ]
  assert.equal(fitsByProduct(rows, false).size, 0)
  assert.deepEqual([...fitsByProduct(rows, true).keys()], ["p4"])
  assert.equal(fitsByProduct(null, false).size, 0)
})

test("fitCard: a fit with excluded options never reads as a plain fit", () => {
  const view = { label: "Verified fit", tone: "fit" } as const
  const variants = [
    { id: "lhd", title: "Left-hand drive" },
    { id: "rhd", title: "Right-hand drive" },
  ]
  assert.deepEqual(fitCard({ view, exceptVariants: ["lhd"] }, variants), {
    ...view,
    options: "Does not fit: Left-hand drive",
  })
  assert.equal(
    fitCard({ view, exceptVariants: ["gone"] }, variants).options,
    "Not every option fits"
  )
  assert.equal(
    fitCard({ view, variantIds: ["rhd"] }, variants).options,
    "Fits: Right-hand drive"
  )
  assert.equal(
    fitCard({ view, variantIds: ["rhd", "gone"] }, variants).options,
    "Fits some options only"
  )
  assert.deepEqual(fitCard({ view }), view)
})

test("fitCard keeps a conditional fit's conditions", () => {
  const fit = fitsByProduct(
    [row("conditional", { productId: "p", conditions: "After 03/2021" })],
    false
  ).get("p")!
  assert.equal(fitCard(fit).conditions, "After 03/2021")
})
