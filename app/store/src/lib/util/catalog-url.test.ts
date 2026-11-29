import assert from "node:assert/strict"
import { test } from "node:test"

import {
  catalogHref,
  catalogQuery,
  isRefined,
  pageWindow,
  parseCatalogState,
  totalPages,
} from "./catalog-url.ts"

test("empty params give the defaults", () => {
  assert.deepEqual(parseCatalogState({}), {
    q: "",
    sortBy: "created_at",
    page: 1,
    collection: undefined,
    category: undefined,
  })
})

test("malformed page and sort are repaired, not trusted", () => {
  for (const page of ["abc", "-2", "0", "1.5", "9999999999", "", "NaN"]) {
    assert.equal(parseCatalogState({ page }).page, 1, page)
  }
  assert.equal(parseCatalogState({ page: "3" }).page, 3)
  assert.equal(parseCatalogState({ sortBy: "drop table" }).sortBy, "created_at")
  assert.equal(parseCatalogState({ sortBy: "price_desc" }).sortBy, "price_desc")
})

test("repeated params use the first value", () => {
  assert.equal(parseCatalogState({ q: ["brake", "pad"] }).q, "brake")
})

test("q is trimmed and capped", () => {
  assert.equal(parseCatalogState({ q: "  pads  " }).q, "pads")
  assert.equal(parseCatalogState({ q: "x".repeat(500) }).q.length, 100)
})

test("handles that are not slugs are dropped", () => {
  assert.equal(parseCatalogState({ collection: "../etc" }).collection, undefined)
  assert.equal(parseCatalogState({ category: "a b" }).category, undefined)
  assert.equal(parseCatalogState({ collection: "wheels-18" }).collection, "wheels-18")
})

test("defaults are omitted and key order is fixed", () => {
  const s = parseCatalogState({})
  assert.equal(catalogQuery(s), "")
  assert.equal(
    catalogQuery({ ...s, page: 2, q: "pad", sortBy: "price_asc" }),
    "q=pad&sortBy=price_asc&page=2"
  )
})

test("a state round-trips through its own URL", () => {
  const state = {
    q: "front pads",
    sortBy: "price_desc" as const,
    page: 4,
    collection: "brakes",
    category: "discs",
  }
  const qs = new URLSearchParams(catalogQuery(state))
  assert.deepEqual(parseCatalogState(Object.fromEntries(qs)), state)
})

test("changing a refinement returns to page 1; paging does not", () => {
  const s = parseCatalogState({ page: "5", q: "pad" })
  assert.equal(catalogHref("/us/store", s, { sortBy: "price_asc" }), "/us/store?q=pad&sortBy=price_asc")
  assert.equal(catalogHref("/us/store", s, { collection: "brakes" }), "/us/store?q=pad&collection=brakes")
  assert.equal(catalogHref("/us/store", s, { page: 6 }), "/us/store?q=pad&page=6")
  assert.equal(catalogHref("/us/store", s, { q: "" }), "/us/store")
})

test("isRefined and totalPages", () => {
  assert.equal(isRefined(parseCatalogState({})), false)
  assert.equal(isRefined(parseCatalogState({ q: "x" })), true)
  assert.equal(isRefined(parseCatalogState({ sortBy: "price_asc" })), false)
  assert.equal(totalPages(0, 12), 0)
  assert.equal(totalPages(12, 12), 1)
  assert.equal(totalPages(13, 12), 2)
})

test("pageWindow shows first, last and a window, with gaps marked", () => {
  assert.deepEqual(pageWindow(1, 1), [1])
  assert.deepEqual(pageWindow(2, 5), [1, 2, 3, 4, 5])
  assert.deepEqual(pageWindow(1, 10), [1, 2, 3, 4, "gap", 10])
  assert.deepEqual(pageWindow(5, 10), [1, "gap", 4, 5, 6, "gap", 10])
  assert.deepEqual(pageWindow(10, 10), [1, "gap", 7, 8, 9, 10])
})
