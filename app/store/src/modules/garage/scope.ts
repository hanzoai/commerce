import { stringify } from "qs"

/**
 * The rules a vehicle-scoped listing keeps, pure so they are tested directly.
 * The eligible product ids are sent to the catalogue as its id filter, so the
 * catalogue searches, filters and pages ONLY parts with a fit.
 */

/**
 * The most bytes the id filter may take in one catalogue request. Every id
 * rides in the query string, encoded as the SDK encodes it (`qs`), and many
 * proxies refuse a URL near 8KB; this leaves room for the rest of the query.
 * A car with more fitted parts needs a vehicle filter in the catalogue API.
 */
export const MAX_ID_QUERY_BYTES = 6000

/** Whether these ids fit in one catalogue request's query string. */
export const idsFitQuery = (ids: Iterable<string>) =>
  stringify({ id: [...ids] }).length <= MAX_ID_QUERY_BYTES

/**
 * Whether the catalogue answered within the eligible set. A catalogue that
 * ignores the id filter would page products with no fit (and count them), so
 * one product outside the set, or a total larger than the set, refuses it.
 */
export function withinScope(
  products: { id?: string | null }[],
  count: number,
  ids: ReadonlySet<string>
): boolean {
  return count <= ids.size && products.every((p) => !!p.id && ids.has(p.id))
}

/**
 * Parts with a fit that the catalogue could not name (deleted, unpublished, or
 * not served here). Only knowable on the unfiltered scoped list, where every
 * eligible id should come back.
 */
export function unmatched(
  count: number,
  ids: ReadonlySet<string>,
  filtered: boolean
): number {
  return filtered ? 0 : Math.max(0, ids.size - count)
}
