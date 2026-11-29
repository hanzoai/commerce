/**
 * Catalog URL state: the one place a listing page's query string is read and
 * written. Every refinement (search text, sort, page, collection / category
 * facet) lives in the URL, so a filtered view is linkable, back-button safe
 * and crawlable. Pure: no framework imports, so it is unit-tested directly.
 */

export const SORT_OPTIONS = ["created_at", "price_asc", "price_desc"] as const
export type SortOptions = (typeof SORT_OPTIONS)[number]

export const DEFAULT_SORT: SortOptions = "created_at"
export const MAX_QUERY_LENGTH = 100

export type CatalogState = {
  /** Free-text search, trimmed. Empty string when absent. */
  q: string
  sortBy: SortOptions
  /** 1-based, always a positive integer. */
  page: number
  /** Collection handle (store page only). */
  collection?: string
  /** Category handle (store page only). */
  category?: string
}

type RawParams = Record<string, string | string[] | undefined>

const first = (v: string | string[] | undefined): string | undefined =>
  Array.isArray(v) ? v[0] : v

const isSort = (v: string | undefined): v is SortOptions =>
  !!v && (SORT_OPTIONS as readonly string[]).includes(v)

/** A handle is a slug; anything else is dropped rather than forwarded. */
const handle = (v: string | undefined): string | undefined =>
  v && /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(v) ? v : undefined

/** Reads a page's `searchParams`, repairing every malformed value. */
export function parseCatalogState(raw: RawParams = {}): CatalogState {
  const pageRaw = first(raw.page)
  const page =
    pageRaw && /^\d{1,6}$/.test(pageRaw) ? Math.max(1, Number(pageRaw)) : 1
  const sort = first(raw.sortBy)

  return {
    q: (first(raw.q) ?? "").trim().slice(0, MAX_QUERY_LENGTH),
    sortBy: isSort(sort) ? sort : DEFAULT_SORT,
    page,
    collection: handle(first(raw.collection)),
    category: handle(first(raw.category)),
  }
}

/**
 * Query string for a state. Defaults are omitted so one view has one URL;
 * keys are written in a fixed order so the same state is the same string.
 */
export function catalogQuery(state: CatalogState): string {
  const p = new URLSearchParams()
  if (state.q) p.set("q", state.q)
  if (state.collection) p.set("collection", state.collection)
  if (state.category) p.set("category", state.category)
  if (state.sortBy !== DEFAULT_SORT) p.set("sortBy", state.sortBy)
  if (state.page > 1) p.set("page", String(state.page))
  return p.toString()
}

/**
 * The href for `state` changed by `patch`. Changing anything but the page
 * returns to page 1: page 4 of the old result set means nothing in the new one.
 */
export function catalogHref(
  pathname: string,
  state: CatalogState,
  patch: Partial<CatalogState> = {}
): string {
  const next: CatalogState = { ...state, ...patch }
  if (!("page" in patch)) next.page = 1
  const qs = catalogQuery(next)
  return qs ? `${pathname}?${qs}` : pathname
}

/** Whether any refinement narrows the list (drives the no-result wording). */
export function isRefined(state: CatalogState): boolean {
  return !!(state.q || state.collection || state.category)
}

export function totalPages(count: number, perPage: number): number {
  return count > 0 && perPage > 0 ? Math.ceil(count / perPage) : 0
}

/** The page numbers to show: first, last, and a window around the current. */
export function pageWindow(page: number, totalPages: number): (number | "gap")[] {
  const keep = new Set<number>([1, totalPages, page - 1, page, page + 1])
  if (page <= 3) [2, 3, 4].forEach((n) => keep.add(n))
  if (page >= totalPages - 2) [totalPages - 3, totalPages - 2].forEach((n) => keep.add(n))
  const nums = [...keep].filter((n) => n >= 1 && n <= totalPages).sort((a, b) => a - b)
  const out: (number | "gap")[] = []
  nums.forEach((n, i) => {
    if (i > 0 && n - nums[i - 1] > 1) out.push("gap")
    out.push(n)
  })
  return out
}
