import assert from "node:assert/strict"
import { test } from "node:test"
import { paidOrderRoute } from "./paid.ts"

test("a paid basket found anywhere in the shop leads to its order", () => {
  assert.equal(paidOrderRoute("cart_1", "/ie/store"), "/ie/order/cart_1/confirmed")
  assert.equal(paidOrderRoute("cart_1", "/"), "/order/cart_1/confirmed")
})

test("an order page already open is left alone", () => {
  assert.equal(paidOrderRoute("cart_1", "/ie/order/cart_1/confirmed"), null)
})
