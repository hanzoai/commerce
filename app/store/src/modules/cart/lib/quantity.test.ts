import assert from "node:assert/strict"
import { test } from "node:test"
import { quantityOptions } from "./quantity.ts"

test("each quantity is offered once", () => {
  const options = quantityOptions(1)
  assert.deepEqual(options, [...new Set(options)])
})

test("a line already above the limit still shows what the cart holds", () => {
  // A guest cart merged into a signed-in one can hold more than the select
  // offers; a select with no matching option renders the first one and the
  // person sees "1" for a line the server will charge for 14.
  assert.ok(quantityOptions(14).includes(14))
})

test("options are ascending", () => {
  const options = quantityOptions(3)
  assert.deepEqual(options, [...options].sort((a, b) => a - b))
})

test("inventory caps what can be added, never what is already held", () => {
  assert.deepEqual(quantityOptions(2, 3), [1, 2, 3])
  assert.deepEqual(quantityOptions(5, 3), [1, 2, 3, 5])
})
