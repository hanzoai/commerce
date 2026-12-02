/**
 * Resolves a Go fitment endpoint leaf (`/vehicle`, `/fitment/eligible`) relative
 * to the SDK's configured `baseUrl`.
 *
 * Standalone commerce mounts fitment at `/v1/vehicle` on a bare origin, while
 * Hanzo Cloud mounts commerce under `/v1/commerce` (`baseUrl` pathname already
 * rooted at `/v1/...`). Stripping the duplicate `/v1` when `baseUrl` already
 * begins with `/v1` keeps one SDK call working against both hosts.
 */
export const fitmentPath = (baseUrl: string, leaf: string): string => {
  const clean = leaf.startsWith("/") ? leaf : `/${leaf}`
  try {
    const pathname = new URL(baseUrl).pathname.replace(/\/+$/, "")
    if (pathname === "/v1" || pathname.startsWith("/v1/")) {
      return clean
    }
  } catch {
    if (baseUrl === "/v1" || baseUrl.startsWith("/v1/")) {
      return clean
    }
  }
  return `/v1${clean}`
}
