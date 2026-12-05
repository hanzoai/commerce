/**
 * Puts a build's parts in the cart one at a time, skipping the ones already
 * put there by an earlier attempt, and stops at the first that fails. A retry
 * after a failure therefore adds only what is still missing, never a second
 * of a part that went in.
 */
export type CartItem = { variantId: string; title: string }

export async function addEach(
  items: CartItem[],
  done: readonly string[],
  add: (variantId: string) => Promise<void>
): Promise<{ done: string[]; failed: CartItem | null }> {
  const next = [...done]
  for (const item of items) {
    if (next.includes(item.variantId)) continue
    try {
      await add(item.variantId)
    } catch {
      return { done: next, failed: item }
    }
    next.push(item.variantId)
  }
  return { done: next, failed: null }
}
