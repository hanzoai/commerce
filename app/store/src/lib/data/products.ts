"use server"

import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { catalogueQuery, toStoreProduct } from "@lib/util/catalogue"
import { catalogueHeaders } from "./catalogue"
import { getRegion, retrieveRegion } from "./regions"

/**
 * One page of the store's products, as the storefront renders them. The
 * region decides only whether this country is served at all: prices are the
 * catalogue's own, in its currency.
 */
export const listProducts = async ({
  pageParam = 1,
  queryParams,
  countryCode,
  regionId,
}: {
  pageParam?: number
  queryParams?: Record<string, unknown>
  countryCode?: string
  regionId?: string
}): Promise<{
  response: { products: HttpTypes.StoreProduct[]; count: number }
  nextPage: number | null
  queryParams?: Record<string, unknown>
}> => {
  if (!countryCode && !regionId) {
    throw new Error("Country code or region ID is required")
  }

  const limit = typeof queryParams?.limit === "number" ? queryParams.limit : 12
  const page = Math.max(pageParam, 1)
  const offset = (page - 1) * limit

  const region = countryCode
    ? await getRegion(countryCode)
    : await retrieveRegion(regionId!)
  const query = catalogueQuery({ ...queryParams, limit, offset })

  // No region, or a filter naming no product, matches nothing; asking the API
  // with an empty id list would match everything.
  if (!region || query.id?.length === 0) {
    return { response: { products: [], count: 0 }, nextPage: null, queryParams }
  }

  const { models, count } = await sdk.store.catalogue.products(
    region.id,
    query,
    catalogueHeaders()
  )
  return {
    response: { products: models.map(toStoreProduct), count },
    nextPage: count > offset + limit ? page + 1 : null,
    queryParams,
  }
}
