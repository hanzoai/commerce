/**
 * The published catalogue as the Go API serves it to a storefront
 * (`GET /v1/store/current`, `GET /v1/store/:storeid/product`,
 * `GET /v1/store/:storeid/collection[/:key]`). These are not Medusa shapes:
 * they mirror `models/store`, `models/product`, `models/variant`,
 * `models/collection` and `api/store/{catalogue,shop}.go`: a product or variant
 * is its shopper projection, never its stock, reservations or metadata. Money is in minor units
 * (cents) of `currency`, a lower-case ISO 4217 code.
 */

export type StoreCatalogueMedia = {
  type: string
  url: string
  alt?: string
}

export type StoreCatalogueVariant = {
  /** Absent on a variant embedded in its product with no record of its own. */
  id?: string
  productId?: string
  sku: string
  name: string
  image?: StoreCatalogueMedia
  media?: StoreCatalogueMedia[] | null
  available: boolean
  options?: { name: string; value: string }[] | null
  currency?: string
  price?: number
  msrp?: number
  createdAt?: string
  updatedAt?: string
}

export type StoreCatalogueProduct = {
  id: string
  slug: string
  sku?: string
  name: string
  headline?: string
  description?: string
  header?: StoreCatalogueMedia
  image?: StoreCatalogueMedia
  media?: StoreCatalogueMedia[] | null
  available: boolean
  variants?: StoreCatalogueVariant[] | null
  options?: { name: string; values: string[] | null }[] | null
  currency: string
  price: number
  msrp?: number
  createdAt?: string
  updatedAt?: string
}

export type StoreCatalogueCollection = {
  id: string
  slug: string
  name: string
  description?: string
  media?: StoreCatalogueMedia[] | null
  published: boolean
  productIds?: string[] | null
  createdAt?: string
  updatedAt?: string
}

/** The store a storefront sells from: its currency and the countries it serves. */
export type StoreCatalogueStore = {
  id: string
  name: string
  slug: string
  currency: string
  countries?: string[] | null
}

/** Every catalogue list: one page of models, and how many match in all. */
export type StoreCataloguePage<T> = { models: T[]; count: number }

/**
 * A page of products, and the minor-unit digits of every currency it prices
 * in (`{ eur: 2, jpy: 0 }`): the API's own rule for reading its cents.
 */
export type StoreCatalogueProductPage = StoreCataloguePage<StoreCatalogueProduct> & {
  decimals: Record<string, number>
}

export type StoreCatalogueProductQuery = {
  q?: string
  slug?: string
  /** Only these product ids. */
  id?: string[]
  /** A published collection's id or slug. */
  collection?: string
  limit?: number
  offset?: number
}
