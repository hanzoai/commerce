/**
 * Runtime server/edge environment resolvers for the shared white-label storefront container.
 *
 * Uses dynamic bracket lookups (`env[key]`) for `NEXT_PUBLIC_*` fallbacks so Next.js webpack
 * DefinePlugin never bakes `undefined` into compiled server/middleware bundles during CI `docker build`.
 * Canonical production backend is `https://api.hanzo.ai/v1/commerce` (`api.commerce.hanzo.ai` is retired).
 */
export const DEFAULT_COMMERCE_API_URL = "https://api.hanzo.ai/v1/commerce"
export const DEFAULT_STORE_REGION = "us"

const NEXT_PUBLIC_REGION_KEY = "NEXT_PUBLIC_DEFAULT_REGION"
const NEXT_PUBLIC_BASE_URL_KEY = "NEXT_PUBLIC_BASE_URL"
const NEXT_PUBLIC_COMMERCE_KEY = "NEXT_PUBLIC_HANZO_COMMERCE_KEY"

export const resolveCommerceApiUrl = (env: NodeJS.ProcessEnv = process.env): string => {
  const configured = env.HANZO_COMMERCE_API_URL?.trim().replace(/\/+$/, "")
  return configured || DEFAULT_COMMERCE_API_URL
}

export const resolveDefaultRegion = (env: NodeJS.ProcessEnv = process.env): string => {
  const configured = (env.STORE_DEFAULT_REGION || env[NEXT_PUBLIC_REGION_KEY])?.trim().toLowerCase()
  return configured || DEFAULT_STORE_REGION
}

export const resolvePublishableKey = (env: NodeJS.ProcessEnv = process.env): string | undefined => {
  const configured = (env.HANZO_COMMERCE_PUBLISHABLE_KEY || env[NEXT_PUBLIC_COMMERCE_KEY])?.trim()
  return configured || undefined
}

export const resolveConfiguredBaseUrl = (env: NodeJS.ProcessEnv = process.env): string | undefined => {
  const configured = (env.STORE_BASE_URL || env[NEXT_PUBLIC_BASE_URL_KEY])?.trim().replace(/\/+$/, "")
  return configured || undefined
}
