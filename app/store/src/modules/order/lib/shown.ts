/** An order's own value, or a dash where the order has none: never a blank line. */
export function shown(...parts: (string | null | undefined)[]): string {
  return parts.map((p) => p?.trim()).filter(Boolean).join(" ") || "-"
}

/** A test order is a rehearsal the store marked: it is shown as one. */
export const isTestOrder = (order: unknown): boolean =>
  (order as { test?: boolean }).test === true
