import assert from "node:assert/strict"
import test from "node:test"
import { fitmentPath } from "../../../../packages/sdk/src/store/fitment-path.ts"

const resolveUrl = (baseUrl: string, input: string): string => {
  const base = new URL(baseUrl)
  const fullPath = `${base.pathname.replace(/\/$/, "")}/${input.replace(/^\//, "")}`
  return new URL(fullPath, base.origin).toString()
}

test("fitmentPath avoids doubling /v1 when baseUrl already mounts /v1/commerce", () => {
  assert.equal(
    resolveUrl("https://api.hanzo.ai/v1/commerce", fitmentPath("https://api.hanzo.ai/v1/commerce", "/vehicle")),
    "https://api.hanzo.ai/v1/commerce/vehicle"
  )
  assert.equal(
    resolveUrl("https://api.hanzo.ai/v1/commerce/", fitmentPath("https://api.hanzo.ai/v1/commerce/", "/fitment/eligible")),
    "https://api.hanzo.ai/v1/commerce/fitment/eligible"
  )
  assert.equal(
    resolveUrl("http://127.0.0.1:9810", fitmentPath("http://127.0.0.1:9810", "/vehicle")),
    "http://127.0.0.1:9810/v1/vehicle"
  )
  assert.equal(
    resolveUrl("http://127.0.0.1:9810", fitmentPath("http://127.0.0.1:9810", "/fitment/eligible")),
    "http://127.0.0.1:9810/v1/fitment/eligible"
  )
})
