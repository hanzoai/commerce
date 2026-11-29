type Variant = {
  manage_inventory?: boolean | null
  allow_backorder?: boolean | null
  inventory_quantity?: number | null
}

export type Availability = "in_stock" | "out_of_stock" | "unknown"

/**
 * What the API says about stock, and nothing it does not say. A variant that
 * does not manage inventory, or whose quantity was not returned, tells us
 * nothing, so a product with no knowable variant is `unknown` and the grid
 * shows no stock line rather than guessing "in stock".
 */
export function availabilityOf(
  product: { variants?: Variant[] | null }
): Availability {
  const known = (product.variants ?? []).filter(
    (v) => v.manage_inventory && typeof v.inventory_quantity === "number"
  )
  if (known.length === 0) return "unknown"
  const sellable = known.some(
    (v) => (v.inventory_quantity as number) > 0 || v.allow_backorder
  )
  // A variant we cannot read could still be sellable, so only a product whose
  // every variant is known and unsellable is out of stock.
  const allKnown = known.length === (product.variants ?? []).length
  if (sellable) return "in_stock"
  return allKnown ? "out_of_stock" : "unknown"
}
