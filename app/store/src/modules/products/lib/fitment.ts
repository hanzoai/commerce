/**
 * A product page's fitment, from the rows `GET /v1/fitment?productId=` holds
 * for the product. Pure, so the page renders only what these return.
 *
 * The rule for one variant on one car is the API's own (`fitment.Resolve`):
 * the variant's row if it has one, else the product's row, else unknown. Only
 * verified and conditional are fits; incompatible is an exclusion; unknown is
 * neither and is never listed as either.
 */
import { verdictView, type VerdictView } from "../../garage/verdict.ts"
import { vehicleLabel, type PickerVehicle } from "../../garage/picker.ts"

export type FitRow = {
  id: string
  productId: string
  variantId?: string
  vehicleId: string
  verdict: string
  conditions?: string
  evidence: { kind: string }[]
}

export type VariantRef = {
  id?: string | null
  title?: string | null
  options?: { value?: string | null }[] | null
}

/** An option as a shopper knows it: its title, else its option values. */
const optionName = (v: VariantRef) =>
  v.title?.trim() ||
  (v.options ?? [])
    .map((o) => o.value?.trim())
    .filter(Boolean)
    .join(" / ")

/** The row that answers for one variant (or the product) on one vehicle. */
export function verdictFor(
  rows: FitRow[],
  vehicleId: string,
  variantId?: string | null
): FitRow | null {
  let product: FitRow | null = null
  for (const r of rows) {
    if (r.vehicleId !== vehicleId) continue
    if (!r.variantId) product = r
    else if (variantId && r.variantId === variantId) return r
  }
  return product
}

const isFit = (r: FitRow | null) =>
  r?.verdict === "verified" || r?.verdict === "conditional"

/** What a shopper is told one verdict is. No row, or unknown, is not confirmed. */
export const verdictPhrase = (row: FitRow | null): string =>
  row?.verdict === "incompatible"
    ? "Does not fit"
    : (verdictView(row ?? { verdict: "unknown" })?.label ?? "Fit not confirmed")

/** A fit's conditions, if it is a conditional fit that states any. */
export const conditionsOf = (row: FitRow | null) =>
  isFit(row) ? row!.conditions?.trim() || undefined : undefined

/** Two answers are the same when they say the same thing to a shopper. */
const termsOf = (row: FitRow | null) =>
  `${verdictPhrase(row)}\u0000${conditionsOf(row) ?? ""}`

export type VehicleExclusion = {
  vehicleId: string
  label: string
  /** Set when only some options are concerned: which, by title. */
  options?: string
}

export type VehicleFit = VehicleExclusion & {
  /** The terms these options fit on (a car can be listed once per terms). */
  view: VerdictView
}

const names = (vs: VariantRef[]) =>
  vs.every(optionName) ? vs.map(optionName).join(", ") : "some options only"

/**
 * Which cars the product fits and which it is excluded from, per option. A car
 * with no fit and no exclusion (only unknown rows) is in neither list. A car
 * the vehicle list does not name is skipped: it cannot be shown truthfully.
 */
export function vehicleFits(
  rows: FitRow[],
  vehicles: PickerVehicle[],
  variants: VariantRef[]
): { fits: VehicleFit[]; excluded: VehicleExclusion[] } {
  const options: VariantRef[] = variants.length ? variants : [{ id: null }]
  const fits: VehicleFit[] = []
  const excluded: VehicleExclusion[] = []
  const byId = new Map(vehicles.map((v) => [v.id, v]))
  for (const vehicleId of new Set(rows.map((r) => r.vehicleId))) {
    const vehicle = byId.get(vehicleId)
    if (!vehicle) continue
    const label = vehicleLabel(vehicle)
    const answers = options.map((v) => ({
      v,
      row: verdictFor(rows, vehicleId, v.id),
    }))
    const out = answers.filter((a) => a.row?.verdict === "incompatible")
    const partial = (set: typeof answers) =>
      variants.length > 1 && set.length < variants.length
        ? { options: names(set.map((a) => a.v)) }
        : {}
    // Options that fit on the same terms are one line; different terms, apart.
    const terms = new Map<string, typeof answers>()
    for (const a of answers.filter((a) => isFit(a.row))) {
      const k = termsOf(a.row)
      terms.set(k, [...(terms.get(k) ?? []), a])
    }
    for (const set of terms.values()) {
      fits.push({
        vehicleId,
        label,
        view: verdictView(set[0].row!)!,
        ...partial(set),
      })
    }
    if (out.length) {
      excluded.push({ vehicleId, label, ...partial(out) })
    }
  }
  const byLabel = (a: VehicleExclusion, b: VehicleExclusion) =>
    a.label.localeCompare(b.label, "en", { numeric: true })
  return { fits: fits.sort(byLabel), excluded: excluded.sort(byLabel) }
}

/**
 * How a verdict is known, said for a shopper: the verifying evidence kinds
 * only. Lineage kinds (a customer's report, an internal note) do not verify a
 * fit and are not shown; sources and notes are the merchant's and never are.
 */
const EVIDENCE: Record<string, string> = {
  supplier_spec: "Manufacturer fitment specification",
  oem_part_number_match: "OEM part number match",
  test_fit_photo: "Test-fit photos",
  customer_confirmed_install: "Confirmed on a customer's car",
}

export function evidenceLabels(row: Pick<FitRow, "evidence"> | null): string[] {
  const seen = new Set<string>()
  for (const e of row?.evidence ?? []) {
    const label = EVIDENCE[e.kind]
    if (label) seen.add(label)
  }
  return [...seen]
}

export type OptionFit = { title: string; row: FitRow | null }

/** One option's answer on one line, e.g. "Left-hand drive: does not fit". */
export const optionLine = ({ title, row }: OptionFit): string => {
  const cond = conditionsOf(row)
  return `${title}: ${verdictPhrase(row).toLowerCase()}${cond ? ` (${cond})` : ""}`
}

/**
 * Whether the part fits one car, for the option chosen or, with none chosen,
 * for every option: one answer when the options agree (with only the evidence
 * that holds for all of them), else each option's own.
 */
export type YourFit =
  | { kind: "one"; row: FitRow | null; evidence: string[] }
  /** `options` is null when an option has no name to say it by. */
  | { kind: "options"; options: OptionFit[] | null }

export function yourFit(
  rows: FitRow[],
  vehicleId: string,
  variants: VariantRef[],
  chosen?: string
): YourFit {
  const one = (list: (FitRow | null)[]): YourFit => {
    const row = list[0]
    const evidence = isFit(row)
      ? evidenceLabels(row).filter((l) =>
          list.every((r) => evidenceLabels(r).includes(l))
        )
      : []
    return { kind: "one", row, evidence }
  }
  if (chosen || variants.length < 2) {
    return one([verdictFor(rows, vehicleId, chosen ?? variants[0]?.id)])
  }
  const options = variants.map((v) => ({
    title: optionName(v),
    row: verdictFor(rows, vehicleId, v.id),
  }))
  if (options.every((o) => termsOf(o.row) === termsOf(options[0].row))) {
    return one(options.map((o) => o.row))
  }
  return {
    kind: "options",
    options: options.every((o) => o.title) ? options : null,
  }
}
