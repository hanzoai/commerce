import "server-only"

import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { listProducts } from "@lib/data/products"
import { idsFitQuery } from "@modules/garage/scope"
import { storefrontHeaders } from "@modules/garage/token"
import {
  fitsByProduct,
  fitsNoOption,
  type EligibleRow,
  type ProductFit,
} from "@modules/garage/verdict"

/**
 * Fitment reads, the one place the storefront asks the Go API which cars it
 * carries and which parts fit them (`/v1/vehicle`, `/v1/fitment/eligible`).
 * Every answer is either the data or an honest reason it is not available: the
 * garage never invents a vehicle or a fit to fill a gap.
 *
 * The reads carry the merchant org's storefront token only:
 * `HANZO_COMMERCE_STOREFRONT_TOKEN` (server only). Without it nothing is sent
 * and the pages say fitment is unavailable; a shopper's own token is never
 * used, because fitment is scoped to the caller's org.
 */

export type Unavailable = {
  ok: false
  /** `missing`: the vehicle is not in the catalogue (any more). */
  kind: "missing" | "unauthorized" | "unavailable"
  message: string
}

export type Fetched<T> = ({ ok: true } & T) | Unavailable

const noToken: Unavailable = {
  ok: false,
  kind: "unauthorized",
  message: "Vehicle fitment is not available to this storefront yet.",
}

const fail = (e: unknown): Unavailable => {
  const status = (e as { status?: number })?.status
  if (status === 404)
    return { ok: false, kind: "missing", message: "This vehicle is no longer in the catalogue." }
  if (status === 401 || status === 403)
    return {
      ok: false,
      kind: "unauthorized",
      message: "Vehicle fitment is not available to this storefront yet.",
    }
  return {
    ok: false,
    kind: "unavailable",
    message: "Vehicle fitment could not be reached. Try again shortly.",
  }
}

export const listVehicles = async (): Promise<
  Fetched<{ vehicles: HttpTypes.StoreVehicle[] }>
> => {
  const headers = storefrontHeaders(process.env)
  if (!headers) return noToken
  try {
    const vehicles = await sdk.store.fitment.vehicles(headers)
    return { ok: true, vehicles: Array.isArray(vehicles) ? vehicles : [] }
  } catch (e) {
    return fail(e)
  }
}

export const listEligible = async (
  vehicleId: string,
  includeUnknown = false
): Promise<Fetched<{ eligible: HttpTypes.StoreEligibleResponse }>> => {
  const headers = storefrontHeaders(process.env)
  if (!headers) return noToken
  try {
    const eligible = await sdk.store.fitment.eligible(
      vehicleId,
      { includeUnknown },
      headers
    )
    return { ok: true, eligible }
  } catch (e) {
    return fail(e)
  }
}

/**
 * The products eligible for a vehicle, one fit each (`fitsByProduct`), less any
 * that fit in none of their options (`fitsNoOption`). The API cannot tell
 * those apart, as it does not know a product's options, so the few products
 * whose own row has exceptions and no option of their own are read from the
 * catalogue for their options. If that read fails they are kept, and their
 * cards say no option is confirmed.
 */
export async function eligibleFits(
  items: EligibleRow[],
  includeUnknown: boolean,
  countryCode: string
): Promise<Map<string, ProductFit>> {
  const fits = fitsByProduct(items, includeUnknown)
  const doubtful = [...fits]
    .filter(([, f]) => f.own && !f.variants.length && f.exceptVariants)
    .map(([id]) => id)
  if (!doubtful.length || !idsFitQuery(doubtful)) return fits
  const products = await listProducts({
    countryCode,
    queryParams: { id: doubtful, limit: doubtful.length },
  })
    .then(({ response }) => response.products)
    .catch(() => [])
  for (const p of products) {
    const fit = p.id && doubtful.includes(p.id) ? fits.get(p.id) : undefined
    if (fit && fitsNoOption(fit, p.variants ?? [])) fits.delete(p.id!)
  }
  return fits
}
