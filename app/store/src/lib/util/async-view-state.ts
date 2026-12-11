export type AsyncViewKind = "loading" | "error" | "ready" | "empty"

/**
 * Resolves a StoreDataState into an unambiguous render branch.
 *
 * Guarantees that an error or a settled-but-empty load NEVER stays in
 * "loading" (preventing infinite loading spinners when an API returns 401/503
 * or times out).
 */
export function resolveAsyncViewState<T>(state: {
  data: T | undefined
  loading: boolean
  error: Error | null
}): AsyncViewKind {
  if (state.error) return "error"
  if (state.loading && state.data === undefined) return "loading"
  if (state.data === undefined || state.data === null) return "empty"
  return "ready"
}
