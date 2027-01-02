import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"

import { storefrontHeaders } from "./token.ts"

const env = (e: Record<string, string>) => e as unknown as NodeJS.ProcessEnv

test("no publishable key means no header at all", () => {
  assert.equal(storefrontHeaders(env({})), null)
  assert.equal(storefrontHeaders(env({ HANZO_COMMERCE_PUBLISHABLE_KEY: "  " })), null)
})

test("the publishable key is sent in its own header", () => {
  assert.deepEqual(storefrontHeaders(env({ HANZO_COMMERCE_PUBLISHABLE_KEY: "pk-1" })), {
    "x-publishable-api-key": "pk-1",
  })
})

test("fitment reads never fall back to the shopper's own credential", () => {
  // Fitment is scoped to the CALLER's org: a shopper's token would read the
  // shopper's org, not the merchant's. The data layer must not even import the
  // customer-token helper.
  const src = readFileSync(new URL("../../lib/data/fitment.ts", import.meta.url), "utf8")
  assert.doesNotMatch(src, /getAuthHeaders|_hanzo_jwt|from "\.\/cookies"/)
})
