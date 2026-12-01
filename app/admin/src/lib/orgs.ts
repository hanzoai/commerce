/**
 * Which orgs the switcher lists, and which one is selected.
 *
 * The identity (the token's `orgs` claim) and IAM's own directory are the only
 * sources. The admin used to add a list of platform orgs for anyone it thought
 * was an admin, add any org a person typed, and fall back to `hanzo` when it had
 * none — each a UI-side shortcut the API would then have to refuse. Who may act
 * in which org is the API's decision (`cloud.Acts`); this only lists what it
 * already told us.
 */
export type OrgRef = { owner?: string; name: string; displayName?: string }

export function mergeOrgs<T extends OrgRef>(...sources: T[][]): T[] {
  const byName = new Map<string, T>()
  for (const org of sources.flat()) {
    if (!org.name) continue
    const have = byName.get(org.name)
    // A real display name beats one that only repeats the slug, whichever source has it.
    const named = have?.displayName && have.displayName !== have.name ? have.displayName : org.displayName
    byName.set(org.name, have ? { ...have, ...org, displayName: named } : org)
  }
  return Array.from(byName.values())
}

/**
 * A selection counts only if the caller can see that org. Otherwise the identity's
 * own current org, otherwise the sole org there is, otherwise NONE — the admin then
 * asks the person to choose one rather than guessing.
 */
export function pickOrg(selected: string | null, orgs: OrgRef[], identityOrg: string | null): string | null {
  const has = (n: string | null): n is string => !!n && orgs.some((o) => o.name === n)
  if (has(selected)) return selected
  if (has(identityOrg)) return identityOrg
  return orgs.length === 1 ? orgs[0].name : null
}
