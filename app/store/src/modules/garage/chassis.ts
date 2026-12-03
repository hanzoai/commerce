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

const FIELDS = [
  "generation",
  "model",
  "make",
  "bodyStyle",
  "trim",
  "bumperVariant",
] as const

export type VehicleMatch = {
  /** The vehicles the words name, best match only, ordered by label. */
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

  type Hit = { vehicle: PickerVehicle; score: number; used: Set<number> }
  const hits: Hit[] = []
  for (const vehicle of vehicles) {
    const used = new Set<number>()
    const hit = new Set<string>()
    for (const field of FIELDS) {
      const value = vehicle[field]
      if (!value) continue
      const key = compact(value)
      if (key.length < MIN_KEY) continue
      const at = spans.get(key)
      if (!at) continue
      hit.add(field)
      for (const span of at) span.forEach((i) => used.add(i))
    }
    // A make or a trim alone names too many cars: a chassis or model must hit.
    if (hit.has("generation") || hit.has("model")) {
      hits.push({ vehicle, score: hit.size, used })
    }
  }
  if (!hits.length) return none(q)

  const best = Math.max(...hits.map((h) => h.score))
  const kept = hits.filter((h) => h.score === best)
  const used = new Set<number>()
  kept.forEach((h) => h.used.forEach((i) => used.add(i)))

  return {
    vehicles: kept
      .map((h) => h.vehicle)
      .sort((a, b) =>
        vehicleLabel(a).localeCompare(vehicleLabel(b), "en", { numeric: true })
      )
      .slice(0, max),
    matched: words.filter((_, i) => used.has(i)).join(" "),
    rest: words.filter((_, i) => !used.has(i)).join(" "),
  }
}
