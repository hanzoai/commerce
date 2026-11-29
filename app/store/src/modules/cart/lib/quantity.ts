/** The most a person can pick in the select when inventory says nothing less. */
export const MAX_SELECTABLE = 10

/**
 * The quantities a cart line offers in its select: 1 up to `limit` (never past
 * MAX_SELECTABLE), each once, and always what the cart already holds. A guest
 * cart merged into a signed-in one can hold more than the select offers, and a
 * select with no option for its value shows the first one: the person reads "1"
 * for a line the server will charge for 14.
 */
export function quantityOptions(
  current: number,
  limit = MAX_SELECTABLE
): number[] {
  const ceiling = Math.max(1, Math.min(limit, MAX_SELECTABLE))
  const options = new Set(Array.from({ length: ceiling }, (_, i) => i + 1))
  if (Number.isInteger(current) && current > 0) options.add(current)
  return [...options].sort((a, b) => a - b)
}
