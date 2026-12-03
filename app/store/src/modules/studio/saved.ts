/**
 * Saved builds: kept on this device only (localStorage), never sent to a
 * server, so saving a build shares nothing. Each entry is the build's own
 * query, re-read through `parseBuild` and re-spelt by `buildQuery`, so a saved
 * entry can only ever hold what a build link holds: catalogue ids and a budget.
 * Storage can refuse (private mode, quota): every read and write is guarded and
 * a refused save is reported, not pretended.
 */

import { buildQuery, parseBuild } from "./build.ts"

export const SAVED_KEY = "_hanzo_builds"
export const MAX_SAVED = 12
const MAX_TITLE = 120

export type SavedBuild = {
  /** The build's canonical query, `?` included. */
  query: string
  /** What the list calls it: the vehicle and the part count, set at save time. */
  title: string
  savedAt: number
}

/** The one seam to wherever the list lives (localStorage in a browser). */
export type Shelf = { read(): string | null; write(value: string): void }

const canonical = (query: string): string | null => {
  const b = parseBuild(Object.fromEntries(new URLSearchParams(query.replace(/^\?/, ""))))
  return b.vehicle ? buildQuery(b) : null
}

export function parseSaved(raw: string | null | undefined): SavedBuild[] {
  if (!raw) return []
  let list: unknown
  try {
    list = JSON.parse(raw)
  } catch {
    return []
  }
  if (!Array.isArray(list)) return []
  const out: SavedBuild[] = []
  for (const e of list) {
    if (!e || typeof e.query !== "string" || typeof e.title !== "string") continue
    const query = canonical(e.query)
    if (!query || out.some((s) => s.query === query)) continue
    out.push({
      query,
      title: e.title.slice(0, MAX_TITLE),
      savedAt: Number.isFinite(e.savedAt) ? e.savedAt : 0,
    })
  }
  return out.slice(0, MAX_SAVED)
}

/** Puts a build first; saving the same build again moves it, never repeats it. */
export function saveBuild(list: SavedBuild[], query: string, title: string, now: number): SavedBuild[] {
  const q = canonical(query)
  if (!q) return list
  const entry = { query: q, title: title.slice(0, MAX_TITLE), savedAt: now }
  return [entry, ...list.filter((s) => s.query !== q)].slice(0, MAX_SAVED)
}

export const forgetBuild = (list: SavedBuild[], query: string): SavedBuild[] =>
  list.filter((s) => s.query !== query)

export function readSaved(shelf: Shelf): SavedBuild[] {
  try {
    return parseSaved(shelf.read())
  } catch {
    return []
  }
}

/** False when storage would not keep it: the list then lasts this visit only. */
export function writeSaved(shelf: Shelf, list: SavedBuild[]): boolean {
  try {
    const value = JSON.stringify(list)
    shelf.write(value)
    return shelf.read() === value
  } catch {
    return false
  }
}
