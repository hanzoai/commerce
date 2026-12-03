/**
 * Catalog URL state: the one place a listing page's query string is read and
 * written. Every refinement (search text, page, collection / category
 * facet) lives in the URL, so a filtered view is linkable, back-button safe
 * and crawlable. Pure: no framework imports, so it is unit-tested directly.
 */

export const MAX_QUERY_LENGTH = 100

export type CatalogState = {
  /** Free-text search, trimmed. Empty string when absent. */
  q: string
  /** 1-based, always a positive integer. */
  page: number
  /** Collection handle (store page only). */
  collection?: string
  /** Category handle (store page only). */
  category?: string
  /**
   * A fitment vehicle id (`/v1/vehicle`). When set, the listing is the parts
   * eligible for that vehicle, searched and paged: eligibility runs first.
   */
  vehicle?: string
  /** With a vehicle: also list parts whose fit is recorded as not confirmed. */
  unconfirmed?: boolean
}

type RawParams = Record<string, string | string[] | undefined>

const first = (v: string | string[] | undefined): string | undefined =>
  Array.isArray(v) ? v[0] : v

/**
 * A handle is whatever the API named it (`parent/child`, `café`, `shirts.v2`),
 * so it is not pattern-checked here: the page accepts it only if it is in the
 * API's facet list, and it is never forwarded to the API as text.
 */
const handle = (v: string | undefined): string | undefined =>
  v && v.length <= 256 && !/[\u0000-\u001f]/.test(v) ? v : undefined

/**
 * A vehicle id is the API's lower-case slug form (`make.model.generation...`,
 * `_` for an unstated part), so anything else is dropped rather than sent on.
 */
const vehicleId = (v: string | undefined): string | undefined =>
  v &&
  v.length <= 512 &&
  v === v.toLowerCase() &&
  /^[\p{L}\p{N}_][\p{L}\p{N}._-]*$/u.test(v)
    ? v
    : undefined

/** Reads a page's `searchParams`, repairing every malformed value. */
export function parseCatalogState(raw: RawParams = {}): CatalogState {
  const pageRaw = first(raw.page)
  const page =
    pageRaw && /^\d{1,6}$/.test(pageRaw) ? Math.max(1, Number(pageRaw)) : 1

  const vehicle = vehicleId(first(raw.vehicle))
  return {
    q: (first(raw.q) ?? "").trim().slice(0, MAX_QUERY_LENGTH),
    page,
    collection: handle(first(raw.collection)),
    category: handle(first(raw.category)),
    vehicle,
    // Only meaningful within a vehicle's parts, so only kept with one.
    unconfirmed: !!vehicle && first(raw.unconfirmed) === "1",
  }
}

/**
 * Query string for a state. Defaults are omitted so one view has one URL;
 * keys are written in a fixed order so the same state is the same string.
 */
export function catalogQuery(state: CatalogState): string {
  const p = new URLSearchParams()
  if (state.q) p.set("q", state.q)
  if (state.vehicle) p.set("vehicle", state.vehicle)
  if (state.vehicle && state.unconfirmed) p.set("unconfirmed", "1")
  if (state.collection) p.set("collection", state.collection)
  if (state.category) p.set("category", state.category)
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
  return !!(state.q || state.collection || state.category || state.vehicle)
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

/**
 * The product-list params a listing asks the API for. Newest first is the
 * API's own descending order (`-created_at`); paging is the caller's offset.
 */
export function catalogListParams(
  state: Pick<CatalogState, "q">,
  filters: { collectionId?: string; categoryId?: string; limit: number }
) {
  return {
    limit: filters.limit,
    order: "-created_at",
    ...(state.q ? { q: state.q } : {}),
    ...(filters.collectionId ? { collection_id: [filters.collectionId] } : {}),
    ...(filters.categoryId ? { category_id: [filters.categoryId] } : {}),
  }
}

/**
 * The canonical URL of a listing view, or undefined when none should be
 * emitted. Absolute, and only when the deployment states its public base URL
 * (a guessed host such as localhost would be wrong). Withheld on views that
 * are soft 404s: a page past the end, or an empty result for a search or page.
 */
export function canonicalUrl({
  baseUrl,
  path,
  state,
  count,
  perPage,
}: {
  baseUrl: string | undefined
  path: string
  state: CatalogState
  count: number
  perPage: number
}): string | undefined {
  if (!baseUrl) return undefined
  // A vehicle view's count is the eligible set's, which the metadata pass does
  // not compute; it gets no canonical rather than one built on the wrong count.
  if (state.vehicle) return undefined
  if (count === 0 && (state.page > 1 || isRefined(state))) return undefined
  if (count > 0 && state.page > totalPages(count, perPage)) return undefined
  return `${baseUrl.replace(/\/+$/, "")}${catalogHref(path, state, { page: state.page })}`
}

/** The shop's parts for one vehicle: the store list scoped to it. */
export const vehiclePartsHref = (vehicle: string) =>
  catalogHref("/store", parseCatalogState({}), { vehicle })
