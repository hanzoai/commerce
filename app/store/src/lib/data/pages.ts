import { sdk } from "@lib/config"

export type StorePage = { handle: string; title: string; body: string }

/** The handles of the published pages. A failed read offers no page links. */
export const listPageHandles = (): Promise<Set<string>> =>
  sdk.client
    .fetch<{ pages: Pick<StorePage, "handle">[] }>("/store/pages", { method: "GET" })
    .then(({ pages }) => new Set(pages.map((p) => p.handle)))
    .catch(() => new Set<string>())

/** One published page; null where the store has written none. */
export const retrievePage = (handle: string): Promise<StorePage | null> =>
  sdk.client
    .fetch<{ page: StorePage }>(`/store/pages/${encodeURIComponent(handle)}`, { method: "GET" })
    .then(({ page }) => page)
    .catch((e: { status?: number }) => {
      if (e?.status === 404) return null
      throw e
    })
