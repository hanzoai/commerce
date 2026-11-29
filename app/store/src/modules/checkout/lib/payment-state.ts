type SessionLike = { status?: string }
type CartLike = {
  completed_at?: string | null
  payment_collection?: { payment_sessions?: SessionLike[] | null } | null
}

export type PaymentState =
  | "authorized"
  | "requires_more"
  | "pending"
  | "failed"
  | "none"

/** What the server says about a cart's payment, from its sessions. */
export function paymentStateOf(cart: CartLike): PaymentState {
  const sessions = cart.payment_collection?.payment_sessions ?? []
  if (sessions.length === 0) return "none"
  const has = (...s: string[]) => sessions.some((x) => s.includes(x.status ?? ""))
  if (has("authorized", "captured")) return "authorized"
  if (has("requires_more")) return "requires_more"
  if (has("pending")) return "pending"
  return "failed"
}

export function paymentStateMessage(state: PaymentState): string {
  switch (state) {
    case "requires_more":
      return "Your bank still needs you to authenticate this payment. Finish that step, then check again."
    case "pending":
      return "We have not received confirmation of your payment yet. Please check again in a moment; do not pay again."
    case "failed":
      return "Your payment did not go through. You have not been charged; please try another card."
    default:
      return "There is no payment on this cart yet."
  }
}
