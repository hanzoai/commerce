import "server-only"

import { cookies } from "next/headers"

import { GARAGE_COOKIE, parseGarage } from "@modules/garage/garage"

/** The visitor's garage as the request carries it (the same cookie the browser writes). */
export const getGarage = async () =>
  parseGarage((await cookies()).get(GARAGE_COOKIE)?.value)

/** The garage's vehicles as catalogue facets: a vehicle id and its label. */
export const getGarageFacets = async () =>
  (await getGarage()).vehicles.map((v) => ({ handle: v.id, label: v.label }))
