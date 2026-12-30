/**
 * Where a cart is paid. The server says: with a hosted checkout's address the
 * buyer goes there; with none the store takes payment on its own checkout page.
 */
export type CheckoutSession = { sessionId?: string; checkoutUrl?: string }

/** The hosted address an answer carries, or null. Only a web address is followed. */
export function hostedAddress(session: CheckoutSession): string | null {
  if (!session.checkoutUrl) return null
  const url = new URL(session.checkoutUrl)
  if (url.protocol !== "https:" && url.protocol !== "http:") {
    throw new Error("Checkout is not available")
  }
  return url.href
}
