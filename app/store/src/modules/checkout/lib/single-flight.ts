/**
 * Wraps an async action for a button so a double click, or a click while the
 * first is still on the wire, runs it once. The lock is released when the
 * action settles, failure included, so the person can retry.
 */
export function singleFlight<A extends unknown[], R>(
  fn: (...args: A) => Promise<R>,
  _lock: { busy: boolean } = { busy: false }
): (...args: A) => Promise<R | undefined> {
  let inFlight = false
  return async (...args) => {
    if (inFlight) return undefined
    inFlight = true
    try {
      return await fn(...args)
    } finally {
      inFlight = false
    }
  }
}
