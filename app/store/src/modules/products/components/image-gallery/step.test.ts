import { test } from "node:test"
import assert from "node:assert/strict"
import { step } from "./step.ts"

test("gallery navigation wraps in both directions and survives no images", () => {
  assert.equal(step(0, 1, 3), 1)
  assert.equal(step(2, 1, 3), 0)
  assert.equal(step(0, -1, 3), 2)
  assert.equal(step(0, 1, 0), 0)
})
