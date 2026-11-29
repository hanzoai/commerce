import { test } from "node:test"
import assert from "node:assert/strict"
import { productPageImages } from "./page-data.ts"

test("a missing product is not-found (null) and nothing reads it", () => {
  assert.equal(productPageImages(undefined), null)
  assert.equal(productPageImages(null, "v_1"), null)
})

test("a product shows its images, narrowed by the chosen variant", () => {
  const product = {
    images: [{ id: "a" }, { id: "b" }],
    variants: [{ id: "v", images: [{ id: "b" }] }],
  }
  assert.deepEqual(productPageImages(product), [{ id: "a" }, { id: "b" }])
  assert.deepEqual(productPageImages(product, "v"), [{ id: "b" }])
  assert.deepEqual(productPageImages({ images: null, variants: null }), [])
})
