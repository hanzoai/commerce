import "server-only"

import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { storefrontHeaders } from "@modules/garage/token"

/**
 * The storefront's only door to the catalogue: the org's store, read with the
 * merchant org's Published storefront token (`HANZO_COMMERCE_STOREFRONT_TOKEN`,
 * server only). The catalogue is the org's, so a shopper's own token is never
 * used. Without the token every catalogue read fails loudly; nothing is shown
 * as if the store were empty.
 */

export class CatalogueUnavailable extends Error {
  constructor() {
    super("The catalogue is not available to this storefront: HANZO_COMMERCE_STOREFRONT_TOKEN is not set.")
  }
}

export const catalogueHeaders = (): { authorization: string } => {
  const headers = storefrontHeaders(process.env)
  if (!headers) throw new CatalogueUnavailable()
  return headers
}

export const currentStore = (): Promise<HttpTypes.StoreCatalogueStore> =>
  sdk.store.catalogue.store(catalogueHeaders())
