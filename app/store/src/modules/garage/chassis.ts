import { vehicleLabel, type PickerVehicle } from "./picker.ts"

/**
 * Chassis search: the words in a catalogue search that name a car the shop
 * carries ("G80", "g 80", "Series 3 G80 sport"), matched against the REAL
 * vehicle list. It only ever points at vehicles that exist; the page offers
 * them as a choice and never applies one on its own, so a search for a word
 * that happens to be a chassis code still searches product names.
 *
 * Spelling variants are one key: case, spaces, hyphens, dots and accents are
 * ignored ("G-80", "g80", "Mk.7", "MK 7"). Merchant synonyms (nicknames,
 * product-term aliases) have no field in the API, so none are invented here.
 */

/** Letters and digits only, lowercased and unaccented. */
export const compact = (s: string): string =>
  s
    .normalize("NFKD")
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]/gu, "")

/** Shorter keys ("3", "m") collide with ordinary words and are not matched. */
const MIN_KEY = 2
/** The longest run of words one vehicle field can span ("3 series sport"). */
const MAX_SPAN = 3

/** Words that name the car: they pick vehicles and leave the product search. */
const NAMING = ["generation", "model", "make"] as const
/**
 * Words that tell a car's versions apart. They are also ordinary product words
 * ("sport", "saloon"), so they only rank the vehicles and stay in the search.
 */
const RANKING = ["bodyStyle", "trim", "bumperVariant"] as const

export type VehicleMatch = {
  /** Every vehicle the words name, best ranked first, then by label. */
  vehicles: PickerVehicle[]
  /** The words that named them, in the order typed ("G80 sport"). */
  matched: string
  /** The rest of the search, to keep searching product names with. */
  rest: string
}

const none = (q: string): VehicleMatch => ({
  vehicles: [],
  matched: "",
  rest: q.trim(),
})

export function matchVehicles(
  q: string,
  vehicles: PickerVehicle[],
  max = 8
): VehicleMatch {
  const words = q.split(/\s+/).filter(Boolean)
  if (!words.length || !vehicles.length) return none(q)

  // Every run of up to MAX_SPAN words, by its key: "g 80" and "g80" meet.
  const spans = new Map<string, number[][]>()
  for (let i = 0; i < words.length; i++) {
    for (let j = i + 1; j <= Math.min(words.length, i + MAX_SPAN); j++) {
      const key = compact(words.slice(i, j).join(""))
      if (key.length < MIN_KEY) continue
      const at = spans.get(key) ?? []
      at.push(Array.from({ length: j - i }, (_, k) => i + k))
      spans.set(key, at)
    }
  }

  type Hit = { vehicle: PickerVehicle; rank: number; used: Set<number> }
  const hits = (
    vehicle: PickerVehicle,
    fields: readonly (keyof PickerVehicle)[]
  ) => {
    const used = new Set<number>()
    const named = new Set<string>()
    for (const field of fields) {
      const value = vehicle[field]
      if (typeof value !== "string") continue
      const key = compact(value)
      const at = key.length >= MIN_KEY ? spans.get(key) : undefined
      if (!at) continue
      named.add(field)
      for (const span of at) span.forEach((i) => used.add(i))
    }
    return { named, used }
  }

  const found: (Hit & { chassis: boolean })[] = []
  for (const vehicle of vehicles) {
    const { named, used } = hits(vehicle, NAMING)
    // A make alone names too many cars: a chassis or model must be named.
    if (!named.has("generation") && !named.has("model")) continue
    const rank = hits(vehicle, RANKING).named.size
    found.push({ vehicle, rank, used, chassis: named.has("generation") })
  }
  if (!found.length) return none(q)
  // A chassis code is the more exact name: once one is named, the model's
  // other generations are not what was asked for.
  const kept = found.some((h) => h.chassis)
    ? found.filter((h) => h.chassis)
    : found

  const used = new Set<number>()
  kept.forEach((h) => h.used.forEach((i) => used.add(i)))

  return {
    vehicles: kept
      .sort(
        (a, b) =>
          b.rank - a.rank ||
          vehicleLabel(a.vehicle).localeCompare(vehicleLabel(b.vehicle), "en", {
            numeric: true,
          })
      )
      .map((h) => h.vehicle)
      .slice(0, max),
    matched: words.filter((_, i) => used.has(i)).join(" "),
    rest: words.filter((_, i) => !used.has(i)).join(" "),
  }
}
