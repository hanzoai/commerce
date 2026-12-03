"use server"

import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { toStoreCollection } from "@lib/util/catalogue"
import { catalogueHeaders, currentStore } from "./catalogue"

/** Every published collection, by name. */
export const listCollections = async (): Promise<{
  collections: HttpTypes.StoreCollection[]
  count: number
}> => {
  const store = await currentStore()
  const { models, count } = await sdk.store.catalogue.collections(
    store.id,
    catalogueHeaders()
  )
  return { collections: models.map(toStoreCollection), count }
}

/** One published collection by id or handle, or null when there is none. */
export const getCollectionByHandle = async (
  handle: string
): Promise<HttpTypes.StoreCollection | null> => {
  const store = await currentStore()
  try {
    return toStoreCollection(
      await sdk.store.catalogue.collection(store.id, handle, catalogueHeaders())
    )
  } catch (e) {
    if ((e as { status?: number })?.status === 404) return null
    throw e
  }
}
