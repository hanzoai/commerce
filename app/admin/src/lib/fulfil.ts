/**
 * Inventory adjust and parcel ship/cancel — request building and answer
 * mapping, as pure functions.
 *
 * The wire is commerce's own (api/inventory, api/fulfillment):
 *
 *   POST <inventorylevel>/:id/adjust   {stockedQuantity?, incomingQuantity?}
 *        DELTAS, not new totals. The admin changes stocked and incoming only:
 *        reserved is explained by the holds orders record on the level, so no
 *        request here carries it. 409 "insufficient available stock" when
 *        stocked - reserved would go negative. No reason field exists.
 *   POST <fulfillment>/:id/ship        {labels?: [{trackingNumber, trackingUrl, labelUrl}]}
 *        marks THIS parcel shipped (shippedAt = now) and records tracking. It
 *        does not change stock levels. 400 when canceled; repeating it is
 *        idempotent. No generic fulfillment create/update route is called.
 *   POST <fulfillment>/:id/cancel      sets canceledAt = now. 400 when already canceled,
 *        409 when the parcel has shipped.
 *
 * Nothing here is optimistic: a row is shipped/canceled only because the server's
 * answer carries `shippedAt` / `canceledAt`. Component-free so Node runs it.
 */

export type Level = {
  id?: string
  inventoryItemId?: string
  locationId?: string
  stockedQuantity?: number
  reservedQuantity?: number
  incomingQuantity?: number
}

export type FulfilmentRow = {
  id?: string
  orderId?: string
  shippedAt?: string | null
  canceledAt?: string | null
  packedAt?: string | null
  deliveredAt?: string | null
  labels?: { trackingNumber?: string }[] | null
}

/** A POST against `<kind>/<suffix>`; the client resolves `kind` to its address. */
export type ActionRequest = { kind: string; suffix: string; body?: Record<string, unknown> }

export type Deltas = { stocked?: number; incoming?: number }

export type Built = { ok: true; request: ActionRequest } | { ok: false; message: string }

const seg = (id: string) => encodeURIComponent(id)

const whole = (n: number | undefined): n is number => typeof n === 'number' && Number.isInteger(n) && n !== 0

/** The adjust request for one level. Refuses a change of nothing, or of a fraction, before any call. */
export function adjustRequest(levelId: string, d: Deltas): Built {
  if (!levelId) return { ok: false, message: 'No inventory level selected.' }
  for (const v of [d.stocked, d.incoming]) {
    if (v !== undefined && !Number.isInteger(v)) return { ok: false, message: 'Quantities are whole numbers.' }
  }
  const body: Record<string, unknown> = {}
  if (whole(d.stocked)) body.stockedQuantity = d.stocked
  if (whole(d.incoming)) body.incomingQuantity = d.incoming
  if (Object.keys(body).length === 0) return { ok: false, message: 'Enter a change to apply.' }
  return { ok: true, request: { kind: 'inventorylevel', suffix: `${seg(levelId)}/adjust`, body } }
}

/** The ship request: marks the parcel shipped; no stock moves. A tracking number is the one thing the endpoint takes; blank sends none. */
export function shipRequest(id: string, trackingNumber?: string): Built {
  if (!id) return { ok: false, message: 'No fulfilment selected.' }
  const t = (trackingNumber ?? '').trim()
  const body = t ? { labels: [{ trackingNumber: t, trackingUrl: '', labelUrl: '' }] } : undefined
  return { ok: true, request: { kind: 'fulfillment', suffix: `${seg(id)}/ship`, body } }
}

export function cancelRequest(id: string): Built {
  if (!id) return { ok: false, message: 'No fulfilment selected.' }
  return { ok: true, request: { kind: 'fulfillment', suffix: `${seg(id)}/cancel` } }
}

export type FulfilState = 'canceled' | 'delivered' | 'shipped' | 'packed' | 'pending'

/** What a fulfilment IS, read from its own timestamps and nothing else. A cancel outranks the rest. */
export function fulfilState(r: FulfilmentRow): FulfilState {
  if (r.canceledAt) return 'canceled'
  if (r.deliveredAt) return 'delivered'
  if (r.shippedAt) return 'shipped'
  if (r.packedAt) return 'packed'
  return 'pending'
}

/**
 * Which actions the row offers. The server would let a shipped one ship again; the screen does not offer it.
 * Cancel is offered only where the server accepts it: a parcel with no shippedAt and no canceledAt
 * (models/fulfillmentmodel CheckCancel refuses a shipped one with 409).
 */
export function fulfilActions(r: FulfilmentRow): { ship: boolean; cancel: boolean } {
  const s = fulfilState(r)
  return { ship: s === 'pending' || s === 'packed', cancel: !r.shippedAt && s !== 'canceled' }
}

/** The tracking numbers the server holds for a row, in order. */
export function trackingOf(r: FulfilmentRow): string[] {
  return (r.labels ?? []).map((l) => (l.trackingNumber ?? '').trim()).filter(Boolean)
}

/** Stock on hand less reserved — the figure commerce's oversell guard holds at or above zero. */
export function available(l: Level): number | null {
  return typeof l.stockedQuantity === 'number' && typeof l.reservedQuantity === 'number' ? l.stockedQuantity - l.reservedQuantity : null
}

/** The server's own words from a failed call's body (`{"error":{"message"}}`), else the raw text, else the status. */
export function serverMessage(raw: string, status: number): string {
  try {
    const m = (JSON.parse(raw) as { error?: { message?: unknown } | string })?.error
    if (typeof m === 'string' && m) return m
    if (m && typeof m === 'object' && typeof m.message === 'string' && m.message) return m.message
  } catch {
    /* not JSON */
  }
  return raw.trim() || `Request failed (${status}).`
}

export type Outcome =
  | { state: 'done'; message: string }
  | { state: 'refused'; message: string }
  | { state: 'unconfirmed'; message: string }

/** What the answer to a ship/cancel says happened. Done only when the returned row carries the timestamp. */
export function fulfilOutcome(action: 'ship' | 'cancel', answer: FulfilmentRow | null): Outcome {
  const stamp = action === 'ship' ? answer?.shippedAt : answer?.canceledAt
  if (stamp) return { state: 'done', message: action === 'ship' ? `Shipped ${stamp}.` : `Canceled ${stamp}.` }
  return { state: 'unconfirmed', message: `The server answered without a ${action === 'ship' ? 'shipped' : 'canceled'} time, so nothing is marked ${action === 'ship' ? 'shipped' : 'canceled'}. Refresh to see the record.` }
}

/** What the answer to an adjust says: the level the server now holds. */
export function adjustOutcome(answer: Level | null): Outcome {
  const a = answer ? available(answer) : null
  if (!answer || a === null) return { state: 'unconfirmed', message: 'The server answered without the new quantities. Refresh to see the level.' }
  return { state: 'done', message: `Now ${answer.stockedQuantity} in stock, ${answer.reservedQuantity} reserved, ${a} available${typeof answer.incomingQuantity === 'number' ? `, ${answer.incomingQuantity} incoming` : ''}.` }
}

/** A failed call, said as the server said it; 409 and 400 are the server's refusals, not outages. */
export function refusal(status: number, message: string): Outcome {
  return { state: 'refused', message: status === 409 || status === 400 ? message : status === 404 ? `Not found: ${message}` : `${message} (HTTP ${status})` }
}

export type Join = {
  /** The other list's kind (`stocklocation`). */
  kind: string
  /** The field on each row that names a row of the other list. */
  key: string
  /** The field of the other list that reads as its name. */
  field: string
  /** Where the name is written on the row. */
  as: string
}

type Loose = Record<string, unknown>

/**
 * Label each row with the name of the row it points at, and order the rows by that name so
 * a list reads per location. A row whose target is not in `others` (or an `others` that
 * could not be read: `null`) keeps its own id as the label — never a made-up name.
 */
export function joinNames<T extends Loose>(rows: T[], others: Loose[] | null, j: Join): T[] {
  const names = new Map<string, string>()
  for (const o of others ?? []) {
    if (typeof o.id === 'string' && typeof o[j.field] === 'string' && o[j.field]) names.set(o.id, o[j.field] as string)
  }
  const label = (r: T) => {
    const id = r[j.key]
    return typeof id === 'string' && id ? (names.get(id) ?? id) : ''
  }
  return rows
    .map((r, i) => ({ r: { ...r, [j.as]: label(r) } as T, i }))
    .sort((a, b) => String(a.r[j.as]).localeCompare(String(b.r[j.as])) || a.i - b.i)
    .map((x) => x.r)
}
