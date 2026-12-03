/**
 * The rules a vehicle-scoped listing keeps, pure so they are tested directly.
 * The eligible product ids are sent to the catalogue as its id filter, so the
 * catalogue searches, filters and pages ONLY parts with a fit.
 */

/**
 * The most ids one catalogue request carries. Every id rides in the query
 * string; past this a URL nears the 8KB many proxies refuse. A car with more
 * fitted parts needs a vehicle filter in the catalogue API itself.
 */
export const MAX_SCOPE_IDS = 200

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
