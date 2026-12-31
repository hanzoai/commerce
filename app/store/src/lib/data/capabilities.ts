"use client"

import { useEffect, useState } from "react"
import { capability } from "@lib/data/capability"
import { listVehicles } from "@lib/data/fitment"

/**
 * What this shop has declared about itself. A feature a merchant asked for is
 * shown only by a shop whose own data says it sells that way; every other shop
 * has no trace of it.
 *
 * Fitment (and with it the garage and the build studio) is declared by holding
 * vehicles: a shop with a car book offers it, a shop without one does not.
 */
export const offersFitment = capability(listVehicles)

/** Whether fitment is offered; undefined until the shop has answered. */
export function useFitment(): boolean | undefined {
  const [offered, setOffered] = useState<boolean>()
  useEffect(() => {
    let live = true
    offersFitment().then((v) => live && setOffered(v))
    return () => {
      live = false
    }
  }, [])
  return offered
}
