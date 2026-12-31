/**
 * Whether a shop has declared a feature, which it does by holding the data the
 * feature is made of. Three answers: it has, it has not, or it could not be
 * asked. The last is never taken for "has not", and is asked again.
 */
export type Capability = "yes" | "no" | "unknown"

export function capability(read: () => Promise<{ ok: boolean; vehicles?: unknown[] }>) {
  let answer: Promise<Capability> | undefined
  return () =>
    (answer ??= read().then((r) => {
      if (!r.ok) {
        answer = undefined
        return "unknown"
      }
      return r.vehicles?.length ? "yes" : "no"
    }))
}
