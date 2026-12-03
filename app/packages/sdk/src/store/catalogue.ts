import { HttpTypes } from "@hanzo/commerce-types"
import { Client } from "../client"
import { ClientHeaders } from "../types"
import { v1Path } from "./v1-path"

/**
 * The published catalogue, as the Go API serves it to a storefront: the org's
 * store, then that store's products and collections. Like fitment, these are
 * the Go API's own routes, not Medusa's `/store/*`. Every read needs the org's
 * Published storefront token, passed as an `authorization` header.
 */
export class Catalogue {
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

  private path(leaf: string) {
    return v1Path(this.client.baseUrl, leaf)
  }

  /**
   * The org's store: its id, currency and the countries it sells to.
   */
  public store = (headers?: ClientHeaders) =>
    this.client
      .fetch<{ store: HttpTypes.StoreCatalogueStore }>(this.path("/store/current"), {
        headers,
      })
      .then(({ store }) => store)

  /**
   * One page of the products a shopper sees in this store, newest first, with
   * the minor-unit digits of each currency it prices in.
   */
  public products = (
    storeId: string,
    query: HttpTypes.StoreCatalogueProductQuery = {},
    headers?: ClientHeaders
  ) =>
    this.client.fetch<HttpTypes.StoreCatalogueProductPage>(
      this.path(`/store/${encodeURIComponent(storeId)}/product`),
      {
        query: {
          ...(query.q ? { q: query.q } : {}),
          ...(query.slug ? { slug: query.slug } : {}),
          ...(query.id ? { id: query.id.join(",") } : {}),
          ...(query.collection ? { collection: query.collection } : {}),
          ...(query.limit !== undefined ? { limit: query.limit } : {}),
          ...(query.offset !== undefined ? { offset: query.offset } : {}),
        },
        headers,
      }
    )

  /**
   * Every published collection, by name.
   */
  public collections = (storeId: string, headers?: ClientHeaders) =>
    this.client.fetch<HttpTypes.StoreCataloguePage<HttpTypes.StoreCatalogueCollection>>(
      this.path(`/store/${encodeURIComponent(storeId)}/collection`),
      { headers }
    )

  /**
   * One published collection, by id or slug.
   */
  public collection = (storeId: string, key: string, headers?: ClientHeaders) =>
    this.client.fetch<HttpTypes.StoreCatalogueCollection>(
      this.path(
        `/store/${encodeURIComponent(storeId)}/collection/${encodeURIComponent(key)}`
      ),
      { headers }
    )
}
