import "server-only"

import { HttpTypes } from "@hanzo/commerce-types"
import { byIds } from "@lib/util/by-ids"
import { listProducts } from "./products"
import { getRegion } from "./regions"

/**
 * The catalogue's own products for these ids (`byIds`). With no region for the
 * country the catalogue cannot be asked (listProducts would answer an empty
 * list), so that is incomplete, never "none of these exist". Server only, not a
 * server action: nothing outside the server can ask it for ids.
 */
export const listProductsByIds = async (
  ids: string[],
  countryCode: string
): Promise<{ products: Map<string, HttpTypes.StoreProduct>; complete: boolean }> => {
  const region = ids.length ? await getRegion(countryCode) : null
  return byIds(ids, 50, async (chunk) =>
    region
      ? (await listProducts({ countryCode, queryParams: { id: chunk, limit: chunk.length } }))
          .response.products
      : null
  )
}
