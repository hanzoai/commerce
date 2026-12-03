import { idsFitQuery } from "./scope.ts"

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

/** The strongest of some variants' verdicts, if there are any. */
const best = (variants: ProductFit["variants"]) =>
  [...variants].sort((a, b) => RANK[a.view.tone] - RANK[b.view.tone])[0]?.view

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
    out.set(productId, {
      view: own ? verdictView(own)! : best(variants)!,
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
export function fitCard(given: ProductFit, variants: OptionRef[] = []): FitCard {
  const title = (id: string) => {
    const v = variants.find((x) => x.id === id)
    return v ? optionName(v) : ""
  }
  const known = (ids: string[]) => ids.every((id) => !!title(id))
  const live = onSale(given, variants)
  const fit = !live.own || ownAppliesToNone(live, variants) ? byVariants(live) : live
  const options: string[] = []
  if (!fit.own && fit.variants.length) {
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

/** An option on sale, as the catalogue gives it. */
export type OptionRef = {
  id?: string | null
  title?: string | null
  options?: { value?: string | null }[] | null
}

/** An option as a shopper knows it: its title, else its option values; "" if neither. */
export const optionName = (v: OptionRef) =>
  v.title?.trim() ||
  (v.options ?? [])
    .map((o) => o.value?.trim())
    .filter(Boolean)
    .join(" / ")

/**
 * The fit as it stands for the options on sale: rows and exceptions for
 * options no longer sold say nothing about the ones that are. Unchanged when
 * the options are not known.
 */
const onSale = (fit: ProductFit, variants: OptionRef[]): ProductFit => {
  if (!variants.length) return fit
  const sold = new Set(variants.map((v) => v.id).filter(Boolean))
  const { exceptVariants, ...rest } = fit
  const except = exceptVariants?.filter((id) => sold.has(id))
  return {
    ...rest,
    variants: fit.variants.filter((v) => sold.has(v.id)),
    ...(except?.length ? { exceptVariants: except } : {}),
  }
}

/**
 * A product row answers only for the options with no row of their own. When
 * every option on sale has one (or is left out), it answers for none of them.
 */
const ownAppliesToNone = (fit: ProductFit, variants: OptionRef[]) => {
  if (!fit.own || !variants.length) return false
  const overridden = new Set([...fit.variants.map((v) => v.id), ...(fit.exceptVariants ?? [])])
  return variants.every((v) => !!v.id && overridden.has(v.id))
}

/**
 * Whether a product fits in none of its options on sale: no option has an
 * offered row of its own, and its product row (if any) answers for none of
 * them. Such a product is not a part for the car, whatever its product row
 * says. Unknown options: nothing can be said, so false.
 */
export const fitsNoOption = (given: ProductFit, variants: OptionRef[]) => {
  if (!variants.length) return false
  const fit = onSale(given, variants)
  return !fit.variants.length && (!fit.own || ownAppliesToNone(fit, variants))
}

/**
 * The products whose fit may cover none of their options, which only their
 * options can settle: a product row with exceptions. Few, so they are read in
 * one request; none when they cannot be (the fits are then too many for one
 * listing as well, which says so), so nothing is dropped unchecked.
 */
export const optionlessCandidates = (fits: Map<string, ProductFit>) => {
  const ids = [...fits].filter(([, f]) => f.own && !!f.exceptVariants).map(([id]) => id)
  return idsFitQuery(ids) ? ids : []
}

/**
 * The fits less the candidates that fit in none of their options, given those
 * candidates as the catalogue answered (`null`: it could not be read). A
 * candidate that could not be checked (the read failed, or did not return it)
 * is dropped: a part is never offered as a fit on a guess.
 */
export function withoutOptionless(
  fits: Map<string, ProductFit>,
  candidates: string[],
  read: { id?: string | null; variants?: OptionRef[] | null }[] | null
): Map<string, ProductFit> {
  const out = new Map(fits)
  for (const id of candidates) {
    const p = read?.find((x) => x.id === id)
    if (!p || fitsNoOption(fits.get(id)!, p.variants ?? [])) out.delete(id)
  }
  return out
}

/** The fit led by its best option, as for a product with no row of its own. */
const byVariants = (fit: ProductFit): ProductFit => ({
  ...fit,
  own: false,
  view: best(fit.variants) ?? verdictView({ verdict: "unknown" })!,
})
