/**
 * A build: one vehicle, the parts chosen for it, and a budget. The URL is the
 * build (`?v=<vehicle>&p=<variant>,<variant>&b=<budget>`), so a build renders on
 * the server, survives a reload, and is shared by copying the link. The link
 * holds catalogue ids and a number, nothing about the person who made it.
 *
 * Only a part the fitment API calls a fit (verified, or conditional with its
 * conditions) can be chosen. A part in a link that is no longer a fit is
 * dropped and counted, never shown as part of the build.
 *
 * Pure: the page renders what these functions return.
 */

import { verdictView, type EligibleRow } from "../garage/verdict.ts"

/** Where on the car a part sits, from the product's own `metadata.area`. */
export type Area = "front" | "side" | "rear"
export const AREAS: readonly Area[] = ["front", "side", "rear"]

export const MAX_PARTS = 30
export const MAX_BUDGET = 10_000_000
const ID = /^[A-Za-z0-9._:*-]{1,160}$/

export type Build = {
  vehicle: string | null
  /** Variant ids, in the order they were chosen, no repeats. */
  parts: string[]
  /** Whole units of the store's currency; null when none is set. */
  budget: number | null
}

export type Query = Record<string, string | string[] | undefined>

const first = (v: string | string[] | undefined) => (Array.isArray(v) ? v[0] : v)

/** Reads a build from a URL's query. Anything malformed is dropped, never guessed at. */
export function parseBuild(q: Query): Build {
  const v = first(q.v)?.trim()
  const parts: string[] = []
  for (const id of (first(q.p) ?? "").split(",")) {
    const t = id.trim()
    if (ID.test(t) && !parts.includes(t)) parts.push(t)
    if (parts.length === MAX_PARTS) break
  }
  const raw = first(q.b)?.trim() ?? ""
  const n = /^\d{1,8}$/.test(raw) ? Number(raw) : NaN
  return {
    vehicle: v && ID.test(v) ? v : null,
    parts,
    budget: Number.isInteger(n) && n > 0 && n <= MAX_BUDGET ? n : null,
  }
}

/** The build's query string, `?` included; the one spelling a build has. */
export function buildQuery(b: Build): string {
  const q = new URLSearchParams()
  if (b.vehicle) q.set("v", b.vehicle)
  if (b.parts.length) q.set("p", b.parts.join(","))
  if (b.budget !== null) q.set("b", String(b.budget))
  const s = q.toString()
  return s ? `?${s}` : ""
}

/** Adds a variant, or takes it out if it is already in. */
export function toggle(b: Build, variantId: string): Build {
  if (b.parts.includes(variantId)) return { ...b, parts: b.parts.filter((p) => p !== variantId) }
  if (b.parts.length >= MAX_PARTS) return b
  return { ...b, parts: [...b.parts, variantId] }
}

export type PartVariant = {
  id: string
  title?: string | null
  calculated_price?: {
    calculated_amount?: number | null
    currency_code?: string | null
  } | null
}

export type PartProduct = {
  id: string
  title?: string | null
  handle?: string | null
  thumbnail?: string | null
  images?: { url?: string | null }[] | null
  metadata?: Record<string, unknown> | null
  variants?: PartVariant[] | null
}

/** The product's area, when the merchant has set one this page knows. */
export function areaOf(p: Pick<PartProduct, "metadata">): Area | null {
  const a = p.metadata?.area
  if (typeof a !== "string") return null
  const t = a.trim().toLowerCase()
  return (AREAS as readonly string[]).includes(t) ? (t as Area) : null
}

/** The shop's own image of the part, if there is one. */
export const photoOf = (p: Pick<PartProduct, "thumbnail" | "images">): string | null =>
  p.thumbnail || p.images?.find((i) => i?.url)?.url || null

export type PartOption<P extends PartProduct = PartProduct> = {
  row: EligibleRow
  product: P
  /** The variants this verdict covers, in the catalogue's order. */
  variants: NonNullable<P["variants"]>
  area: Area | null
}

/**
 * The parts that may go into a build: rows the API calls a fit, joined to the
 * catalogue's product. As in the API's own resolution, a variant's own row
 * beats its product's row: a variant row covers that variant, and a product row
 * covers only the variants with no row of their own and not listed as excepted.
 * A part the catalogue cannot name, or that covers no variant, is not an option.
 */
export function partOptions<P extends PartProduct>(
  rows: EligibleRow[] | null | undefined,
  products: Map<string, P>
): PartOption<P>[] {
  const isVariantRow = (r: EligibleRow) => !!r.variantId && r.variantId !== "*"
  const own = new Set((rows ?? []).filter(isVariantRow).map((r) => `${r.productId}\u0000${r.variantId}`))
  const out: PartOption<P>[] = []
  const taken = new Set<string>()
  for (const row of rows ?? []) {
    const view = verdictView(row)
    if (!view || view.tone === "unconfirmed") continue
    const product = products.get(row.productId)
    if (!product) continue
    const except = new Set(row.exceptVariants ?? [])
    const variants = (product.variants ?? []).filter(
      (v) =>
        !taken.has(v.id) &&
        (isVariantRow(row)
          ? v.id === row.variantId
          : !except.has(v.id) && !own.has(`${row.productId}\u0000${v.id}`))
    ) as NonNullable<P["variants"]>
    if (!variants.length) continue
    for (const v of variants) taken.add(v.id)
    out.push({ row, product, variants, area: areaOf(product) })
  }
  return out
}

export type Chosen<P extends PartProduct = PartProduct> = {
  option: PartOption<P>
  variant: NonNullable<P["variants"]>[number]
}

/** The build's parts that are still options, in build order, and how many are not. */
export function chosenParts<P extends PartProduct>(
  b: Build,
  options: PartOption<P>[]
): { chosen: Chosen<P>[]; dropped: number } {
  const byVariant = new Map<string, Chosen<P>>()
  for (const option of options)
    for (const variant of option.variants) byVariant.set(variant.id, { option, variant })
  const chosen = b.parts.map((id) => byVariant.get(id)).filter((c): c is Chosen<P> => !!c)
  return { chosen, dropped: b.parts.length - chosen.length }
}

export type Totals = {
  /** Null when nothing priced is chosen, or when prices disagree on currency. */
  currency: string | null
  total: number
  /** Chosen parts with no price: never counted as free. */
  unpriced: number
  /** Prices in more than one currency: no total is given. */
  mixed: boolean
  /** Budget minus total; null with no budget or no total. */
  remaining: number | null
}

const price = (v: PartVariant) => {
  const amount = v.calculated_price?.calculated_amount
  const currency = v.calculated_price?.currency_code?.toLowerCase()
  return typeof amount === "number" && Number.isFinite(amount) && amount >= 0 && currency
    ? { amount, currency }
    : null
}

/** Rounds to the currency's own minor unit (2 for EUR, 0 for JPY, 3 for KWD). */
const minorUnit = (currency: string | null) => {
  let digits = 2
  try {
    if (currency)
      digits = new Intl.NumberFormat("en", { style: "currency", currency }).resolvedOptions()
        .maximumFractionDigits ?? 2
  } catch {}
  const f = 10 ** digits
  return (n: number) => Math.round((n + Number.EPSILON) * f) / f
}

export function totals(chosen: { variant: PartVariant }[], budget: number | null): Totals {
  let currency: string | null = null
  let total = 0
  let unpriced = 0
  let mixed = false
  for (const { variant } of chosen) {
    const p = price(variant)
    if (!p) {
      unpriced++
      continue
    }
    if (currency && currency !== p.currency) mixed = true
    currency ??= p.currency
    total += p.amount
  }
  if (mixed) return { currency: null, total: 0, unpriced, mixed, remaining: null }
  const round = minorUnit(currency)
  total = round(total)
  return {
    currency,
    total,
    unpriced,
    mixed,
    remaining: budget !== null && currency ? round(budget - total) : null,
  }
}
