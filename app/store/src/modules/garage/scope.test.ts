import { test } from "node:test"
import assert from "node:assert/strict"

import { stringify } from "qs"

import { MAX_ID_QUERY_BYTES, compareIds, compareKeep, idsFitQuery, unmatched, withinScope } from "./scope.ts"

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

test("the id filter is bounded by its encoded size, not a guessed count", () => {
  const ids = (n: number, len: number) =>
    Array.from({ length: n }, (_, i) => String(i).padStart(len, "x"))
  assert.equal(idsFitQuery(ids(50, 30)), true)
  assert.equal(idsFitQuery(ids(200, 30)), false) // ~9KB encoded
  const fits = ids(400, 4).filter((_, i, all) => idsFitQuery(all.slice(0, i + 1)))
  assert.ok(stringify({ id: fits }).length <= MAX_ID_QUERY_BYTES)
})

test("compareIds: the parts that fit, never this one, as many as one request can name", () => {
  assert.deepEqual(compareIds(["a", "self", "b"], "self"), ["a", "b"])
  const many = Array.from({ length: 2000 }, (_, i) => `prod_${i}`)
  const ids = compareIds(many, "self")
  assert.ok(ids.length > 0 && ids.length < many.length)
  assert.ok(idsFitQuery(ids))
  assert.equal(idsFitQuery(many.slice(0, ids.length + 1)), false)
})

test("compareKeep: only parts asked for, in the collection asked for, at most n", () => {
  const products = [
    { id: "a", collection_id: "c1" },
    { id: "x", collection_id: "c1" }, // never asked for
    { id: "b", collection_id: "c2" }, // another collection
    { id: "c", collection_id: "c1" },
    { id: "d", collection_id: "c1" },
  ]
  assert.deepEqual(
    compareKeep(products, ["a", "b", "c", "d"], "c1", 2).map((p) => p.id),
    ["a", "c"]
  )
  assert.deepEqual(
    compareKeep(products, ["a", "b"], undefined, 3).map((p) => p.id),
    ["a", "b"]
  )
  // And only parts the caller still counts as a fit.
  assert.deepEqual(
    compareKeep(products, ["a", "c", "d"], "c1", 2, (p) => p.id !== "a").map((p) => p.id),
    ["c", "d"]
  )
})
