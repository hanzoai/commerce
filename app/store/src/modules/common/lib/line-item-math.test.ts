import assert from "node:assert/strict"
import test from "node:test"
import { lineTotalPricing, lineUnitPricing } from "./line-item-math.ts"

test("lineTotalPricing returns null when total is absent and avoids divide-by-zero when original is 0", () => {
  assert.equal(lineTotalPricing(undefined, 100), null)
  assert.equal(lineTotalPricing(null, 100), null)
  assert.deepEqual(lineTotalPricing(-10, 0), {
    currentPrice: -10,
    originalPrice: null,
    percentageDiff: 0,
  })
  assert.deepEqual(lineTotalPricing(449.99, 529.99), {
    currentPrice: 449.99,
    originalPrice: 529.99,
    percentageDiff: 15,
  })
})

test("lineUnitPricing refuses zero or negative quantity so it never renders NaN or Infinity", () => {
  assert.equal(lineUnitPricing(100, 120, 0), null)
  assert.equal(lineUnitPricing(100, 120, -2), null)
  assert.equal(lineUnitPricing(undefined, 120, 2), null)
  assert.deepEqual(lineUnitPricing(-10, 0, 2), {
    unitPrice: -5,
    originalUnitPrice: null,
    percentageDiff: 0,
  })
  assert.deepEqual(lineUnitPricing(800, 1000, 2), {
    unitPrice: 400,
    originalUnitPrice: 500,
    percentageDiff: 20,
  })
})
