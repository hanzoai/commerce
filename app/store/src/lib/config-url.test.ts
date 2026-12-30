import assert from "node:assert/strict"
import test from "node:test"
import {
  DEFAULT_COMMERCE_API_URL,
  DEFAULT_IAM_URL,
  resolveCommerceApiUrl,
  resolveConfiguredBaseUrl,
  resolveDefaultRegion,
  resolveStoreClientId,
  resolveIamUrl,
  resolvePublishableKey,
} from "./config-url.ts"

test("defaults to the canonical api.hanzo.ai/v1/commerce endpoint, never dead api.commerce.hanzo.ai", () => {
  assert.equal(resolveCommerceApiUrl({} as NodeJS.ProcessEnv), "https://api.hanzo.ai/v1/commerce")
  assert.equal(DEFAULT_COMMERCE_API_URL, "https://api.hanzo.ai/v1/commerce")
})

test("trims whitespace and trailing slashes from configured HANZO_COMMERCE_API_URL", () => {
  assert.equal(
    resolveCommerceApiUrl({ HANZO_COMMERCE_API_URL: "  http://127.0.0.1:9800///  " } as NodeJS.ProcessEnv),
    "http://127.0.0.1:9800"
  )
})

test("ignores blank HANZO_COMMERCE_API_URL values", () => {
  assert.equal(resolveCommerceApiUrl({ HANZO_COMMERCE_API_URL: "   " } as NodeJS.ProcessEnv), DEFAULT_COMMERCE_API_URL)
})

test("runtime STORE_* keys override NEXT_PUBLIC_* fallbacks for container deployments", () => {
  assert.equal(resolveDefaultRegion({} as NodeJS.ProcessEnv), "us")
  assert.equal(resolveDefaultRegion({ NEXT_PUBLIC_DEFAULT_REGION: "DE" } as NodeJS.ProcessEnv), "de")
  assert.equal(
    resolveDefaultRegion({ STORE_DEFAULT_REGION: "IE", NEXT_PUBLIC_DEFAULT_REGION: "us" } as NodeJS.ProcessEnv),
    "ie"
  )

  assert.equal(resolvePublishableKey({} as NodeJS.ProcessEnv), undefined)
  assert.equal(
    resolvePublishableKey({ HANZO_COMMERCE_PUBLISHABLE_KEY: "pk_live_1", NEXT_PUBLIC_HANZO_COMMERCE_KEY: "pk_old" } as NodeJS.ProcessEnv),
    "pk_live_1"
  )

  assert.equal(resolveConfiguredBaseUrl({} as NodeJS.ProcessEnv), undefined)
  assert.equal(
    resolveConfiguredBaseUrl({ STORE_BASE_URL: "https://carbondistrict.ie///" } as NodeJS.ProcessEnv),
    "https://carbondistrict.ie"
  )
})

test("resolves the IAM issuer and the shop's application", () => {
  assert.equal(DEFAULT_IAM_URL, "https://hanzo.ai")
  assert.equal(resolveIamUrl({} as NodeJS.ProcessEnv), "https://hanzo.ai")
  assert.equal(
    resolveIamUrl({ STORE_IAM_URL: "  https://id.example.org///  " } as NodeJS.ProcessEnv),
    "https://id.example.org"
  )
  assert.equal(resolveStoreClientId({} as NodeJS.ProcessEnv), undefined)
  assert.equal(
    resolveStoreClientId({ STORE_IAM_CLIENT_ID: " carbon-store " } as NodeJS.ProcessEnv),
    "carbon-store"
  )
})
