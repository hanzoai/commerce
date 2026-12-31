"use client"

import { useEffect, useState } from "react"
import { capability, type Capability } from "@lib/data/capability"
import { listVehicles } from "@lib/data/fitment"

/**
 * What this shop has declared about itself. A feature a merchant asked for is
 * shown only by a shop whose own data says it sells that way; every other shop
 * has no trace of it.
 *
 * Fitment (and with it the garage and the build studio) is declared by holding
 * vehicles. Where the car book cannot be read, nothing invites a shopper in, and
 * whatever they asked for that depends on it says so: it is never answered as if
 * the shop had no fitment, which would show parts that may not fit their car.
 */
export const offersFitment = capability(listVehicles)

/** The answer; undefined until there is one. */
export function useFitment(): Capability | undefined {
  const [answer, setAnswer] = useState<Capability>()
  useEffect(() => {
    let live = true
    offersFitment().then((a) => live && setAnswer(a))
    return () => {
      live = false
    }
  }, [])
  return answer
}
