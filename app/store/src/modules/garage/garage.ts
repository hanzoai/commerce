/**
 * The garage: the vehicles a visitor has told us about, one of them active.
 * It lives in a first-party cookie so the server can render the parts page for
 * the active vehicle without a round trip, and so a person who clears it loses
 * nothing we hold. Storage can refuse (private mode, blocked cookies): every
 * read and write here is guarded and the garage then simply lives for the page.
 * Pure over an injected CookieJar so the storage failure paths are testable.
 */

export const GARAGE_COOKIE = "_hanzo_garage"
export const MAX_VEHICLES = 8
/** Browsers drop a cookie past about 4KB without saying so; stay well under. */
export const MAX_COOKIE_CHARS = 3500

export type GarageEntry = {
  /** The API's vehicle id: the only thing the server trusts. */
  id: string
  /** The name shown in the header, taken from the real vehicle at add time. */
  label: string
  /** The model year the visitor picked, within the vehicle's span. */
  year: number
}

export type Garage = { vehicles: GarageEntry[]; active: string | null }

export const emptyGarage = (): Garage => ({ vehicles: [], active: null })

export const activeEntry = (g: Garage): GarageEntry | null =>
  g.vehicles.find((v) => v.id === g.active) ?? null

/** Adds (or updates) a vehicle and makes it active. The oldest is dropped past the cap. */
export function addVehicle(g: Garage, entry: GarageEntry): Garage {
  const rest = g.vehicles.filter((v) => v.id !== entry.id)
  let vehicles = [...rest, entry].slice(-MAX_VEHICLES)
  const size = (vs: GarageEntry[]) => serializeGarage({ vehicles: vs, active: entry.id }).length
  while (vehicles.length > 1 && size(vehicles) > MAX_COOKIE_CHARS) vehicles = vehicles.slice(1)
  return { vehicles, active: entry.id }
}

export function removeVehicle(g: Garage, id: string): Garage {
  const vehicles = g.vehicles.filter((v) => v.id !== id)
  const active =
    g.active === id ? (vehicles[vehicles.length - 1]?.id ?? null) : g.active
  return { vehicles, active }
}

export function setActive(g: Garage, id: string): Garage {
  return g.vehicles.some((v) => v.id === id) ? { ...g, active: id } : g
}

const isEntry = (v: unknown): v is GarageEntry =>
  !!v &&
  typeof (v as GarageEntry).id === "string" &&
  (v as GarageEntry).id !== "" &&
  typeof (v as GarageEntry).label === "string" &&
  Number.isInteger((v as GarageEntry).year)

/** Reads a stored garage. Anything malformed is dropped, never repaired by guessing. */
export function parseGarage(raw: string | null | undefined): Garage {
  if (!raw) return emptyGarage()
  let parsed: unknown
  for (const text of [raw, safeDecode(raw)]) {
    try {
      parsed = JSON.parse(text)
      break
    } catch {}
  }
  const list = (parsed as { vehicles?: unknown } | null)?.vehicles
  if (!Array.isArray(list)) return emptyGarage()
  const seen = new Set<string>()
  const vehicles: GarageEntry[] = []
  for (const v of list) {
    if (isEntry(v) && !seen.has(v.id)) {
      seen.add(v.id)
      vehicles.push({ id: v.id, label: v.label, year: v.year })
    }
  }
  const active = (parsed as { active?: unknown }).active
  return {
    vehicles: vehicles.slice(-MAX_VEHICLES),
    active: typeof active === "string" && seen.has(active) ? active : (vehicles[vehicles.length - 1]?.id ?? null),
  }
}

const safeDecode = (s: string) => {
  try {
    return decodeURIComponent(s)
  } catch {
    return s
  }
}

export const serializeGarage = (g: Garage) =>
  encodeURIComponent(JSON.stringify({ vehicles: g.vehicles, active: g.active }))

/** The one seam to wherever the cookie lives (document.cookie in a browser). */
export type CookieJar = { read(): string; write(value: string | null): void }

export function readGarage(jar: CookieJar): Garage {
  try {
    return parseGarage(jar.read())
  } catch {
    return emptyGarage()
  }
}

/** Returns false when the browser refused to keep it; the caller says so. */
export function writeGarage(jar: CookieJar, g: Garage): boolean {
  try {
    jar.write(g.vehicles.length ? serializeGarage(g) : null)
    // A browser may drop a cookie without throwing: ask what it kept.
    return serializeGarage(parseGarage(jar.read())) === serializeGarage(g)
  } catch {
    return false
  }
}
