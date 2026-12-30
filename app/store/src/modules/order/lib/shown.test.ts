import assert from "node:assert/strict"
import { test } from "node:test"
import { isTestOrder, shown } from "./shown.ts"

test("a missing value reads as missing", () => {
  assert.equal(shown(undefined), "-")
  assert.equal(shown("", "  "), "-")
  assert.equal(shown("Ann", ""), "Ann")
  assert.equal(shown("Ann", "Shopper"), "Ann Shopper")
})

test("only an order marked test is one", () => {
  assert.equal(isTestOrder({ test: true }), true)
  assert.equal(isTestOrder({}), false)
})
