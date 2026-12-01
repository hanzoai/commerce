type Image = { id: string }
type VariantImages = { id: string; images?: Image[] | null }

/**
 * The images to show for a chosen variant: the product images that variant
 * carries, or all of them when it carries none (most variants attach none).
 */
export const imagesForVariant = <I extends Image>(
  images: I[] | null | undefined,
  variants: VariantImages[] | null | undefined,
  variantId?: string
): I[] | null | undefined => {
  if (!variantId || !variants) return images
  const variant = variants.find((v) => v.id === variantId)
  if (!variant?.images?.length) return images
  const wanted = new Set(variant.images.map((i) => i.id))
  const subset = images?.filter((i) => wanted.has(i.id))
  return subset?.length ? subset : images
}
