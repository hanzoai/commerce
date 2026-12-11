import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"

export const retrieveCollection = async (id: string) => {
  return sdk.client
    .fetch<{ collection: HttpTypes.StoreCollection }>(
      `/store/collections/${id}`,
      {}
    )
    .then(({ collection }) => collection)
}

export const listCollections = async (
  queryParams: Record<string, string> = {}
): Promise<{ collections: HttpTypes.StoreCollection[]; count: number }> => {
  const params = {
    limit: "100",
    offset: "0",
    ...queryParams,
  }

  return sdk.client
    .fetch<{ collections: HttpTypes.StoreCollection[]; count: number }>(
      "/store/collections",
      {
        query: params,
      }
    )
    .then(({ collections }) => ({
      collections: collections ?? [],
      count: (collections ?? []).length,
    }))
    .catch(() => ({ collections: [] as HttpTypes.StoreCollection[], count: 0 }))
}

export const fetchCollectionByHandle = async (
  handle: string
): Promise<HttpTypes.StoreCollection | undefined> => {
  return sdk.client
    .fetch<HttpTypes.StoreCollectionListResponse>(`/store/collections`, {
      query: { handle, fields: "*products" },
    })
    .then(({ collections }) => collections?.[0])
}

export const getCollectionByHandle = async (
  handle: string
): Promise<HttpTypes.StoreCollection | undefined> => {
  return fetchCollectionByHandle(handle).catch(() => undefined)
}
