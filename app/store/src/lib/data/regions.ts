"use server"

import { HttpTypes } from "@hanzo/commerce-types"
import { regionOf } from "@lib/util/catalogue"
import { currentStore } from "./catalogue"

/**
 * The storefront has one region: the store, in its currency, for the countries
 * it sells to (`regionOf`).
 */
export const listRegions = async (): Promise<HttpTypes.StoreRegion[]> => [
  regionOf(await currentStore()),
]

export const retrieveRegion = async (
  id: string
): Promise<HttpTypes.StoreRegion | null> => {
  const [region] = await listRegions()
  return region.id === id ? region : null
}

/**
 * The region selling to `countryCode`, or null when the store does not. A
 * catalogue that cannot be read throws: it is not a store that sells nowhere.
 */
export const getRegion = async (
  countryCode: string
): Promise<HttpTypes.StoreRegion | null> => {
  const [region] = await listRegions()
  return region.countries?.some((c) => c.iso_2 === countryCode) ? region : null
}
