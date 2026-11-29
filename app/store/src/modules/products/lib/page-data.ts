import { imagesForVariant } from "./variant-images.ts"

type Imaged = {
  images?: { id: string }[] | null
  variants?: { id: string; images?: { id: string }[] | null }[] | null
}

/**
 * The images a product page shows, or null when there is no product to show
 * (the page answers 404). The decision is here so it is testable apart from the
 * page: a missing product must reach not-found without anything reading it.
 */
export const productPageImages = <P extends Imaged>(
  product: P | undefined | null,
  variantId?: string
): NonNullable<P["images"]> | null => {
  if (!product) return null
  return (imagesForVariant(product.images, product.variants, variantId) ??
    []) as NonNullable<P["images"]>
}
