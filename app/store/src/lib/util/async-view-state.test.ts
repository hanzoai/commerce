import assert from "node:assert/strict"
import test from "node:test"
import { resolveAsyncViewState } from "./async-view-state.ts"

test("resolveAsyncViewState returns loading only while loading with no error and no data", () => {
  assert.equal(
    resolveAsyncViewState({ data: undefined, loading: true, error: null }),
    "loading"
  )
})

test("resolveAsyncViewState never spins when an error occurred (even if data is undefined)", () => {
  assert.equal(
    resolveAsyncViewState({
      data: undefined,
      loading: false,
      error: new Error("HTTP 401"),
    }),
    "error"
  )
  assert.equal(
    resolveAsyncViewState({
      data: undefined,
      loading: true,
      error: new Error("HTTP 503"),
    }),
    "error"
  )
})

test("resolveAsyncViewState returns empty rather than loading once settled with null/undefined", () => {
  assert.equal(
    resolveAsyncViewState({ data: undefined, loading: false, error: null }),
    "empty"
  )
  assert.equal(
    resolveAsyncViewState({ data: null, loading: false, error: null }),
    "empty"
  )
})

test("resolveAsyncViewState returns ready when data is present without error", () => {
  assert.equal(
    resolveAsyncViewState({ data: { id: "prod_1" }, loading: false, error: null }),
    "ready"
  )
  assert.equal(
    resolveAsyncViewState({ data: { id: "prod_1" }, loading: true, error: null }),
    "ready"
  )
})
