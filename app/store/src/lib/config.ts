import { resolveBrowserCommerceApiUrl, resolvePublishableKey } from "@lib/config-url"
import { getLocaleHeader } from "@lib/util/get-locale-header"
import HanzoCommerce, { FetchArgs, FetchInput } from "@hanzo/commerce-sdk"

const API_TIMEOUT_MS = 8000

const createSdk = () => {
  const instance = new HanzoCommerce({
    baseUrl: resolveBrowserCommerceApiUrl(),
    debug: false,
    publishableKey: resolvePublishableKey(),
  })

  const originalFetch = instance.client.fetch.bind(instance.client)

  instance.client.fetch = async <T>(
    input: FetchInput,
    init?: FetchArgs
  ): Promise<T> => {
    const headers: Record<string, string | null> = {}
    if (init?.headers) {
      for (const [k, v] of Object.entries(init.headers)) {
        if (typeof v === "string" || v === null) {
          headers[k] = v
        }
      }
    }
    try {
      const localeHeader = await getLocaleHeader()
      if (localeHeader["x-commerce-locale"]) {
        headers["x-commerce-locale"] ??= localeHeader["x-commerce-locale"]
      }
    } catch {}

    const signal =
      init?.signal ??
      (typeof AbortSignal !== "undefined" && "timeout" in AbortSignal
        ? AbortSignal.timeout(API_TIMEOUT_MS)
        : undefined)

    return originalFetch(input, {
      ...init,
      headers,
      ...(signal ? { signal } : {}),
    })
  }

  return instance
}

export const sdk = createSdk()
