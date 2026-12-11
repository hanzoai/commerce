/**
 * Runtime configuration reader for Hanzo Commerce Admin.
 *
 * `spa serve` templates `SPA_*` container env vars into `/admin/config.json`,
 * which the HTML shell loads into `window.__HANZO_SPA_CONFIG__` before
 * importing the app bundle (camelCase keys: `SPA_COMMERCE_API_URL` ->
 * `commerceApiUrl`). Falls back to `process.env.NEXT_PUBLIC_*` (for tests or
 * legacy env overrides) and then to production defaults.
 */

export interface SpaRuntimeConfig {
  commerceApiUrl?: string
  iamServerUrl?: string
  iamClientId?: string
  [key: string]: unknown
}

declare global {
  interface Window {
    __HANZO_SPA_CONFIG__?: SpaRuntimeConfig
  }
}

export function readPublicEnv(
  spaKey: keyof SpaRuntimeConfig,
  legacyEnvKey: string,
  fallback: string,
): string {
  const runtimeCfg =
    typeof window !== 'undefined' ? window.__HANZO_SPA_CONFIG__ : undefined
  const runtimeVal = runtimeCfg?.[spaKey]
  if (typeof runtimeVal === 'string' && runtimeVal.trim() !== '') {
    return runtimeVal
  }
  const envVal =
    typeof process !== 'undefined' ? process.env?.[legacyEnvKey] : undefined
  if (typeof envVal === 'string' && envVal.trim() !== '') {
    return envVal
  }
  return fallback
}

export const commerceApiUrl = () =>
  readPublicEnv(
    'commerceApiUrl',
    'NEXT_PUBLIC_COMMERCE_API_URL',
    'https://api.hanzo.ai',
  )

export const iamServerUrl = () =>
  readPublicEnv(
    'iamServerUrl',
    'NEXT_PUBLIC_IAM_SERVER_URL',
    'https://hanzo.ai',
  )

export const iamClientId = () =>
  readPublicEnv(
    'iamClientId',
    'NEXT_PUBLIC_IAM_CLIENT_ID',
    'hanzo-commerce',
  )
