export type RuntimeEnv = Record<string, string | undefined>

declare global {
  interface Window {
    __STORE_CONFIG__?: RuntimeEnv
  }
}

/**
 * Returns the active environment map.
 * In Node/tests this is process.env; in the browser it merges build-time
 * defaults with runtime config injected via index.html / /config.json.
 */
export function getRuntimeEnv(): RuntimeEnv {
  const procEnv: RuntimeEnv =
    typeof process !== "undefined" && process.env ? process.env : {}
  if (typeof window !== "undefined" && window.__STORE_CONFIG__) {
    return { ...procEnv, ...window.__STORE_CONFIG__ }
  }
  return procEnv
}

export function setRuntimeConfig(config: RuntimeEnv): void {
  if (typeof window !== "undefined") {
    window.__STORE_CONFIG__ = {
      ...(window.__STORE_CONFIG__ ?? {}),
      ...config,
    }
  }
}
