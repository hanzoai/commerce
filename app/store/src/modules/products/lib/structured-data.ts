/**
 * schema.org Product JSON-LD built only from fields the product carries. A
 * property with no source is omitted, never defaulted: no rating without
 * reviews, no brand unless one is configured, no price without a calculated one.
 */
import { lowestPrice, priceOf, type PricedVariantLike } from "./price.ts"
import type { VariantLike } from "./variant-selection.ts"

type JsonLdVariant = PricedVariantLike &
  VariantLike & { sku?: string | null; title?: string | null }

export type JsonLdProduct = {
  id: string
  title: string
  handle: string
  description?: string | null
  material?: string | null
  thumbnail?: string | null
  images?: { url?: string | null }[] | null
  variants?: JsonLdVariant[] | null
}

const AVAILABLE = "https://schema.org/InStock"
const SOLD_OUT = "https://schema.org/OutOfStock"
const BACKORDER = "https://schema.org/BackOrder"

const availability = (v: JsonLdVariant) =>
  v.manage_inventory && !v.allow_backorder && (v.inventory_quantity ?? 0) <= 0
    ? SOLD_OUT
    : v.manage_inventory && (v.inventory_quantity ?? 0) <= 0
      ? BACKORDER
      : AVAILABLE

const offer = (v: JsonLdVariant, url: string | null | undefined) => {
  const p = priceOf(v)
  if (!p) return null
  return {
    "@type": "Offer",
    url: url ? `${url}?v_id=${encodeURIComponent(v.id)}` : undefined,
    sku: v.sku || undefined,
    price: p.amount,
    priceCurrency: p.currency.toUpperCase(),
    ...(p.tax
      ? {
          priceSpecification: {
            "@type": "PriceSpecification",
            price: p.amount,
            priceCurrency: p.currency.toUpperCase(),
            valueAddedTaxIncluded: p.tax === "included",
          },
        }
      : {}),
    availability: availability(v),
  }
}

export const buildProductJsonLd = ({
  product,
  url,
  brand,
}: {
  product: JsonLdProduct
  /**
   * Absolute canonical URL of the product page, without a query. Omit when the
   * deployment has no configured public base URL: a URL is never invented.
   */
  url?: string | null
  brand?: string | null
}) => {
  const variants = product.variants ?? []
  const images = [
    ...new Set(
      [...(product.images ?? []).map((i) => i.url), product.thumbnail].filter(
        (u): u is string => !!u
      )
    ),
  ]
  const offers = variants.map((v) => offer(v, url)).filter((o) => o !== null)
  const low = lowestPrice(variants)

  let offerNode: Record<string, unknown> | undefined
  if (offers.length === 1) {
    offerNode = offers[0]
  } else if (offers.length > 1 && low) {
    const prices = offers.map((o) => o.price)
    offerNode = {
      "@type": "AggregateOffer",
      priceCurrency: low.currency.toUpperCase(),
      lowPrice: Math.min(...prices),
      highPrice: Math.max(...prices),
      offerCount: offers.length,
      offers,
    }
  }

  const sku = variants.length === 1 ? variants[0].sku : undefined

  return {
    "@context": "https://schema.org",
    "@type": "Product",
    name: product.title,
    ...(url ? { url } : {}),
    ...(product.description ? { description: product.description } : {}),
    ...(images.length ? { image: images } : {}),
    ...(sku ? { sku } : {}),
    ...(product.material ? { material: product.material } : {}),
    ...(brand ? { brand: { "@type": "Brand", name: brand } } : {}),
    ...(offerNode ? { offers: offerNode } : {}),
  }
}

/** JSON for an inline <script>: `<` is escaped so a value cannot close it. */
export const jsonLdScript = (data: unknown): string =>
  JSON.stringify(data).replace(/</g, "\\u003c")
