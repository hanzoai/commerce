/**
 * Today, from orders the API served.
 *
 * Nothing is estimated: an org with no orders is `empty`; a page shorter than the
 * org's total cannot say how many were today, so it says that (`partial`) instead of
 * a number that is wrong whenever the day's orders fall outside the page.
 */
export type Today =
  | { kind: 'empty' }
  | { kind: 'partial'; shown: number; total: number }
  | { kind: 'counted'; orders: number }

const day = (d: Date, tz?: string) => d.toLocaleDateString('en-CA', tz ? { timeZone: tz } : undefined)

export function today(rows: { createdAt?: unknown }[], total: number, now: Date, tz?: string): Today {
  if (total === 0 && rows.length === 0) return { kind: 'empty' }
  if (total > rows.length) return { kind: 'partial', shown: rows.length, total }
  const today = day(now, tz)
  const orders = rows.filter((r) => {
    const at = typeof r.createdAt === 'string' ? new Date(r.createdAt) : null
    return at !== null && !Number.isNaN(at.getTime()) && day(at, tz) === today
  }).length
  return { kind: 'counted', orders }
}
