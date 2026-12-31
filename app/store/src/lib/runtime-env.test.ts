import assert from "node:assert/strict"
import test from "node:test"
import { normalizeSpaConfig } from "./runtime-env.ts"

test("normalizeSpaConfig maps camelCase SPA_* keys to UPPER_SNAKE_CASE", () => {
  const out = normalizeSpaConfig({
    v: 1,
    hanzoCommerceApiUrl: "https://api.hanzo.ai/v1/commerce",
    storeBrandName: "Acme Store",
    storeBrandAccent: "#2563eb",
    storeDefaultRegion: "eu",
    nextPublicStripeKey: "pk_test_123",
  })

  assert.equal(out.HANZO_COMMERCE_API_URL, "https://api.hanzo.ai/v1/commerce")
  assert.equal(out.STORE_BRAND_NAME, "Acme Store")
  assert.equal(out.STORE_BRAND_ACCENT, "#2563eb")
  assert.equal(out.STORE_DEFAULT_REGION, "eu")
  assert.equal(out.NEXT_PUBLIC_STRIPE_KEY, "pk_test_123")
  assert.equal(out.v, undefined)
})

test("normalizeSpaConfig preserves direct UPPER_SNAKE_CASE keys", () => {
  const out = normalizeSpaConfig({
    STORE_BRAND_NAME: "Direct Brand",
    HANZO_COMMERCE_API_URL: "/v1/commerce",
  })

  assert.equal(out.STORE_BRAND_NAME, "Direct Brand")
  assert.equal(out.HANZO_COMMERCE_API_URL, "/v1/commerce")
})

test("a value spa serve emits as JSON true still reaches the storefront", () => {
  assert.equal(normalizeSpaConfig({ storeIndexable: true }).STORE_INDEXABLE, "true")
})
