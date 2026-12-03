import { HttpTypes } from "@hanzo/commerce-types"
import { Client } from "../client"
import { ClientHeaders } from "../types"
import { fitmentPath } from "./fitment-path"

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
    this.client.fetch<HttpTypes.StoreVehicleListResponse>(
      fitmentPath(this.client.baseUrl, "/vehicle"),
      {
        headers,
      }
    )

  /**
   * The products and variants that may be offered for a vehicle: verified and
   * conditional, never incompatible, unknown only when `includeUnknown`.
   */
  public eligible = (
    vehicleId: string,
    options?: { includeUnknown?: boolean },
    headers?: ClientHeaders
  ) =>
    this.client.fetch<HttpTypes.StoreEligibleResponse>(
      fitmentPath(this.client.baseUrl, "/fitment/eligible"),
      {
        query: {
          vehicle: vehicleId,
          ...(options?.includeUnknown ? { includeUnknown: true } : {}),
        },
        headers,
      }
    )

  /**
   * Every fitment recorded for one product, across all vehicles: the verdicts
   * a product page shows (which cars it fits, which it does not).
   */
  public forProduct = (productId: string, headers?: ClientHeaders) =>
    this.client.fetch<HttpTypes.StoreFitmentListResponse>(
      fitmentPath(this.client.baseUrl, "/fitment"),
      {
        query: { productId },
        headers,
      }
    )
}
