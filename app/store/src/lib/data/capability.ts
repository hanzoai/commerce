/**
 * Whether a shop has declared a feature: it holds the data the feature is made
 * of. A read that fails offers nothing and is made again next time.
 */
export function capability(read: () => Promise<{ ok: boolean; vehicles?: unknown[] }>) {
  let answer: Promise<boolean> | undefined
  return () =>
    (answer ??= read().then((r) => {
      if (!r.ok) answer = undefined
      return r.ok && !!r.vehicles?.length
    }))
}
