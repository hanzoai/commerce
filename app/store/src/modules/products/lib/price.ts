/**
 * A variant's market price exactly as the API states it. Amounts are the
 * region's calculated price in MAJOR units (19.99 is nineteen euros ninety-nine,
 * the unit the /store contract and `convertToLocale` use), carried unscaled to
 * display and to structured data. Tax is reported only when the API says whether
 * the price includes it (`is_calculated_price_tax_inclusive`), never assumed.
 * A reference "original" price is shown only for a `sale` price list: an
 * override (customer group, B2B) lowers the price without being a discount.
 */

export type CalculatedPriceLike = {
  calculated_amount?: number | null
  calculated_amount_with_tax?: number | null
  calculated_amount_without_tax?: number | null
  original_amount?: number | null
  currency_code?: string | null
  is_calculated_price_tax_inclusive?: boolean | null
  calculated_price?: { price_list_type?: string | null } | null
}

export type PricedVariantLike = {
  id: string
  calculated_price?: CalculatedPriceLike | null
}

export type Price = {
  amount: number
  originalAmount: number | null
  currency: string
  /** "included" / "excluded" when the API states it, otherwise null. */
  tax: "included" | "excluded" | null
  amountWithTax: number | null
  amountWithoutTax: number | null
  onSale: boolean
}

export const priceOf = (variant: PricedVariantLike | undefined): Price | null => {
  const p = variant?.calculated_price
  if (!p || p.calculated_amount == null || !p.currency_code) return null
  const inclusive = p.is_calculated_price_tax_inclusive
  const original =
    p.calculated_price?.price_list_type === "sale" &&
    p.original_amount != null &&
    p.original_amount > p.calculated_amount
      ? p.original_amount
      : null
  return {
    amount: p.calculated_amount,
    originalAmount: original,
    currency: p.currency_code,
    tax: inclusive === true ? "included" : inclusive === false ? "excluded" : null,
    amountWithTax: p.calculated_amount_with_tax ?? null,
    amountWithoutTax: p.calculated_amount_without_tax ?? null,
    onSale: original !== null,
  }
}

/** The lowest priced variant, for "From" before one is chosen. */
export const lowestPrice = (
  variants: PricedVariantLike[] | null | undefined
): Price | null => {
  let best: Price | null = null
  for (const v of variants ?? []) {
    const p = priceOf(v)
    if (p && (!best || p.amount < best.amount)) best = p
  }
  return best
}

/** True when the variants are not all one price, so "From" is honest. */
export const pricesDiffer = (
  variants: PricedVariantLike[] | null | undefined
): boolean => {
  const amounts = new Set(
    (variants ?? []).map((v) => priceOf(v)?.amount).filter((a) => a != null)
  )
  return amounts.size > 1
}
