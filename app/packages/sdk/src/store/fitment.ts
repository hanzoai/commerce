import { HttpTypes } from "@hanzo/commerce-types"
import { Client } from "../client"
import { ClientHeaders } from "../types"

/**
 * Automotive fitment reads. Unlike the rest of the store client, which speaks
 * Medusa's `/store/*`, these are the Go API's own routes under `/v1`, appended
 * to the configured base URL. Reads need the storefront token (pass it as an
 * `authorization` header); the writes are admin-only and live elsewhere.
 */
export class Fitment {
  /**
   * @ignore
   */
  private client: Client

  /**
   * @ignore
   */
  constructor(client: Client) {
    this.client = client
  }

  /**
   * Every vehicle the org carries. The API does not paginate this yet.
   */
  public vehicles = (headers?: ClientHeaders) =>
    this.client.fetch<HttpTypes.StoreVehicleListResponse>(`/v1/vehicle`, {
      headers,
    })

  /**
   * The products and variants that may be offered for a vehicle: verified and
   * conditional, never incompatible, unknown only when `includeUnknown`.
   */
  public eligible = (
    vehicleId: string,
    options?: { includeUnknown?: boolean },
    headers?: ClientHeaders
  ) =>
    this.client.fetch<HttpTypes.StoreEligibleResponse>(`/v1/fitment/eligible`, {
      query: {
        vehicle: vehicleId,
        ...(options?.includeUnknown ? { includeUnknown: true } : {}),
      },
      headers,
    })

  /**
   * Does one part fit one vehicle. No row answers `unknown`.
   */
  public verdict = (
    vehicleId: string,
    productId: string,
    variantId?: string,
    headers?: ClientHeaders
  ) =>
    this.client.fetch<HttpTypes.StoreFitmentVerdictResponse>(
      `/v1/fitment/verdict`,
      {
        query: {
          vehicle: vehicleId,
          product: productId,
          ...(variantId ? { variant: variantId } : {}),
        },
        headers,
      }
    )
}
