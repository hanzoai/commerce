import { readBrowserCookie } from "@lib/data/cookies"
import { GARAGE_COOKIE, parseGarage } from "@modules/garage/garage"

/** The visitor's garage's vehicles as catalogue facets: a vehicle id and its label. */
export const getGarageFacets = () =>
  parseGarage(readBrowserCookie(GARAGE_COOKIE)).vehicles.map((v) => ({
    handle: v.id,
    label: v.label,
  }))
