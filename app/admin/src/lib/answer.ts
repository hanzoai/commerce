/**
 * Every answer the commerce API gives the admin, mapped to the ONE screen it shows.
 *
 * Pure (no React, no fetch) so the mapping is tested without a browser. The
 * answers are the real ones:
 *
 *   401                        the session lapsed
 *   403 org_required           no org resolved for the request (hanzoai/commerce#95)
 *   403 (other)                signed in, but not an admin of the selected org (#92)
 *   409 currency_required      the org has no currency to provision a store in (#94)
 *   503                        the store could not be read or provisioned (#94)
 *   402 / access refused       the org holds no entitlement (#95)
 *   store_required             main's access answer for an org with no store yet
 *   404                        this deployment does not mount the route
 *
 * Nothing here substitutes a store, an org or a plan: an answer that is not one of
 * these is `error` with its status, never an empty success.
 */

export type Answer =
  | { kind: 'signin' }
  | { kind: 'org_required' }
  | { kind: 'forbidden' }
  | { kind: 'currency_required' }
  | { kind: 'unavailable' }
  | { kind: 'subscription_required' }
  | { kind: 'no_store' }
  | { kind: 'not_mounted' }
  | { kind: 'error'; status: number }

/** The words an API body uses for its reason: `{"code"|"error"|"status": "..."}`. */
function reasons(body: string): string[] {
  try {
    const j: unknown = JSON.parse(body)
    if (j && typeof j === 'object') {
      return ['code', 'error', 'status'].map((k) => (j as Record<string, unknown>)[k]).filter((v): v is string => typeof v === 'string')
    }
  } catch {
    /* not JSON: no reason to read */
  }
  return []
}

export function answerFor(status: number, body: string): Answer {
  const why = reasons(body)
  switch (status) {
    case 401:
      return { kind: 'signin' }
    case 403:
      return why.includes('org_required') ? { kind: 'org_required' } : { kind: 'forbidden' }
    case 409:
      return why.includes('currency_required') ? { kind: 'currency_required' } : { kind: 'error', status }
    case 503:
      return { kind: 'unavailable' }
    case 402:
      return why.includes('store_required') ? { kind: 'no_store' } : { kind: 'subscription_required' }
    case 404:
      return { kind: 'not_mounted' }
    default:
      return { kind: 'error', status }
  }
}

/** A thrown `CommerceError` (status + the body as its message), or any other failure. */
export function answerOf(e: unknown): Answer {
  const status = typeof (e as { status?: unknown })?.status === 'number' ? (e as { status: number }).status : 0
  return answerFor(status, e instanceof Error ? e.message : '')
}

/**
 * `GET /store/access` answers 200 `{allowed, status}`. Allowed is nothing to show;
 * a refusal names its reason, and a reason this build does not know is still a
 * refusal (the server's rule is not ours to second-guess).
 */
export function answerForAccess(a: { allowed: boolean; status: string }): Answer | null {
  if (a.allowed) return null
  if (a.status === 'org_required') return { kind: 'org_required' }
  if (a.status === 'unavailable') return { kind: 'unavailable' }
  if (a.status === 'store_required') return { kind: 'no_store' }
  return { kind: 'subscription_required' }
}
