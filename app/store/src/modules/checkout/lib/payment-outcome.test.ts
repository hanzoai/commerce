import assert from "node:assert/strict"
import { test } from "node:test"
import { outcomeOf } from "./payment-outcome.ts"

test("an authorized intent places the order and shows no error", () => {
  for (const status of ["requires_capture", "succeeded"]) {
    assert.deepEqual(outcomeOf({ paymentIntent: { status } }), {
      action: "place",
      message: null,
    })
  }
})

test("an error that carries an authorized intent still places, silently", () => {
  // Stripe reports some post-authorization failures as an error whose intent
  // already succeeded. The charge is real, so the order is placed and the
  // person is not shown a failure for money that was taken.
  const out = outcomeOf({
    error: { message: "Network error", payment_intent: { status: "succeeded" } },
  })
  assert.deepEqual(out, { action: "place", message: null })
})

test("a declined card is a failure with its reason, and is retryable", () => {
  const out = outcomeOf({
    error: { type: "card_error", message: "Your card was declined." },
  })
  assert.deepEqual(out, { action: "fail", message: "Your card was declined." })
})

test("3DS left unfinished says so instead of spinning forever", () => {
  const out = outcomeOf({ paymentIntent: { status: "requires_action" } })
  assert.equal(out.action, "fail")
  assert.match(out.message ?? "", /authenticat/i)
})

test("a dropped connection is uncertain: re-read the server, do not retry", () => {
  const out = outcomeOf({
    error: { type: "api_connection_error", message: "Network error" },
  })
  assert.equal(out.action, "recover")
})

test("an intent still processing is uncertain", () => {
  assert.equal(outcomeOf({ paymentIntent: { status: "processing" } }).action, "recover")
})

test("an empty answer is uncertain, never a success", () => {
  assert.equal(outcomeOf({}).action, "recover")
})

import { recoveryOf } from "./payment-outcome.ts"

test("recovery: an authorized intent places the order", () => {
  for (const status of ["requires_capture", "succeeded"]) {
    assert.equal(recoveryOf({ status }).action, "place")
  }
})

test("recovery: a definite no fails with a reason and frees the form", () => {
  for (const status of ["requires_payment_method", "canceled"]) {
    const r = recoveryOf({ status })
    assert.equal(r.action, "fail")
    assert.ok(r.message)
  }
})

test("recovery: processing, requires_action and no answer stay uncertain", () => {
  for (const status of ["processing", "requires_action", "requires_confirmation"]) {
    assert.equal(recoveryOf({ status }).action, "uncertain")
  }
  assert.equal(recoveryOf(undefined).action, "uncertain")
})
