import { getRuntimeEnv, type RuntimeEnv } from "./runtime-env.ts"

/**
 * Runtime environment resolvers for the white-label static storefront.
 * Canonical production backend is `https://api.hanzo.ai/v1/commerce`
 * (`api.commerce.hanzo.ai` is retired). Deployments whose ingress proxies
 * `/v1/*` on the same origin can set `HANZO_COMMERCE_API_URL=/v1/commerce`.
 */
export const DEFAULT_COMMERCE_API_URL = "https://api.hanzo.ai/v1/commerce"
export const DEFAULT_STORE_REGION = "us"
export const DEFAULT_IAM_URL = "https://hanzo.ai"

const NEXT_PUBLIC_REGION_KEY = "NEXT_PUBLIC_DEFAULT_REGION"
const NEXT_PUBLIC_BASE_URL_KEY = "NEXT_PUBLIC_BASE_URL"
const NEXT_PUBLIC_COMMERCE_KEY = "NEXT_PUBLIC_HANZO_COMMERCE_KEY"
const NEXT_PUBLIC_IAM_URL_KEY = "NEXT_PUBLIC_IAM_URL"
const NEXT_PUBLIC_IAM_SERVER_URL_KEY = "NEXT_PUBLIC_IAM_SERVER_URL"

export const resolveCommerceApiUrl = (env: RuntimeEnv = getRuntimeEnv()): string => {
  const configured = env.HANZO_COMMERCE_API_URL?.trim().replace(/\/+$/, "")
  return configured || DEFAULT_COMMERCE_API_URL
}

/**
 * Resolves the Commerce API URL to an absolute URL suitable for `new URL(...)`
 * inside `@hanzo/commerce-sdk`, expanding same-origin relative paths like
 * `/v1/commerce` against `window.location.origin` in the browser.
 */
export const resolveBrowserCommerceApiUrl = (env: RuntimeEnv = getRuntimeEnv()): string => {
  const url = resolveCommerceApiUrl(env)
  if (url.startsWith("/") && typeof window !== "undefined" && window.location?.origin) {
    return `${window.location.origin}${url}`
  }
  return url
}

export const resolveDefaultRegion = (env: RuntimeEnv = getRuntimeEnv()): string => {
  const configured = (env.STORE_DEFAULT_REGION || env[NEXT_PUBLIC_REGION_KEY])?.trim().toLowerCase()
  return configured || DEFAULT_STORE_REGION
}

export const resolvePublishableKey = (env: RuntimeEnv = getRuntimeEnv()): string | undefined => {
  const configured = (env.HANZO_COMMERCE_PUBLISHABLE_KEY || env[NEXT_PUBLIC_COMMERCE_KEY])?.trim()
  return configured || undefined
}

export const resolveConfiguredBaseUrl = (env: RuntimeEnv = getRuntimeEnv()): string | undefined => {
  const configured = (env.STORE_BASE_URL || env[NEXT_PUBLIC_BASE_URL_KEY])?.trim().replace(/\/+$/, "")
  return configured || undefined
}

export const resolveIamUrl = (env: RuntimeEnv = getRuntimeEnv()): string => {
  const configured = (
    env.STORE_IAM_URL ||
    env[NEXT_PUBLIC_IAM_URL_KEY] ||
    env[NEXT_PUBLIC_IAM_SERVER_URL_KEY]
  )
    ?.trim()
    .replace(/\/+$/, "")
  return configured || DEFAULT_IAM_URL
}

/** The shop's IAM application (`<org>-store`); unset where shoppers cannot sign in. */
export const resolveStoreClientId = (env: RuntimeEnv = getRuntimeEnv()): string | undefined =>
  env.STORE_IAM_CLIENT_ID?.trim() || undefined
