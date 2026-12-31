/**
 * What a basket may say about its discount codes on a store that sells on
 * Shopify. The basket's own totals never include a code: Shopify sets the price.
 * Its estimate is shown as an estimate, and a figure only when it gave one.
 */
export type ShopifyEstimate = {
  available: boolean
  discount_total?: number
  total?: number
  currency_code?: string
}

type Code = { code?: string; applicable?: boolean }

export function codeNotice(estimate: ShopifyEstimate | undefined, codes: Code[]) {
  const rejected = codes.filter((c) => c.applicable === false && c.code).map((c) => c.code!)
  const figures =
    estimate?.available && estimate.discount_total !== undefined && estimate.total !== undefined && estimate.currency_code
      ? { discount: estimate.discount_total, total: estimate.total, currency_code: estimate.currency_code }
      : null
  // No figure, and some code Shopify has not turned down: whether it is good is
  // not known here, so nothing may be said to be applied.
  const unchecked = !!estimate && !figures && codes.length > rejected.length
  return { rejected, figures, unchecked, applied: !unchecked && !rejected.length }
}
