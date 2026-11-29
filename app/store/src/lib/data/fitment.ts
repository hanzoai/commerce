"use server"

import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { getAuthHeaders } from "./cookies"

/**
 * Fitment reads, the one place the storefront asks the Go API which cars it
 * carries and which parts fit them (`/v1/vehicle`, `/v1/fitment/eligible`).
 * Every answer is either the data or an honest reason it is not available: the
 * garage never invents a vehicle or a fit to fill a gap.
 *
 * The reads need the storefront's token: `HANZO_COMMERCE_STOREFRONT_TOKEN`
 * (server only), else the signed-in customer's own token. With neither the API
 * answers 401 and the pages say fitment is unavailable.
 */

export type Unavailable = {
  ok: false
  /** `missing`: the vehicle is not in the catalogue (any more). */
  kind: "missing" | "unauthorized" | "unavailable"
  message: string
}

export type Fetched<T> = ({ ok: true } & T) | Unavailable

const headers = async () => {
  const token = process.env.HANZO_COMMERCE_STOREFRONT_TOKEN
  return token ? { authorization: `Bearer ${token}` } : await getAuthHeaders()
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
  try {
    const vehicles = await sdk.store.fitment.vehicles(await headers())
    return { ok: true, vehicles: Array.isArray(vehicles) ? vehicles : [] }
  } catch (e) {
    return fail(e)
  }
}

export const listEligible = async (
  vehicleId: string,
  includeUnknown = false
): Promise<Fetched<{ eligible: HttpTypes.StoreEligibleResponse }>> => {
  try {
    const eligible = await sdk.store.fitment.eligible(
      vehicleId,
      { includeUnknown },
      await headers()
    )
    return { ok: true, eligible }
  } catch (e) {
    return fail(e)
  }
}
