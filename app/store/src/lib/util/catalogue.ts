import type { HttpTypes } from "@hanzo/commerce-types"

/**
 * The one translation between the Go catalogue (`HttpTypes.StoreCatalogue*`,
 * served by `api/store/catalogue.go`) and the shapes the storefront renders
 * (`HttpTypes.StoreProduct`, `StoreCollection`, `StoreRegion`). Pure, so every
 * page reads the catalogue the same way. A field the Go API does not serve is
 * null here, never guessed.
 */

type Product = HttpTypes.StoreCatalogueProduct
type Variant = HttpTypes.StoreCatalogueVariant
type Media = HttpTypes.StoreCatalogueMedia

/** Each currency's minor-unit digits, as the catalogue page serves them. */
export type Decimals = Record<string, number>

/**
 * Minor units (cents) to the major-unit amount the storefront formats, by the
 * digits the API itself sent for `currency`. A currency it sent none for is a
 * broken page, not a guess.
 */
export const toMajor = (minor: number, currency: string, decimals: Decimals): number => {
  const digits = decimals[currency]
  if (typeof digits !== "number") {
    throw new Error(`The catalogue sent no decimals for currency "${currency}".`)
  }
  return minor / 10 ** digits
}

/** The item's images, primary first, each once. */
const imagesOf = (item: { image?: Media; media?: Media[] | null }): Media[] => {
  const seen = new Set<string>()
  return [item.image, ...(item.media ?? [])].filter((m): m is Media => {
    if (!m || m.type !== "image" || !m.url || seen.has(m.url)) return false
    seen.add(m.url)
    return true
  })
}

const optionId = (name: string) => `opt_${name}`
const valueId = (name: string, value: string) => `optval_${name}_${value}`

const price = (
  amount: number | undefined,
  msrp: number | undefined,
  currency: string,
  decimals: Decimals
): HttpTypes.StoreProductVariant["calculated_price"] => {
  if (!amount || !currency) return undefined
  const calculated = toMajor(amount, currency, decimals)
  const original = msrp && msrp > amount ? toMajor(msrp, currency, decimals) : calculated
  const noList = {
    id: null,
    price_list_id: null,
    price_list_type: null,
    min_quantity: null,
    max_quantity: null,
  }
  return {
    id: "",
    calculated_amount: calculated,
    original_amount: original,
    original_amount_with_tax: null,
    original_amount_without_tax: null,
    currency_code: currency.toLowerCase(),
    calculated_price: noList,
    original_price: noList,
  }
}

/**
 * A variant the shopper cannot buy reads as sold out; one they can says
 * nothing about stock, because the Go catalogue does not count it.
 */
const stock = (available: boolean) =>
  available
    ? { manage_inventory: null, allow_backorder: null, inventory_quantity: null }
    : { manage_inventory: true, allow_backorder: false, inventory_quantity: 0 }

const toVariant = (
  p: Product,
  v: Buyable,
  rank: number,
  decimals: Decimals
): HttpTypes.StoreProductVariant => {
  const images = imagesOf(v)
  return {
    id: v.id,
    title: v.name || null,
    sku: v.sku || null,
    barcode: null,
    ean: null,
    upc: null,
    thumbnail: images[0]?.url ?? null,
    images: images.map((m, i) => ({ id: `${v.id}_img_${i}`, url: m.url, rank: i })),
    ...stock(v.available && p.available),
    hs_code: null,
    origin_country: null,
    mid_code: null,
    material: null,
    weight: null,
    length: null,
    height: null,
    width: null,
    variant_rank: rank,
    options: (v.options ?? []).map((o) => ({
      id: valueId(o.name, o.value),
      value: o.value,
      option_id: optionId(o.name),
    })),
    product_id: p.id,
    calculated_price: price(v.price, v.msrp, v.currency || p.currency, decimals),
    created_at: v.createdAt ?? p.createdAt ?? "",
    updated_at: v.updatedAt ?? p.updatedAt ?? "",
    deleted_at: null,
  }
}

/** A variant a shopper can put in a cart: one with an id. */
type Buyable = Variant & { id: string }

/**
 * The variants a shopper can buy: those with an id, since a cart line names
 * one. A product with none is bought as itself: its one variant is the
 * product's own id, SKU and price.
 */
const variantsOf = (p: Product): Buyable[] => {
  const buyable = (p.variants ?? []).filter((v): v is Buyable => !!v.id)
  return buyable.length
    ? buyable
    : [
        {
          id: p.id,
          sku: p.sku ?? "",
          name: p.name,
          available: p.available,
          currency: p.currency,
          price: p.price,
          msrp: p.msrp,
          createdAt: p.createdAt,
          updatedAt: p.updatedAt,
        },
      ]
}

/**
 * A product as the storefront renders it. `decimals` is the page's own
 * (`StoreCatalogueProductPage.decimals`).
 */
export const toStoreProduct = (p: Product, decimals: Decimals): HttpTypes.StoreProduct => {
  const images = imagesOf(p)
  return {
    id: p.id,
    title: p.name,
    handle: p.slug,
    subtitle: p.headline || null,
    description: p.description || null,
    is_giftcard: false,
    // The catalogue serves only what a shopper may see.
    status: "published",
    thumbnail: images[0]?.url ?? null,
    images: images.map((m, i) => ({ id: `${p.id}_img_${i}`, url: m.url, rank: i })),
    options: (p.options ?? []).map((o) => ({
      id: optionId(o.name),
      title: o.name,
      values: (o.values ?? []).map((value) => ({
        id: valueId(o.name, value),
        value,
        option_id: optionId(o.name),
      })),
    })),
    variants: variantsOf(p).map((v, i) => toVariant(p, v, i, decimals)),
    width: null,
    weight: null,
    length: null,
    height: null,
    origin_country: null,
    hs_code: null,
    mid_code: null,
    material: null,
    collection: null,
    collection_id: null,
    type_id: null,
    tags: [],
    // Commerce discounts apply to every product; none opts out.
    discountable: true,
    external_id: null,
    created_at: p.createdAt ?? null,
    updated_at: p.updatedAt ?? null,
    deleted_at: null,
    // The catalogue serves no product metadata.
    metadata: null,
  }
}

export const toStoreCollection = (
  c: HttpTypes.StoreCatalogueCollection
): HttpTypes.StoreCollection => ({
  id: c.id,
  title: c.name,
  handle: c.slug,
  created_at: c.createdAt ?? "",
  updated_at: c.updatedAt ?? "",
  deleted_at: null,
  metadata: null,
})

/**
 * The storefront's region is the store: one currency, the countries it sells
 * to. A store that names no countries serves none.
 */
export const regionOf = (
  store: HttpTypes.StoreCatalogueStore
): HttpTypes.StoreRegion => {
  const names = new Intl.DisplayNames(["en"], { type: "region" })
  return {
    id: store.id,
    name: store.name,
    currency_code: store.currency.toLowerCase(),
    countries: (store.countries ?? []).map((iso) => {
      const name = names.of(iso.toUpperCase()) ?? iso.toUpperCase()
      return { id: iso, iso_2: iso, name, display_name: name }
    }),
  }
}

const str = (v: unknown): string | undefined =>
  typeof v === "string" && v !== "" ? v : undefined
const strs = (v: unknown): string[] | undefined =>
  typeof v === "string"
    ? [v]
    : Array.isArray(v)
      ? v.filter((x): x is string => typeof x === "string")
      : undefined
const num = (v: unknown): number | undefined =>
  typeof v === "number" && Number.isFinite(v) ? v : undefined

/**
 * The storefront's list parameters (`handle`, `q`, `id`, `collection_id`,
 * `limit`, `offset`), as the Go catalogue reads them. Any other parameter is
 * one the catalogue does not filter by, and is dropped.
 */
export const catalogueQuery = (
  params: Record<string, unknown>
): HttpTypes.StoreCatalogueProductQuery => {
  const ids = strs(params.id)
  const collection = strs(params.collection_id)?.[0]
  const q = str(params.q)
  const slug = strs(params.handle)?.[0]
  const limit = num(params.limit)
  const offset = num(params.offset)
  return {
    ...(q ? { q } : {}),
    ...(slug ? { slug } : {}),
    ...(ids ? { id: ids } : {}),
    ...(collection ? { collection } : {}),
    ...(limit !== undefined ? { limit } : {}),
    ...(offset !== undefined ? { offset } : {}),
  }
}
