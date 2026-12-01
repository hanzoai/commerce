/**
 * Wraps an async action for a button so a double click, or a click while the
 * first is still on the wire, runs it once. The lock is released when the
 * action settles, failure included, so the person can retry. A component
 * rebuilds its handler every render, so it passes a lock that lives in a ref.
 */
export function singleFlight<A extends unknown[], R>(
  fn: (...args: A) => Promise<R>,
  lock: { busy: boolean } = { busy: false }
): (...args: A) => Promise<R | undefined> {
  return async (...args) => {
    if (lock.busy) return undefined
    lock.busy = true
    try {
      return await fn(...args)
    } finally {
      lock.busy = false
    }
  }
}
