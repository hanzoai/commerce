/** Wraps an async action for a button. */
export function singleFlight<A extends unknown[], R>(
  fn: (...args: A) => Promise<R>
): (...args: A) => Promise<R | undefined> {
  return (...args) => fn(...args)
}
