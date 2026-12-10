import { test } from "node:test"
import assert from "node:assert/strict"

import { addEach } from "./add-each.ts"

const items = [
  { variantId: "a", title: "A" },
  { variantId: "b", title: "B" },
  { variantId: "c", title: "C" },
]

test("adds every part in order", async () => {
  const calls: string[] = []
  const r = await addEach(items, [], async (id) => void calls.push(id))
  assert.deepEqual(calls, ["a", "b", "c"])
  assert.deepEqual(r, { done: ["a", "b", "c"], failed: null })
})

test("stops at the first failure and says which part", async () => {
  const calls: string[] = []
  const r = await addEach(items, [], async (id) => {
    calls.push(id)
    if (id === "b") throw new Error("409")
  })
  assert.deepEqual(calls, ["a", "b"])
  assert.deepEqual(r.done, ["a"])
  assert.equal(r.failed?.variantId, "b")
})

test("a retry adds only what is still missing, never a second of a part", async () => {
  const calls: string[] = []
  const r = await addEach(items, ["a"], async (id) => void calls.push(id))
  assert.deepEqual(calls, ["b", "c"])
  assert.deepEqual(r, { done: ["a", "b", "c"], failed: null })
})
