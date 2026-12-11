import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { subscribeCacheTag } from "./cookies"

let regionsPromise: Promise<HttpTypes.StoreRegion[]> | null = null
const regionMap = new Map<string, HttpTypes.StoreRegion>()

subscribeCacheTag(["regions"], () => {
  regionsPromise = null
  regionMap.clear()
})

export const fetchRegions = async (): Promise<HttpTypes.StoreRegion[]> => {
  if (!regionsPromise) {
    regionsPromise = sdk.client
      .fetch<{ regions: HttpTypes.StoreRegion[] }>(`/store/regions`, {
        method: "GET",
      })
      .then(({ regions }) => regions ?? [])
      .catch((err) => {
        regionsPromise = null
        throw err
      })
  }
  return regionsPromise
}

export const listRegions = async (): Promise<HttpTypes.StoreRegion[]> => {
  return fetchRegions().catch(() => [] as HttpTypes.StoreRegion[])
}

export const retrieveRegion = async (id: string) => {
  return sdk.client
    .fetch<{ region: HttpTypes.StoreRegion }>(`/store/regions/${id}`, {
      method: "GET",
    })
    .then(({ region }) => region)
    .catch(() => null)
}

export const fetchRegion = async (countryCode: string) => {
  const code = countryCode?.toLowerCase()
  if (code && regionMap.has(code)) {
    return regionMap.get(code) ?? null
  }

  const regions = await fetchRegions()
  if (!regions?.length) {
    return null
  }

  regions.forEach((region) => {
    region.countries?.forEach((c) => {
      if (c?.iso_2) {
        regionMap.set(c.iso_2.toLowerCase(), region)
      }
    })
  })

  return code ? regionMap.get(code) ?? null : regionMap.get("us") ?? null
}

export const getRegion = async (countryCode: string) => {
  try {
    return await fetchRegion(countryCode)
  } catch {
    return null
  }
}
