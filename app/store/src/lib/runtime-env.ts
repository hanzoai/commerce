export type RuntimeEnv = Record<string, string | undefined>

declare global {
  interface Window {
    __STORE_CONFIG__?: RuntimeEnv
    __HANZO_SPA_CONFIG__?: Record<string, unknown>
  }
}

/**
 * Converts camelCase keys emitted by `spa serve` (`SPA_STORE_BRAND_NAME` ->
 * `storeBrandName`) back to UPPER_SNAKE_CASE (`STORE_BRAND_NAME`) while also
 * preserving already-uppercased keys from custom `/config.json` payloads.
 */
export function normalizeSpaConfig(
  raw: Record<string, unknown> | undefined
): RuntimeEnv {
  if (!raw || typeof raw !== "object") return {}
  const out: RuntimeEnv = {}
  for (const [k, v] of Object.entries(raw)) {
    // `spa serve` emits true, false and all-digit values as JSON, not strings.
    // `v` is the file's own schema version, not a setting.
    if (k === "v" || !["string", "boolean", "number"].includes(typeof v)) continue
    out[k] = String(v)
    const upperSnake = k
      .replace(/([a-z0-9])([A-Z])/g, "$1_$2")
      .replace(/[-\s]+/g, "_")
      .toUpperCase()
    if (upperSnake !== k && out[upperSnake] === undefined) {
      out[upperSnake] = String(v)
    }
  }
  return out
}

/**
 * Returns the active environment map.
 * In Node/tests this is process.env; in the browser it merges build-time
 * defaults with runtime config injected via `spa serve` (`window.__HANZO_SPA_CONFIG__`)
 * and `window.__STORE_CONFIG__`.
 */
export function getRuntimeEnv(): RuntimeEnv {
  const procEnv: RuntimeEnv =
    typeof process !== "undefined" && process.env ? process.env : {}
  if (typeof window === "undefined") {
    return procEnv
  }
  const spaEnv = normalizeSpaConfig(window.__HANZO_SPA_CONFIG__)
  const storeEnv = window.__STORE_CONFIG__ ?? {}
  return { ...procEnv, ...spaEnv, ...storeEnv }
}

export function setRuntimeConfig(config: RuntimeEnv): void {
  if (typeof window !== "undefined") {
    window.__STORE_CONFIG__ = {
      ...(window.__STORE_CONFIG__ ?? {}),
      ...config,
    }
  }
}
