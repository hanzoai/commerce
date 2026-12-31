import assert from "node:assert/strict"
import { test } from "node:test"

import { capability } from "./capability.ts"

const book = (n: number) => async () => ({ ok: true, vehicles: Array.from({ length: n }, (_, i) => ({ id: `v${i}` })) })

test("a shop with vehicles has fitment, a shop with none has not", async () => {
  assert.equal(await capability(book(1))(), "yes")
  assert.equal(await capability(book(0))(), "no")
})

test("a book that could not be read is not a shop without one, and is asked again", async () => {
  let calls = 0
  const offered = capability(async () => (++calls === 1 ? { ok: false } : book(2)()))
  assert.equal(await offered(), "unknown")
  assert.equal(await offered(), "yes")
  assert.equal(await offered(), "yes")
  assert.equal(calls, 2)
})
