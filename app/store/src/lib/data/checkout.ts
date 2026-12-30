import { sdk } from "@lib/config"
import commerceError from "@lib/util/commerce-error"
import { hostedAddress, type CheckoutSession } from "@modules/checkout/lib/hand-off"
import { getAuthHeaders } from "./cookies"

/** Ask where this cart is paid: a hosted checkout's address, or null for here. */
export async function startCheckout(cart: { id: string; email?: string | null }) {
  const headers = { ...(await getAuthHeaders()) }
  return sdk.client
    .fetch<CheckoutSession>("/checkout/sessions", {
      method: "POST",
      body: { cartId: cart.id, customer: { email: cart.email ?? "" } },
      headers,
    })
    .then(hostedAddress)
    .catch(commerceError)
}
