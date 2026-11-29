import { test } from "node:test"
import assert from "node:assert/strict"
import { imagesForVariant } from "./variant-images.ts"

const images = [{ id: "a" }, { id: "b" }, { id: "c" }]

test("a variant's own images narrow the gallery", () => {
  assert.deepEqual(imagesForVariant(images, [{ id: "v", images: [{ id: "b" }] }], "v"), [{ id: "b" }])
})

test("a variant with no images, an unknown id, or no id keeps all product images", () => {
  assert.equal(imagesForVariant(images, [{ id: "v" }], "v"), images)
  assert.equal(imagesForVariant(images, [{ id: "v", images: [] }], "v"), images)
  assert.equal(imagesForVariant(images, [{ id: "v" }], "zzz"), images)
  assert.equal(imagesForVariant(images, [{ id: "v" }]), images)
})

test("images that match nothing never empty the gallery", () => {
  assert.equal(imagesForVariant(images, [{ id: "v", images: [{ id: "x" }] }], "v"), images)
})
