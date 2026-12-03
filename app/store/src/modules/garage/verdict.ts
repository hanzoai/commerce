/**
 * What the API's verdicts are called on the page. The rule is that nothing is
 * shown as a fit unless the evidence says so: verified is a fit, conditional is
 * a fit WITH its conditions, unknown is "fit not confirmed", and incompatible
 * (or anything this build does not recognise) is not offered at all.
 */

export type EligibleRow = {
  id: string
  productId: string
  variantId?: string
  verdict: string
  conditions?: string
  evidence: number
  exceptVariants?: string[]
}

export type VerdictView = {
  label: string
  tone: "fit" | "conditional" | "unconfirmed"
  conditions?: string
}

export function verdictView(
  row: Pick<EligibleRow, "verdict" | "conditions">
): VerdictView | null {
  switch (row.verdict) {
    case "verified":
      return { label: "Verified fit", tone: "fit" }
    case "conditional":
      return {
        label: "Fits with conditions",
        tone: "conditional",
        conditions: row.conditions?.trim() || undefined,
      }
    case "unknown":
      return { label: "Fit not confirmed", tone: "unconfirmed" }
    default:
      return null // incompatible, or a verdict this build does not know
  }
}

/** The rows a page may show: never an incompatible one, unknown only when asked for. */
export function offered(
  rows: EligibleRow[] | null | undefined,
  includeUnknown: boolean
): EligibleRow[] {
  return (rows ?? []).filter((r) => {
    const v = verdictView(r)
    return v !== null && (includeUnknown || v.tone !== "unconfirmed")
  })
}

export type ProductFit = {
  productId: string
  view: VerdictView
  /** Set when only some variants fit: the variant ids that do. */
  variantIds?: string[]
  /** On a product-level fit: variants that have their own, non-fitting, row. */
  exceptVariants?: string[]
}

const RANK = { fit: 0, conditional: 1, unconfirmed: 2 } as const

/**
 * One fit per product from the eligible rows, for a listing card. A product's
 * own row speaks for it; without one, its variants' rows do (best verdict
 * shown, the variants that fit named). Rows a page may not show are dropped
 * first, so an incompatible row can never make a product look like a fit.
 */
export function fitsByProduct(
  rows: EligibleRow[] | null | undefined,
  includeUnknown = false
): Map<string, ProductFit> {
  const byProduct = new Map<string, EligibleRow[]>()
  for (const r of offered(rows, includeUnknown)) {
    const list = byProduct.get(r.productId) ?? []
    list.push(r)
    byProduct.set(r.productId, list)
  }
  const out = new Map<string, ProductFit>()
  for (const [productId, list] of byProduct) {
    const own = list.find((r) => !r.variantId)
    if (own) {
      out.set(productId, {
        productId,
        view: verdictView(own)!,
        ...(own.exceptVariants?.length
          ? { exceptVariants: own.exceptVariants }
          : {}),
      })
      continue
    }
    const best = [...list].sort(
      (a, b) => RANK[verdictView(a)!.tone] - RANK[verdictView(b)!.tone]
    )[0]
    out.set(productId, {
      productId,
      view: verdictView(best)!,
      variantIds: list.map((r) => r.variantId!),
    })
  }
  return out
}
