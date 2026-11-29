export type CompleteResponse =
  | {
      type: "order"
      order: { id: string; shipping_address?: { country_code?: string | null } | null }
    }
  | { type: "cart"; cart: unknown; error?: { message?: string } }

export type Placement =
  | { kind: "placed"; path: string }
  | { kind: "incomplete"; message: string }

/** Where the person goes once the server answers a cart completion. */
export function placementOf(res: CompleteResponse, _fallbackCountry?: string): Placement {
  if (res.type === "order") {
    const countryCode = res.order.shipping_address?.country_code?.toLowerCase()
    return { kind: "placed", path: `/${countryCode}/order/${res.order.id}/confirmed` }
  }
  return { kind: "incomplete", message: "" }
}
