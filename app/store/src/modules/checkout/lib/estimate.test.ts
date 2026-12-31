import assert from "node:assert/strict"
import { test } from "node:test"
import { codeNotice } from "./estimate.ts"

const code = (applicable?: boolean) => [{ code: "SAVE10", applicable }]

test("Shopify's figure is shown when it gave one", () => {
  const got = codeNotice({ available: true, discount_total: 10, total: 90, currency_code: "eur" }, code(true))
  assert.deepEqual(got, { rejected: [], figures: { discount: 10, total: 90, currency_code: "eur" }, unchecked: false, applied: true })
})

test("with no figure none is shown and no code is said to be applied", () => {
  for (const estimate of [{ available: false }, { available: true, total: 100, currency_code: "eur" }]) {
    const got = codeNotice(estimate, code())
    assert.equal(got.figures, null)
    assert.equal(got.unchecked, true)
    assert.equal(got.applied, false)
  }
})

test("a rejected code is said to be rejected and promised nothing", () => {
  const got = codeNotice({ available: true, total: 100, currency_code: "eur" }, code(false))
  assert.deepEqual(got, { rejected: ["SAVE10"], figures: null, unchecked: false, applied: false })
})

test("a store that takes payment itself has no estimate and says nothing", () => {
  assert.deepEqual(codeNotice(undefined, code()), { rejected: [], figures: null, unchecked: false, applied: true })
})
