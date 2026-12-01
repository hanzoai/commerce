/**
 * The vehicle picker is a narrowing over the REAL vehicle list: make, then
 * model, then generation, then model year, then whatever still tells the
 * remaining vehicles apart (body, trim, bumper variant, market). Each step
 * offers only values some vehicle has, so no free text and no guessed car can
 * be chosen. Pure: the component only renders what `narrow` returns.
 */

export type PickerVehicle = {
  id: string
  make: string
  model: string
  generation: string
  bodyStyle?: string
  trim?: string
  bumperVariant?: string
  market?: string
  yearFrom: number
  yearTo?: number
}

export type Selection = {
  make?: string
  model?: string
  generation?: string
  year?: number
  variant?: string // a vehicle id
}

export type Narrowed = {
  makes: string[]
  models: string[]
  generations: string[]
  years: number[]
  /** Vehicles still to tell apart once make, model, generation and year are set. */
  variants: { id: string; label: string }[]
  /** The one vehicle the selection pins down, or null while it is still open. */
  vehicle: PickerVehicle | null
}

const unique = (xs: string[]) =>
  [...new Set(xs)].sort((a, b) => a.localeCompare(b, "en", { numeric: true }))

/** A vehicle's last model year; an open span runs to the current year. */
export const lastYear = (v: PickerVehicle, currentYear: number) =>
  v.yearTo && v.yearTo > 0 ? v.yearTo : Math.max(currentYear, v.yearFrom)

export const covers = (v: PickerVehicle, year: number, currentYear: number) =>
  year >= v.yearFrom && year <= lastYear(v, currentYear)

/** What tells a vehicle apart from its siblings, in the words the API holds. */
export const variantLabel = (v: PickerVehicle): string =>
  [v.bodyStyle, v.trim, v.bumperVariant, v.market]
    .map((p) => p?.trim())
    .filter((p): p is string => !!p)
    .join(" · ") || "Unspecified trim"

/** The name a person knows the car by, e.g. "Examplar Series 3 G80". */
export const vehicleName = (v: PickerVehicle) =>
  [v.make, v.model, v.generation].filter(Boolean).join(" ")

export function narrow(
  vehicles: PickerVehicle[],
  sel: Selection,
  currentYear: number
): Narrowed {
  const byMake = vehicles.filter((v) => !sel.make || v.make === sel.make)
  const byModel = byMake.filter((v) => !sel.model || v.model === sel.model)
  const byGen = byModel.filter(
    (v) => !sel.generation || v.generation === sel.generation
  )
  const byYear = byGen.filter(
    (v) => sel.year === undefined || covers(v, sel.year, currentYear)
  )

  const makes = unique(vehicles.map((v) => v.make))
  const models = sel.make ? unique(byMake.map((v) => v.model)) : []
  const generations =
    sel.make && sel.model ? unique(byModel.map((v) => v.generation)) : []

  const years: number[] = []
  if (sel.make && sel.model && sel.generation) {
    const seen = new Set<number>()
    for (const v of byGen)
      for (let y = v.yearFrom; y <= lastYear(v, currentYear); y++) seen.add(y)
    years.push(...[...seen].sort((a, b) => b - a))
  }

  const ready = !!(sel.make && sel.model && sel.generation && sel.year !== undefined)
  const variants = ready
    ? byYear
        .map((v) => ({ id: v.id, label: variantLabel(v) }))
        .sort((a, b) => a.label.localeCompare(b.label))
    : []

  let vehicle: PickerVehicle | null = null
  if (ready) {
    if (byYear.length === 1) vehicle = byYear[0]
    else if (sel.variant) vehicle = byYear.find((v) => v.id === sel.variant) ?? null
  }

  return { makes, models, generations, years, variants, vehicle }
}

/**
 * A selection changed at one step: later steps are cleared, and so is any
 * earlier choice the new value no longer allows, so a stale value can never
 * ride along into a vehicle that does not exist.
 */
const ORDER = ["make", "model", "generation", "year", "variant"] as const

export function choose<K extends keyof Selection>(
  sel: Selection,
  step: K,
  value: Selection[K]
): Selection {
  const next: Selection = {}
  for (const k of ORDER.slice(0, ORDER.indexOf(step))) {
    if (sel[k] !== undefined) next[k] = sel[k] as never
  }
  if (value !== undefined && value !== "") next[step] = value
  return next
}

/**
 * What a garage entry is called: the name plus every part that tells this
 * vehicle from its siblings (body, trim, bumper variant, market), taken from
 * the vehicle record itself.
 */
export const vehicleLabel = (v: PickerVehicle): string =>
  [vehicleName(v), v.bodyStyle, v.trim, v.bumperVariant, v.market]
    .map((p) => p?.trim())
    .filter(Boolean)
    .join(" ")
