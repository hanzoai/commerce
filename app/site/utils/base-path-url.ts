export function basePathUrl(path = "") {
  const basePath =
    (typeof window !== "undefined" && window.__HANZO_SPA_CONFIG__?.SPA_BASE_PATH) ||
    (typeof process !== "undefined" && process.env?.NEXT_PUBLIC_BASE_PATH) ||
    ""
  if (!path) {
    return basePath || "/"
  }
  return `${basePath}${path.startsWith("/") ? path : `/${path}`}`
}
