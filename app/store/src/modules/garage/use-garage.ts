"use client"

import { useSyncExternalStore } from "react"

import {
  GARAGE_COOKIE,
  addVehicle,
  emptyGarage,
  readGarage,
  removeVehicle,
  setActive,
  writeGarage,
  type CookieJar,
  type Garage,
  type GarageEntry,
} from "./garage"

/**
 * The browser's garage: one cookie, one in-memory copy every component on the
 * page reads, so the header and the garage page never disagree. Server render
 * and first paint see the empty garage (the same on both sides, so no
 * hydration mismatch); the cookie is read on the first client snapshot.
 */

const SERVER: Garage = emptyGarage()
const YEAR = 60 * 60 * 24 * 365

const jar: CookieJar = {
  read() {
    const hit = document.cookie
      .split("; ")
      .find((c) => c.startsWith(`${GARAGE_COOKIE}=`))
    return hit ? hit.slice(GARAGE_COOKIE.length + 1) : ""
  },
  write(value) {
    const secure = location.protocol === "https:" ? "; Secure" : ""
    document.cookie = value
      ? `${GARAGE_COOKIE}=${value}; path=/; max-age=${YEAR}; SameSite=Lax${secure}`
      : `${GARAGE_COOKIE}=; path=/; max-age=0; SameSite=Lax${secure}`
  },
}

let current: Garage | null = null
let persisted = true
const listeners = new Set<() => void>()

const snapshot = () => (current ??= readGarage(jar))

function commit(next: Garage) {
  current = next
  persisted = writeGarage(jar, next)
  listeners.forEach((l) => l())
}

const subscribe = (l: () => void) => {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

export function useGarage() {
  const garage = useSyncExternalStore(subscribe, snapshot, () => SERVER)
  return {
    garage,
    /** False when the browser would not keep the cookie: the garage lasts this visit only. */
    persisted,
    add: (entry: GarageEntry) => commit(addVehicle(snapshot(), entry)),
    remove: (id: string) => commit(removeVehicle(snapshot(), id)),
    activate: (id: string) => commit(setActive(snapshot(), id)),
  }
}
