import assert from "node:assert/strict"
import { test } from "node:test"

import {
  catalogHref,
  canonicalUrl,
  catalogListParams,
  catalogQuery,
  isRefined,
  pageWindow,
  parseCatalogState,
  totalPages,
  vehiclePartsHref,
} from "./catalog-url.ts"

test("empty params give the defaults", () => {
  assert.deepEqual(parseCatalogState({}), {
    q: "",
    page: 1,
    collection: undefined,
    category: undefined,
    vehicle: undefined,
    unconfirmed: false,
  })
})

test("malformed page is repaired, not trusted", () => {
  for (const page of ["abc", "-2", "0", "1.5", "9999999999", "", "NaN"]) {
    assert.equal(parseCatalogState({ page }).page, 1, page)
  }
  assert.equal(parseCatalogState({ page: "3" }).page, 3)
})

test("repeated params use the first value", () => {
  assert.equal(parseCatalogState({ q: ["brake", "pad"] }).q, "brake")
})

test("q is trimmed and capped", () => {
  assert.equal(parseCatalogState({ q: "  pads  " }).q, "pads")
  assert.equal(parseCatalogState({ q: "x".repeat(500) }).q.length, 100)
})

test("handles the API supplies survive the URL unchanged", () => {
  for (const h of ["parent/child", "café", "shirts.v2", "_sale", "a b", "50%"]) {
    const href = catalogHref("/us/store", parseCatalogState({}), { category: h })
    const qs = new URLSearchParams(href.split("?")[1])
    assert.equal(parseCatalogState(Object.fromEntries(qs)).category, h, h)
  }
  assert.equal(parseCatalogState({ category: "x".repeat(300) }).category, undefined)
  assert.equal(parseCatalogState({ category: "a\nb" }).category, undefined)
})

test("defaults are omitted and key order is fixed", () => {
  const s = parseCatalogState({})
  assert.equal(catalogQuery(s), "")
  assert.equal(
    catalogQuery({ ...s, page: 2, q: "pad" }),
    "q=pad&page=2"
  )
})

test("a state round-trips through its own URL", () => {
  const state = {
    q: "front pads",
    page: 4,
    collection: "brakes",
    category: "discs",
    vehicle: "examplar.series-3.g80.saloon._.m-sport",
    unconfirmed: true,
  }
  const qs = new URLSearchParams(catalogQuery(state))
  assert.deepEqual(parseCatalogState(Object.fromEntries(qs)), state)
})

test("changing a refinement returns to page 1; paging does not", () => {
  const s = parseCatalogState({ page: "5", q: "pad" })
  assert.equal(catalogHref("/us/store", s, { q: "disc" }), "/us/store?q=disc")
  assert.equal(catalogHref("/us/store", s, { collection: "brakes" }), "/us/store?q=pad&collection=brakes")
  assert.equal(catalogHref("/us/store", s, { page: 6 }), "/us/store?q=pad&page=6")
  assert.equal(catalogHref("/us/store", s, { q: "" }), "/us/store")
})

test("isRefined and totalPages", () => {
  assert.equal(isRefined(parseCatalogState({})), false)
  assert.equal(isRefined(parseCatalogState({ q: "x" })), true)
  assert.equal(isRefined(parseCatalogState({ page: "3" })), false)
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

test("newest first is the API's descending order, with filters passed through", () => {
  const p = catalogListParams({ q: "pad" }, { collectionId: "col_1", limit: 12 })
  assert.equal(p.order, "-created_at")
  assert.deepEqual(p.collection_id, ["col_1"])
  assert.equal(p.q, "pad")
  assert.equal(p.limit, 12)
  assert.equal("category_id" in catalogListParams({ q: "" }, { limit: 12 }), false)
})

test("canonical is absolute, only with a configured base URL", () => {
  const state = parseCatalogState({ q: " pad ", page: "1", junk: "x" })
  const base = { path: "/us/store", state, count: 5, perPage: 12 }
  assert.equal(
    canonicalUrl({ ...base, baseUrl: "https://shop.example/" }),
    "https://shop.example/us/store?q=pad"
  )
  assert.equal(canonicalUrl({ ...base, baseUrl: undefined }), undefined)
  assert.equal(canonicalUrl({ ...base, baseUrl: "" }), undefined)
})

test("no canonical on a page past the end or an empty result", () => {
  const url = "https://shop.example"
  const at = (q: Record<string, string>, count: number) =>
    canonicalUrl({
      baseUrl: url,
      path: "/us/store",
      state: parseCatalogState(q),
      count,
      perPage: 12,
    })
  assert.equal(at({ page: "99" }, 30), undefined) // past the end
  assert.equal(at({ page: "2" }, 0), undefined)
  assert.equal(at({ q: "zzz" }, 0), undefined) // search miss
  assert.equal(at({ page: "3" }, 30), "https://shop.example/us/store?page=3")
  assert.equal(at({}, 0), "https://shop.example/us/store") // empty catalogue page 1 stays
})

test("a vehicle id survives the URL; anything not shaped like one is dropped", () => {
  const id = "examplar.series-3.g80.saloon.sport.sport-bumper"
  const s = parseCatalogState({ vehicle: id, q: "lip" })
  assert.equal(s.vehicle, id)
  assert.equal(catalogQuery(s), `q=lip&vehicle=${id}`)
  assert.equal(
    parseCatalogState({ vehicle: "mazda.mx-5._.café" }).vehicle,
    "mazda.mx-5._.café"
  )
  for (const bad of [
    "",
    ".g80",
    "-x",
    "Examplar.G80",
    "a b",
    "a/b",
    "a?b",
    "a\nb",
    "x".repeat(600),
  ]) {
    assert.equal(
      parseCatalogState({ vehicle: bad }).vehicle,
      undefined,
      JSON.stringify(bad)
    )
  }
})

test("a vehicle refines the list and changing it returns to page 1", () => {
  const s = parseCatalogState({ page: "3", q: "lip" })
  assert.equal(isRefined(parseCatalogState({ vehicle: "a.b.c" })), true)
  assert.equal(
    catalogHref("/us/store", s, { vehicle: "a.b.c" }),
    "/us/store?q=lip&vehicle=a.b.c"
  )
  assert.equal(
    catalogHref(
      "/us/store",
      { ...s, vehicle: "a.b.c" },
      { vehicle: undefined }
    ),
    "/us/store?q=lip"
  )
})

test("a vehicle view gets no canonical: its count is the eligible set's", () => {
  assert.equal(
    canonicalUrl({
      baseUrl: "https://shop.example",
      path: "/us/store",
      state: parseCatalogState({ vehicle: "a.b.c" }),
      count: 30,
      perPage: 12,
    }),
    undefined
  )
})

test("unconfirmed parts are a vehicle view's option only", () => {
  const v = "a.b.c"
  assert.equal(
    parseCatalogState({ vehicle: v, unconfirmed: "1" }).unconfirmed,
    true
  )
  assert.equal(parseCatalogState({ unconfirmed: "1" }).unconfirmed, false)
  assert.equal(
    parseCatalogState({ vehicle: v, unconfirmed: "yes" }).unconfirmed,
    false
  )
  const s = parseCatalogState({ vehicle: v, unconfirmed: "1", q: "lip" })
  assert.equal(catalogQuery(s), "q=lip&vehicle=a.b.c&unconfirmed=1")
  assert.equal(
    catalogHref("/us/store", s, { vehicle: undefined }),
    "/us/store?q=lip"
  )
})

test("a vehicle's parts are the store list scoped to it", () => {
  assert.equal(vehiclePartsHref("a.b.c"), "/store?vehicle=a.b.c")
})
