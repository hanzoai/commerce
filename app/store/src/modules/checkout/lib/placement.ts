export type CompleteResponse =
  | {
      type: "order"
      order: {
        id: string
        shipping_address?: { country_code?: string | null } | null
      }
    }
  | { type: "cart"; cart: unknown; error?: { message?: string } }

export type Placement =
  | { kind: "placed"; path: string }
  | { kind: "incomplete"; message: string }

const NOT_PLACED =
  "Your order was not placed yet. If you were asked to authenticate with your bank, finish that and check again; you have not been charged twice."

/**
 * Where the person goes once the server answers a cart completion. A cart
 * answer is not an order: it carries the reason, and the person is told it.
 */
export function placementOf(
  res: CompleteResponse,
  fallbackCountry?: string
): Placement {
  if (res.type === "order") {
    const country =
      res.order.shipping_address?.country_code?.toLowerCase() || fallbackCountry
    return {
      kind: "placed",
      path: `${country ? `/${country}` : ""}/order/${res.order.id}/confirmed`,
    }
  }
  return { kind: "incomplete", message: res.error?.message || NOT_PLACED }
}
