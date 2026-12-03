import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"

import { storefrontHeaders } from "./token.ts"

const env = (e: Record<string, string>) => e as unknown as NodeJS.ProcessEnv

test("no storefront token means no Authorization header at all", () => {
  assert.equal(storefrontHeaders(env({})), null)
  assert.equal(storefrontHeaders(env({ HANZO_COMMERCE_STOREFRONT_TOKEN: "  " })), null)
})

test("the storefront token is sent as a bearer token", () => {
  assert.deepEqual(storefrontHeaders(env({ HANZO_COMMERCE_STOREFRONT_TOKEN: "pub_123" })), {
    authorization: "Bearer pub_123",
  })
})

test("fitment reads never fall back to the shopper's own credential", () => {
  // Fitment is scoped to the CALLER's org: a shopper's token would read the
  // shopper's org, not the merchant's. The data layer must not even import the
  // customer-token helper.
  const src = readFileSync(new URL("../../lib/data/fitment.ts", import.meta.url), "utf8")
  assert.doesNotMatch(src, /getAuthHeaders|_hanzo_jwt|from "\.\/cookies"/)
})

test("catalogue reads never fall back to the shopper's own credential", () => {
  for (const file of ["catalogue.ts", "products.ts", "collections.ts", "regions.ts"]) {
    const src = readFileSync(new URL(`../../lib/data/${file}`, import.meta.url), "utf8")
    assert.doesNotMatch(src, /getAuthHeaders|_hanzo_jwt|from "\.\/cookies"/, file)
  }
})
