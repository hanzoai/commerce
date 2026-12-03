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

/**
 * The parts a comparison may ask the catalogue for: those that fit, never the
 * part being compared, and only as many as one request's id filter can name.
 */
export function compareIds(fitting: Iterable<string>, self: string): string[] {
  const ids: string[] = []
  for (const id of fitting) {
    if (id === self) continue
    if (!idsFitQuery([...ids, id])) break
    ids.push(id)
  }
  return ids
}

/**
 * Of what the catalogue answered, only parts that were asked for (and in the
 * collection asked for, if any) and that `fits` accepts, at most n: a
 * catalogue that ignores a filter must not set a part beside this one as
 * fitting when it was never named.
 */
export function compareKeep<
  P extends { id?: string | null; collection_id?: string | null },
>(
  products: P[],
  ids: string[],
  collectionId: string | undefined,
  n: number,
  fits: (p: P & { id: string }) => boolean = () => true
): P[] {
  return products
    .filter((p): p is P & { id: string } => !!p.id && ids.includes(p.id))
    .filter((p) => !collectionId || p.collection_id === collectionId)
    .filter(fits)
    .slice(0, n)
}
