import assert from "node:assert/strict"
import { test } from "node:test"

import { capability } from "./capability.ts"

const book = (n: number) => async () => ({ ok: true as const, vehicles: Array.from({ length: n }, (_, i) => ({ id: `v${i}` })) })

test("a shop with vehicles offers fitment, a shop with none does not", async () => {
  assert.equal(await capability(book(1))(), true)
  assert.equal(await capability(book(0))(), false)
})

test("a book that cannot be read offers nothing and is asked again", async () => {
  let calls = 0
  const offered = capability(async () =>
    ++calls === 1 ? { ok: false as const } : book(2)()
  )
  assert.equal(await offered(), false)
  assert.equal(await offered(), true)
  assert.equal(await offered(), true)
  assert.equal(calls, 2)
})
