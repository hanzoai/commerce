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
