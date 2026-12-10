import { test } from "node:test"
import assert from "node:assert/strict"

import {
  MAX_SAVED,
  forgetBuild,
  parseSaved,
  readSaved,
  saveBuild,
  writeSaved,
  type Shelf,
} from "./saved.ts"

const Q = "?v=examplar.series-3.g80&p=var_1%2Cvar_2&b=900"

const memory = (): Shelf & { value: string | null } => {
  const s = {
    value: null as string | null,
    read: () => s.value,
    write: (v: string) => {
      s.value = v
    },
  }
  return s
}

test("saveBuild stores the canonical query, newest first, without repeats", () => {
  let list = saveBuild([], Q, "G80 · 2 parts", 1)
  list = saveBuild(list, "?v=sampleco.roadster.r1", "Roadster", 2)
  list = saveBuild(list, Q, "G80 · 2 parts", 3)
  assert.deepEqual(
    list.map((s) => [s.query, s.savedAt]),
    [
      [Q, 3],
      ["?v=sampleco.roadster.r1", 2],
    ]
  )
})

test("a saved entry holds only what a build link holds", () => {
  const list = saveBuild([], `${Q}&email=me%40example.com&name=Pat`, "G80", 1)
  assert.equal(list[0].query, Q)
})

test("a build with no vehicle is not saved", () => {
  assert.deepEqual(saveBuild([], "?p=var_1", "nothing", 1), [])
})

test("the list is capped", () => {
  let list = [] as ReturnType<typeof saveBuild>
  for (let i = 0; i < MAX_SAVED + 3; i++) list = saveBuild(list, `?v=veh.${i}`, `${i}`, i)
  assert.equal(list.length, MAX_SAVED)
  assert.equal(list[0].query, `?v=veh.${MAX_SAVED + 2}`)
})

test("forgetBuild removes one entry", () => {
  const list = saveBuild(saveBuild([], Q, "a", 1), "?v=other", "b", 2)
  assert.deepEqual(forgetBuild(list, Q).map((s) => s.query), ["?v=other"])
})

test("parseSaved drops malformed entries and re-spells the rest", () => {
  const raw = JSON.stringify([
    { query: "?b=900&p=var_1,var_2&v=examplar.series-3.g80", title: "x", savedAt: 5 },
    { query: Q, title: "duplicate", savedAt: 6 },
    { query: "?p=var_1", title: "no vehicle" },
    { query: 7, title: "bad" },
    null,
  ])
  assert.deepEqual(parseSaved(raw), [{ query: Q, title: "x", savedAt: 5 }])
  assert.deepEqual(parseSaved("{not json"), [])
  assert.deepEqual(parseSaved(JSON.stringify({ query: Q })), [])
  assert.deepEqual(parseSaved(null), [])
})

test("a write storage keeps is reported kept, and reads back", () => {
  const shelf = memory()
  const list = saveBuild([], Q, "G80", 1)
  assert.equal(writeSaved(shelf, list), true)
  assert.deepEqual(readSaved(shelf), list)
})

test("storage that refuses is reported, and reads as empty", () => {
  const throwing: Shelf = {
    read: () => {
      throw new Error("SecurityError")
    },
    write: () => {
      throw new Error("QuotaExceededError")
    },
  }
  assert.equal(writeSaved(throwing, saveBuild([], Q, "G80", 1)), false)
  assert.deepEqual(readSaved(throwing), [])
  const forgetful: Shelf = { read: () => null, write: () => {} }
  assert.equal(writeSaved(forgetful, saveBuild([], Q, "G80", 1)), false)
})
