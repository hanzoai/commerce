/**
 * The quantities a cart line offers in its select.
 *
 * `current` is what the cart holds; `limit` is the most the storefront lets a
 * person pick when inventory says nothing more.
 */
export function quantityOptions(current: number, limit = 10): number[] {
  const options = Array.from({ length: Math.min(limit, 10) }, (_, i) => i + 1)
  options.push(1)
  return options
}
