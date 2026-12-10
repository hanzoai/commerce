"use client"

import { useSyncExternalStore } from "react"

import {
  SAVED_KEY,
  forgetBuild,
  readSaved,
  saveBuild,
  writeSaved,
  type SavedBuild,
  type Shelf,
} from "./saved"

/**
 * This device's saved builds: one localStorage entry, one in-memory copy every
 * component on the page reads. Server render and first paint see none (the
 * same on both sides, so no hydration mismatch); storage is read on the first
 * client snapshot.
 */

const NONE: SavedBuild[] = []

const shelf: Shelf = {
  read: () => window.localStorage.getItem(SAVED_KEY),
  write: (v) => window.localStorage.setItem(SAVED_KEY, v),
}

let current: SavedBuild[] | null = null
let persisted = true
const listeners = new Set<() => void>()

const snapshot = () => (current ??= readSaved(shelf))
const notify = () => listeners.forEach((l) => l())

/**
 * Applies a change to what storage holds NOW, not to the copy read at first
 * render, so a build saved in another tab since is kept. When storage would
 * not keep the list, the in-memory copy is all there is and is used instead.
 */
function commit(change: (list: SavedBuild[]) => SavedBuild[]) {
  const base = persisted ? readSaved(shelf) : snapshot()
  current = change(base)
  persisted = writeSaved(shelf, current)
  notify()
}

// Another tab saved or removed a build: read it again.
const onStorage = (e: StorageEvent) => {
  if (e.key !== null && e.key !== SAVED_KEY) return
  current = readSaved(shelf)
  notify()
}

const subscribe = (l: () => void) => {
  if (!listeners.size) window.addEventListener("storage", onStorage)
  listeners.add(l)
  return () => {
    listeners.delete(l)
    if (!listeners.size) window.removeEventListener("storage", onStorage)
  }
}

export function useSavedBuilds() {
  const saved = useSyncExternalStore(subscribe, snapshot, () => NONE)
  return {
    saved,
    /** False when the browser would not keep the list: it lasts this visit only. */
    persisted,
    save: (query: string, title: string) => commit((l) => saveBuild(l, query, title, Date.now())),
    forget: (query: string) => commit((l) => forgetBuild(l, query)),
  }
}
