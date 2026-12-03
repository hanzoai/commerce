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

export function verdictView(row: Pick<EligibleRow, "verdict" | "conditions">): VerdictView | null {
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
export function offered(rows: EligibleRow[] | null | undefined, includeUnknown: boolean): EligibleRow[] {
  return (rows ?? []).filter((r) => {
    const v = verdictView(r)
    return v !== null && (includeUnknown || v.tone !== "unconfirmed")
  })
}

export type ProductFit = {
  view: VerdictView
  /** Set when only some variants fit: the variant ids that do. */
  variantIds?: string[]
  /** On a product-level fit: variants that have their own, non-fitting, row. */
  exceptVariants?: string[]
}

const RANK = { fit: 0, conditional: 1, unconfirmed: 2 } as const

/**
 * One fit per product from the eligible rows. A product's own row speaks for
 * it, with the variants it excludes; without one, its variants' rows do (best
 * verdict, the variants that fit named). Rows a page may not show are dropped
 * first, so an incompatible row can never make a product look like a fit.
 */
export function fitsByProduct(
  rows: EligibleRow[] | null | undefined,
  includeUnknown: boolean
): Map<string, ProductFit> {
  const byProduct = new Map<string, EligibleRow[]>()
  for (const r of offered(rows, includeUnknown)) {
    byProduct.set(r.productId, [...(byProduct.get(r.productId) ?? []), r])
  }
  const out = new Map<string, ProductFit>()
  for (const [productId, list] of byProduct) {
    const own = list.find((r) => !r.variantId)
    if (own) {
      out.set(productId, {
        view: verdictView(own)!,
        ...(own.exceptVariants?.length ? { exceptVariants: own.exceptVariants } : {}),
      })
      continue
    }
    const best = [...list].sort(
      (a, b) => RANK[verdictView(a)!.tone] - RANK[verdictView(b)!.tone]
    )[0]
    out.set(productId, { view: verdictView(best)!, variantIds: list.map((r) => r.variantId!) })
  }
  return out
}

export type FitCard = VerdictView & {
  /** Which options the fit covers or leaves out, by their titles. */
  options?: string
}

/**
 * What a product card says about its fit. A fit that holds for only some
 * options always says so, naming them by title when every one is known, so a
 * shopper is never told an option fits that the evidence leaves out.
 */
export function fitCard(
  fit: ProductFit,
  variants: { id?: string | null; title?: string | null }[] = []
): FitCard {
  const titles = (ids: string[]) => {
    const names = ids.map((id) => variants.find((v) => v.id === id)?.title?.trim())
    return names.every(Boolean) ? (names as string[]).join(", ") : null
  }
  if (fit.variantIds) {
    const names = titles(fit.variantIds)
    return { ...fit.view, options: names ? `Fits: ${names}` : "Fits some options only" }
  }
  if (fit.exceptVariants) {
    const names = titles(fit.exceptVariants)
    return { ...fit.view, options: names ? `Does not fit: ${names}` : "Not every option fits" }
  }
  return fit.view
}
