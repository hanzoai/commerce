import { test } from "node:test"
import assert from "node:assert/strict"

import { fitCard, fitsByProduct, fitsNoOption, offered, verdictView, type EligibleRow } from "./verdict.ts"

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

const variants = [
  { id: "lhd", title: "Left-hand drive" },
  { id: "rhd", title: "Right-hand drive" },
]

test("fitsByProduct: a product's own row leads, its variants' rows are kept", () => {
  const fits = fitsByProduct(
    [
      row("verified", { productId: "p1", exceptVariants: ["v9"] }),
      row("verified", { id: "p1:v2", productId: "p1", variantId: "v2" }),
    ],
    false
  )
  assert.deepEqual(fits.get("p1"), {
    view: { label: "Verified fit", tone: "fit" },
    own: true,
    variants: [{ id: "v2", view: { label: "Verified fit", tone: "fit" } }],
    exceptVariants: ["v9"],
  })
})

test("fitsByProduct: variant-only fits lead with the best verdict", () => {
  const fits = fitsByProduct(
    [
      row("conditional", { id: "a", productId: "p2", variantId: "lhd", conditions: "LCI only" }),
      row("verified", { id: "b", productId: "p2", variantId: "rhd" }),
    ],
    false
  )
  assert.equal(fits.get("p2")?.view.tone, "fit")
  assert.equal(fits.get("p2")?.own, false)
})

test("fitsByProduct: incompatible never fits; unknown only when asked", () => {
  const rows = [row("incompatible", { productId: "p3" }), row("unknown", { productId: "p4" })]
  assert.equal(fitsByProduct(rows, false).size, 0)
  assert.deepEqual([...fitsByProduct(rows, true).keys()], ["p4"])
  assert.equal(fitsByProduct(null, false).size, 0)
})

test("fitCard: an option whose own verdict is conditional is never shown as plainly verified", () => {
  const fit = fitsByProduct(
    [
      row("verified", { id: "own", productId: "p" }),
      row("conditional", { id: "r", productId: "p", variantId: "rhd", conditions: "Needs bracket B" }),
    ],
    false
  ).get("p")!
  const card = fitCard(fit, variants)
  assert.equal(card.label, "Verified fit")
  assert.deepEqual(card.options, ["Right-hand drive: fits with conditions (Needs bracket B)"])
})

test("fitCard: an option whose own verdict is unknown is named as not confirmed", () => {
  const fit = fitsByProduct(
    [row("verified", { id: "own", productId: "p" }), row("unknown", { id: "r", productId: "p", variantId: "rhd" })],
    true
  ).get("p")!
  assert.deepEqual(fitCard(fit, variants).options, ["Right-hand drive: fit not confirmed"])
  assert.deepEqual(fitCard(fit, []).options, ["Fit varies by option"])
})

test("fitCard: excluded options are named; unknown titles fall back to a plain warning", () => {
  const fit = fitsByProduct([row("verified", { productId: "p", exceptVariants: ["lhd"] })], false).get("p")!
  assert.deepEqual(fitCard(fit, variants).options, ["Not confirmed to fit: Left-hand drive"])
  assert.deepEqual(fitCard(fit, []).options, ["Not every option is confirmed to fit"])
})

test("fitCard: a variant-only fit names the options it covers and any that differ", () => {
  const fit = fitsByProduct(
    [
      row("verified", { id: "a", productId: "p", variantId: "rhd" }),
      row("conditional", { id: "b", productId: "p", variantId: "lhd", conditions: "LCI only" }),
    ],
    false
  ).get("p")!
  assert.deepEqual(fitCard(fit, variants).options, [
    "Fits: Right-hand drive, Left-hand drive",
    "Left-hand drive: fits with conditions (LCI only)",
  ])
  assert.deepEqual(fitCard(fit).options, ["Fits some options only", "Fit varies by option"])
})

test("fitCard: a whole-product fit with nothing differing says only the verdict", () => {
  const fit = fitsByProduct([row("conditional", { productId: "p", conditions: "After 03/2021" })], false).get("p")!
  assert.deepEqual(fitCard(fit, variants), {
    label: "Fits with conditions",
    tone: "conditional",
    conditions: "After 03/2021",
    options: [],
  })
})

test("fitCard: an option left out only for being unconfirmed is not called incompatible", () => {
  // Go lists an unknown variant row in exceptVariants when unknown is not asked for.
  const fit = fitsByProduct([row("verified", { productId: "p", exceptVariants: ["rhd"] })], false).get("p")!
  const line = fitCard(fit, variants).options[0]
  assert.equal(line, "Not confirmed to fit: Right-hand drive")
  assert.doesNotMatch(line, /Does not fit/)
})

test("fitCard: a product row that every option overrides is not the headline", () => {
  // The product row says verified, but one option has its own conditional row
  // and the other is left out: no option on sale takes the product's verdict.
  const fit = fitsByProduct(
    [
      row("verified", { productId: "p", exceptVariants: ["lhd"] }),
      row("conditional", { id: "b", productId: "p", variantId: "rhd", conditions: "Needs the clip kit" }),
    ],
    false
  ).get("p")!
  assert.deepEqual(fitCard(fit, variants), {
    label: "Fits with conditions",
    tone: "conditional",
    conditions: "Needs the clip kit",
    options: ["Fits: Right-hand drive", "Not confirmed to fit: Left-hand drive"],
  })
})

test("fitCard: a product row with every option left out is not a fit", () => {
  const fit = fitsByProduct([row("verified", { productId: "p", exceptVariants: ["rhd", "lhd"] })], false).get("p")!
  assert.deepEqual(fitCard(fit, variants), {
    label: "Fit not confirmed",
    tone: "unconfirmed",
    options: ["Not confirmed to fit: Right-hand drive, Left-hand drive"],
  })
})

test("fitsNoOption: a product row every option overrides with no fit of its own fits nothing", () => {
  const none = fitsByProduct([row("verified", { productId: "p", exceptVariants: ["rhd", "lhd"] })], false).get("p")!
  assert.equal(fitsNoOption(none, variants), true)
  // One option still takes the product's row.
  const some = fitsByProduct([row("verified", { productId: "p", exceptVariants: ["lhd"] })], false).get("p")!
  assert.equal(fitsNoOption(some, variants), false)
  // One option fits on its own row.
  const own = fitsByProduct(
    [
      row("verified", { productId: "p", exceptVariants: ["lhd"] }),
      row("conditional", { id: "b", productId: "p", variantId: "rhd" }),
    ],
    false
  ).get("p")!
  assert.equal(fitsNoOption(own, variants), false)
  // Options unknown to the page: nothing can be said, so nothing is dropped.
  assert.equal(fitsNoOption(none, []), false)
})
