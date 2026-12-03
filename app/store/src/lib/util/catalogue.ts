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

/** Digits after the point in `currency`'s minor unit: 2 for EUR, 0 for JPY. */
export const minorDigits = (currency: string): number =>
  new Intl.NumberFormat("en", { style: "currency", currency }).resolvedOptions()
    .maximumFractionDigits ?? 2

/** Minor units (cents) to the major-unit amount the storefront formats. */
export const toMajor = (minor: number, currency: string): number =>
  minor / 10 ** minorDigits(currency)

const imagesOf = (media: Media[] | null | undefined): Media[] =>
  (media ?? []).filter((m) => m.type === "image" && !!m.url)

const optionId = (name: string) => `opt_${name}`
const valueId = (name: string, value: string) => `optval_${name}_${value}`

const price = (
  amount: number | undefined,
  msrp: number | undefined,
  currency: string
): HttpTypes.StoreProductVariant["calculated_price"] => {
  if (!amount || !currency) return undefined
  const code = currency.toLowerCase()
  const calculated = toMajor(amount, code)
  const original = msrp && msrp > amount ? toMajor(msrp, code) : calculated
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
    currency_code: code,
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
  v: Variant,
  rank: number
): HttpTypes.StoreProductVariant => {
  const images = imagesOf(v.media)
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
    calculated_price: price(v.price, v.msrp, v.currency || p.currency),
    created_at: v.createdAt ?? p.createdAt ?? "",
    updated_at: v.updatedAt ?? p.updatedAt ?? "",
    deleted_at: null,
  }
}

/**
 * A product with no variants is bought as itself: its one variant is the
 * product's own id, SKU and price.
 */
const variantsOf = (p: Product): Variant[] =>
  p.variants?.length
    ? p.variants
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

export const toStoreProduct = (p: Product): HttpTypes.StoreProduct => {
  const images = imagesOf(p.media)
  return {
    id: p.id,
    title: p.name,
    handle: p.slug,
    subtitle: p.headline || null,
    description: p.description || null,
    is_giftcard: false,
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
    variants: variantsOf(p).map((v, i) => toVariant(p, v, i)),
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
    discountable: true,
    external_id: null,
    created_at: p.createdAt ?? null,
    updated_at: p.updatedAt ?? null,
    deleted_at: null,
    metadata: p.metadata ?? null,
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
