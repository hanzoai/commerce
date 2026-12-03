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
  /** The verdict the card leads with: the product's own row, else the best variant's. */
  view: VerdictView
  /** Whether the product has its own row (a fit for the product as a whole). */
  own: boolean
  /** The offered rows of single variants, each with its own verdict. */
  variants: { id: string; view: VerdictView }[]
  /**
   * On a product-level fit: variants whose own row is not offered here
   * (incompatible, or unknown while unconfirmed parts are hidden).
   */
  exceptVariants?: string[]
}

const RANK = { fit: 0, conditional: 1, unconfirmed: 2 } as const

/**
 * One fit per product from the eligible rows. A variant's own row beats its
 * product's (the API's rule), so every variant row is kept beside the product
 * row for the card to name where it differs. Rows a page may not show are
 * dropped first, so an incompatible row can never make a product look like a fit.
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
    const variants = list
      .filter((r) => r.variantId)
      .map((r) => ({ id: r.variantId!, view: verdictView(r)! }))
    const best = [...variants].sort((a, b) => RANK[a.view.tone] - RANK[b.view.tone])[0]
    out.set(productId, {
      view: own ? verdictView(own)! : best.view,
      own: !!own,
      variants,
      ...(own?.exceptVariants?.length ? { exceptVariants: own.exceptVariants } : {}),
    })
  }
  return out
}

export type FitCard = VerdictView & {
  /** Which options the fit covers, differs on or leaves out, by their titles. */
  options: string[]
}

const same = (a: VerdictView, b: VerdictView) =>
  a.label === b.label && a.conditions === b.conditions

/**
 * What a product card says about its fit. Wherever an option's verdict is not
 * the one the card leads with, the card says so, naming options by title when
 * every one is known; a shopper is never told an option fits as the card says
 * when its own verdict is weaker or excludes it.
 */
export function fitCard(
  fit: ProductFit,
  variants: { id?: string | null; title?: string | null }[] = []
): FitCard {
  const title = (id: string) => variants.find((v) => v.id === id)?.title?.trim()
  const known = (ids: string[]) => ids.every((id) => !!title(id))
  const options: string[] = []
  if (!fit.own) {
    const ids = fit.variants.map((v) => v.id)
    options.push(known(ids) ? `Fits: ${ids.map(title).join(", ")}` : "Fits some options only")
  }
  const differing = fit.variants.filter((v) => !same(v.view, fit.view))
  if (differing.length) {
    if (known(differing.map((v) => v.id))) {
      for (const v of differing) {
        const cond = v.view.conditions ? ` (${v.view.conditions})` : ""
        options.push(`${title(v.id)}: ${v.view.label.toLowerCase()}${cond}`)
      }
    } else {
      options.push("Fit varies by option")
    }
  }
  if (fit.exceptVariants) {
    options.push(
      known(fit.exceptVariants)
        ? `Not confirmed to fit: ${fit.exceptVariants.map(title).join(", ")}`
        : "Not every option is confirmed to fit"
    )
  }
  return { ...fit.view, options }
}
