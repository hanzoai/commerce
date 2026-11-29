import assert from "node:assert/strict"
import { test } from "node:test"
import { paymentStateOf } from "./payment-state.ts"

const cart = (...statuses: string[]) => ({
  payment_collection: { payment_sessions: statuses.map((status) => ({ status })) },
})

test("authorized or captured is the only state that places an order", () => {
  assert.equal(paymentStateOf(cart("authorized")), "authorized")
  assert.equal(paymentStateOf(cart("pending", "captured")), "authorized")
})

test("a bank step outstanding is not pending", () => {
  assert.equal(paymentStateOf(cart("requires_more")), "requires_more")
})

test("pending waits, error and canceled fail, no sessions is none", () => {
  assert.equal(paymentStateOf(cart("pending")), "pending")
  assert.equal(paymentStateOf(cart("error")), "failed")
  assert.equal(paymentStateOf(cart("canceled")), "failed")
  assert.equal(paymentStateOf({}), "none")
})
