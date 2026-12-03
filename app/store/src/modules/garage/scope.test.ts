import { test } from "node:test"
import assert from "node:assert/strict"

import { unmatched, withinScope } from "./scope.ts"

const ids = new Set(["p1", "p2", "p3"])

test("a catalogue that kept to the eligible ids is accepted", () => {
  assert.equal(withinScope([{ id: "p1" }, { id: "p3" }], 2, ids), true)
  assert.equal(withinScope([], 0, ids), true)
})

test("a product outside the set refuses the answer", () => {
  assert.equal(withinScope([{ id: "p1" }, { id: "p9" }], 2, ids), false)
  assert.equal(withinScope([{ id: undefined }], 1, ids), false)
})

test("a total larger than the set refuses it even when this page looks right", () => {
  assert.equal(withinScope([{ id: "p1" }], 30, ids), false)
})

test("unmatched counts eligible parts the unfiltered list did not return", () => {
  assert.equal(unmatched(2, ids, false), 1)
  assert.equal(unmatched(3, ids, false), 0)
  assert.equal(unmatched(1, ids, true), 0) // a search narrows on purpose
})
