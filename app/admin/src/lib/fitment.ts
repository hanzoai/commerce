/**
 * Fitment review — request building and answer reading, as pure functions.
 *
 * The wire is commerce's own (api/fitment, mounted under /v1/commerce):
 *
 *   GET  vehicle                         the org's vehicles
 *   GET  fitment?vehicleId=<id>          every verdict recorded for one vehicle,
 *                                        each with its evidence and revisions
 *   POST fitment/:id/assess              {verdict, conditions?, note?}  a new revision
 *   POST fitment/:id/evidence            {kind, source, note?}          a new evidence item
 *
 * The SERVER decides whether an assessment stands (models/fitment/rules.go): a
 * verified fit needs evidence of a verifying kind, an incompatible one needs some
 * evidence, conditions belong to a conditional fit only. Nothing here repeats
 * those rules; the screen sends the request and shows the server's refusal in its
 * own words. Evidence and revisions are append-only on the server, and nothing
 * here offers to edit or remove one. Component-free so Node runs it.
 */
import type { Built, Outcome } from './fulfil'

/** The four verdicts, in models/fitment/rules.go order. */
export const VERDICTS = ['verified', 'conditional', 'incompatible', 'unknown'] as const
export type Verdict = (typeof VERDICTS)[number]

/**
 * How a verdict reads on the grey ladder (`@hanzo/ui` StatusTag tones): a settled
 * fit, a fit that holds only under conditions, a stop, and nothing known. Generic
 * status words would read `unknown` as an error and `conditional` as nothing.
 */
export const VERDICT_TONE = { verified: 'settled', conditional: 'moving', incompatible: 'stopped', unknown: 'quiet' } as const

export const toneOf = (verdict: string) => VERDICT_TONE[verdict as Verdict] ?? 'quiet'

/** The evidence kinds models/fitment/rules.go accepts, in its order. */
export const EVIDENCE_KINDS = [
  'supplier_spec',
  'oem_part_number_match',
  'test_fit_photo',
  'customer_confirmed_install',
  'customer_report',
  'internal_note',
] as const
export type EvidenceKind = (typeof EVIDENCE_KINDS)[number]

export type Evidence = {
  seq: number
  kind: string
  source: string
  note?: string
  recordedBy: string
  recordedAt: string
}

export type Revision = {
  seq: number
  verdict: string
  conditions?: string
  note?: string
  recordedBy: string
  recordedAt: string
}

export type Fitment = {
  id: string
  productId: string
  variantId?: string
  vehicleId: string
  verdict: string
  conditions?: string
  recordedBy?: string
  evidence?: Evidence[] | null
  revisions?: Revision[] | null
}

export type Vehicle = {
  id: string
  make?: string
  model?: string
  generation?: string
  bodyStyle?: string
  trim?: string
  bumperVariant?: string
  market?: string
  yearFrom?: number
  yearTo?: number
}

const seg = (id: string) => encodeURIComponent(id)

/** The model years a vehicle covers: "2019–2022", "2021–" while still in production, "" when none are held. */
export function years(v: Vehicle): string {
  if (!v.yearFrom) return ''
  return v.yearTo ? `${v.yearFrom}–${v.yearTo}` : `${v.yearFrom}–`
}

/** How a vehicle reads in a heading: its identity fields as recorded, then its years. Falls back to its id. */
export function vehicleLabel(v: Vehicle): string {
  const name = [v.make, v.model, v.generation, v.bodyStyle, v.trim, v.bumperVariant].filter((s) => s && s.trim()).join(' ')
  const y = years(v)
  return (name || v.id) + (y ? ` (${y})` : '')
}

/** The query that lists one vehicle's verdicts; the server refuses an unbounded list. */
export const reviewQuery = (vehicleId: string): string => `?vehicleId=${encodeURIComponent(vehicleId)}`

/** How many verdicts of each kind the rows hold, in VERDICTS order; a verdict the server adds later is counted under its own name. */
export function tally(rows: Pick<Fitment, 'verdict'>[]): [string, number][] {
  const n = new Map<string, number>(VERDICTS.map((v) => [v, 0]))
  for (const r of rows) n.set(r.verdict, (n.get(r.verdict) ?? 0) + 1)
  return [...n.entries()]
}

/** Rows a reviewer looks at first: the ones that are not yet settled (unknown, then conditional), then the rest, each by id. */
export function reviewOrder<T extends Pick<Fitment, 'id' | 'verdict'>>(rows: T[]): T[] {
  const rank = (v: string) => ({ unknown: 0, conditional: 1, incompatible: 2, verified: 3 })[v] ?? 4
  return [...rows].sort((a, b) => rank(a.verdict) - rank(b.verdict) || a.id.localeCompare(b.id))
}

/**
 * A new assessment. Conditions are sent only with a conditional verdict, the one
 * the server lets carry them. Refuses a missing row or verdict before any call.
 */
export function assessRequest(id: string, verdict: string, conditions = '', note = ''): Built {
  if (!id) return { ok: false, message: 'No fitment selected.' }
  if (!(VERDICTS as readonly string[]).includes(verdict)) return { ok: false, message: 'Choose a verdict.' }
  const body: Record<string, unknown> = { verdict }
  if (verdict === 'conditional' && conditions.trim()) body.conditions = conditions.trim()
  if (note.trim()) body.note = note.trim()
  return { ok: true, request: { kind: 'fitment', suffix: `${seg(id)}/assess`, body } }
}

/** A new evidence item. Refuses a missing row, kind or source before any call. */
export function evidenceRequest(id: string, kind: string, source: string, note = ''): Built {
  if (!id) return { ok: false, message: 'No fitment selected.' }
  if (!(EVIDENCE_KINDS as readonly string[]).includes(kind)) return { ok: false, message: 'Choose what kind of evidence this is.' }
  if (!source.trim()) return { ok: false, message: 'Say where the evidence is: a document link, photo, order or part number.' }
  const body: Record<string, unknown> = { kind, source: source.trim() }
  if (note.trim()) body.note = note.trim()
  return { ok: true, request: { kind: 'fitment', suffix: `${seg(id)}/evidence`, body } }
}

const count = (xs: unknown[] | null | undefined) => (Array.isArray(xs) ? xs.length : 0)

/**
 * What the answer to an assess or evidence call says happened. Done only when the
 * returned fitment holds one more revision (assess) or evidence item (evidence)
 * than the row the reviewer acted on; anything else is unconfirmed.
 */
export function fitmentOutcome(action: 'assess' | 'evidence', before: Fitment, answer: Fitment | null): Outcome {
  if (action === 'assess') {
    const last = answer?.revisions?.[count(answer.revisions) - 1]
    if (answer && last && count(answer.revisions) > count(before.revisions)) {
      return { state: 'done', message: `Recorded as ${last.verdict}${last.conditions ? ` (${last.conditions})` : ''}, revision ${last.seq}.` }
    }
    return { state: 'unconfirmed', message: 'The server answered without a new revision, so nothing is shown as changed. Reload to see the record.' }
  }
  const last = answer?.evidence?.[count(answer.evidence) - 1]
  if (answer && last && count(answer.evidence) > count(before.evidence)) {
    return { state: 'done', message: `Evidence ${last.seq} recorded.` }
  }
  return { state: 'unconfirmed', message: 'The server answered without the new evidence, so nothing is shown as added. Reload to see the record.' }
}

/** A fitment row as the review shows it: the server's row plus the product name read from the product list. */
export type Named = Fitment & { productName?: string }

/**
 * The row to keep when a write's answer arrives. Lineage only grows, so an answer
 * holding less evidence or fewer revisions than the row already shown is an older
 * snapshot (two writes crossed in flight) and is not allowed to roll the row back.
 * A newer answer REPLACES the row (only the joined product name is carried over):
 * the server omits empty fields, so merging would keep a value it has cleared.
 */
export function newer(shown: Named, answer: Fitment): Named {
  const grew = count(answer.evidence) >= count(shown.evidence) && count(answer.revisions) >= count(shown.revisions)
  return answer.id === shown.id && grew ? { ...answer, productName: shown.productName } : shown
}
