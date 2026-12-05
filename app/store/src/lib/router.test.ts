import assert from "node:assert/strict"
import test from "node:test"
import { internal, move } from "./router.ts"

test("internal recognizes root-relative paths and rejects external or protocol-relative URLs", () => {
  assert.equal(internal("/ie/store"), true)
  assert.equal(internal("/"), true)
  assert.equal(internal("//evil.example/foo"), false)
  assert.equal(internal("https://hanzo.ai"), false)
  assert.equal(internal("mailto:hi@hanzo.ai"), false)
})

test("move decides push, replace, stay, or leave deterministically", () => {
  assert.equal(move("https://hanzo.ai", "/ie/store", "push"), "leave")
  assert.equal(move("/ie/store", "/ie/store", "push"), "stay")
  assert.equal(move("/ie/store", "/ie/store", "replace"), "replace")
  assert.equal(move("/ie/cart", "/ie/store", "push"), "push")
  assert.equal(move("/ie/cart?x=1", "/ie/cart", "push"), "push")
})
