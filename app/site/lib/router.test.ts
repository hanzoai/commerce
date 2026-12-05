import assert from "node:assert/strict"
import { describe, it } from "node:test"
import { internal, move, normalizePath } from "./router.ts"

describe("site router", () => {
  it("normalizes trailing slashes and queries", () => {
    assert.equal(normalizePath("/"), "/")
    assert.equal(normalizePath("/learn/"), "/learn")
    assert.equal(normalizePath("/learn/installation/?tab=npm#top"), "/learn/installation")
  })

  it("classifies internal vs external moves", () => {
    assert.equal(internal("/learn"), true)
    assert.equal(internal("//external.test"), false)
    assert.equal(move("https://hanzo.ai", "/", "push"), "leave")
    assert.equal(move("/learn", "/learn", "push"), "stay")
    assert.equal(move("/learn", "/", "push"), "push")
    assert.equal(move("/learn", "/", "replace"), "replace")
  })
})
