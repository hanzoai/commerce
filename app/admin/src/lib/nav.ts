/**
 * Role-aware navigation.
 *
 * The role is the one the identity already carries (`OrgState.currentRole`, from
 * the token's `orgs` claim). It only narrows the MENU: the merchant routes admit an
 * org admin (hanzoai/commerce#92), so offering a plain member the money and catalog
 * surfaces is offering 403s. A role the token does not carry hides nothing — the API
 * answers, and the screen says what it said. Access is never granted here.
 */
export type Surface = { slug: string; label: string; kind: string | null }

/** Surfaces every signed-in member of the org may open. */
const MEMBER_SLUGS = new Set(['overview', 'settings'])

/** `null` (no role in the token) is not a "no". */
export function canAdminister(role: string | null): boolean {
  return role === null || role === 'admin' || role === 'owner'
}

export function surfacesFor<T extends Surface>(all: T[], role: string | null): T[] {
  return canAdminister(role) ? all : all.filter((s) => MEMBER_SLUGS.has(s.slug))
}

/**
 * Fitment is a surface only where the store holds vehicles. `vehicles` is their
 * number: undefined while it is being asked, null where it could not be, which
 * is not "none".
 */
export function withFitment<T extends Surface>(all: T[], vehicles: number | null | undefined): T[] {
  return vehicles === null || (vehicles ?? 0) > 0 ? all : all.filter((s) => s.slug !== 'vehicles')
}
