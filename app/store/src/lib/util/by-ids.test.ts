import { test } from "node:test"
import assert from "node:assert/strict"

import { byIds } from "./by-ids.ts"

const p = (id: string) => ({ id })

test("keeps only products whose id was asked for, a page of ids at a time", async () => {
  const asked: string[][] = []
  const ids = Array.from({ length: 120 }, (_, i) => `p${i}`)
  const r = await byIds(ids, 50, async (chunk) => {
    asked.push(chunk)
    return [...chunk.slice(0, 2).map(p), p("stranger")]
  })
  assert.deepEqual(asked.map((c) => c.length), [50, 50, 20])
  assert.equal(r.complete, true)
  assert.deepEqual([...r.products.keys()], ["p0", "p1", "p50", "p51", "p100", "p101"])
})

test("a page that throws makes the answer incomplete", async () => {
  const r = await byIds(["a", "b"], 1, async (chunk) => {
    if (chunk[0] === "b") throw new Error("503")
    return chunk.map(p)
  })
  assert.equal(r.complete, false)
  assert.deepEqual([...r.products.keys()], ["a"])
})

test("a catalogue that cannot be asked at all (no region) is incomplete, not empty", async () => {
  const r = await byIds(["a"], 50, async () => null)
  assert.equal(r.complete, false)
  assert.equal(r.products.size, 0)
})
