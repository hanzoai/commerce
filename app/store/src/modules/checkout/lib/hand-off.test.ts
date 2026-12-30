import assert from "node:assert/strict"
import { test } from "node:test"
import { hostedAddress } from "./hand-off.ts"

test("a session with no address keeps the buyer on the store's checkout", () => {
  assert.equal(hostedAddress({ sessionId: "cart_1" }), null)
})

test("a hosted address is followed, and only a web address", () => {
  assert.equal(hostedAddress({ checkoutUrl: "https://shop.example/c/1" }), "https://shop.example/c/1")
  assert.throws(() => hostedAddress({ checkoutUrl: "javascript:alert(1)" }))
})
