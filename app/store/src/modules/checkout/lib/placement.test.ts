import assert from "node:assert/strict"
import { test } from "node:test"
import { placementOf } from "./placement.ts"

test("a placed order goes to its confirmation under the shipping country", () => {
  const p = placementOf({
    type: "order",
    order: { id: "order_1", shipping_address: { country_code: "IE" } },
  })
  assert.deepEqual(p, { kind: "placed", path: "/ie/order/order_1/confirmed" })
})

test("an order with no shipping country never routes to /undefined", () => {
  const p = placementOf(
    { type: "order", order: { id: "order_1", shipping_address: null } },
    "ie"
  )
  assert.deepEqual(p, { kind: "placed", path: "/ie/order/order_1/confirmed" })
})

test("a completion that answers a cart says why it is not an order", () => {
  const p = placementOf({
    type: "cart",
    cart: {},
    error: { message: "Payment not authorized" },
  })
  assert.deepEqual(p, { kind: "incomplete", message: "Payment not authorized" })
})

test("a completion that answers a cart with no reason still says something", () => {
  const p = placementOf({ type: "cart", cart: {} })
  assert.equal(p.kind, "incomplete")
  assert.notEqual((p as { message: string }).message, "")
})

test("the fallback message makes no claim about money", () => {
  const p = placementOf({ type: "cart", cart: {} })
  assert.doesNotMatch((p as { message: string }).message, /charg|account|paid/i)
})
