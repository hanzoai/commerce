'use client'

/**
 * Multi-org context for Hanzo Commerce Admin.
 *
 * The orgs offered are the caller's own: the token's `orgs` claim (what
 * `@hanzo/iam/react`'s `useOrganizations()` derives) merged with IAM's directory
 * (`GET /v1/iam/organizations`, which IAM scopes to the caller). Nothing is added
 * for "admins" and no org is chosen by default — see `lib/orgs.ts`. With no org
 * the admin says so; it does not pick one. `?org=<slug>` and localStorage restore
 * a previous choice, kept only while it is still one of the caller's orgs.
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useIam, useOrganizations, type OrgState } from '@hanzo/iam/react'
import type { Organization } from '@hanzo/iam'

import { listIamOrganizations, setAccessToken } from '@/lib/commerce'
import { mergeOrgs, pickOrg } from '@/lib/orgs'

const STORAGE_KEY = 'hanzo_commerce_active_org'

const ActiveOrgContext = createContext<OrgState | null>(null)

function orgFromQuery(): string | null {
  if (typeof window === 'undefined') return null
  const q = new URLSearchParams(window.location.search).get('org')?.trim()
  return q || null
}

function readStoredOrg(): string | null {
  if (typeof window === 'undefined') return null
  try {
    return window.localStorage.getItem(STORAGE_KEY) || null
  } catch {
    return null
  }
}

export function ActiveOrgProvider({ children }: { children: ReactNode }) {
  const iam = useIam()
  const base = useOrganizations()
  const [directory, setDirectory] = useState<Organization[]>([])
  const [selectedOrgId, setSelectedOrgId] = useState<string | null>(() => orgFromQuery() || readStoredOrg())

  // Keep the commerce HTTP client's bearer synchronized before any org fetch runs.
  useEffect(() => {
    setAccessToken(iam.accessToken)
  }, [iam.accessToken])

  useEffect(() => {
    if (!iam.isAuthenticated || !iam.accessToken) {
      setDirectory([])
      return
    }
    setAccessToken(iam.accessToken)
    let cancelled = false
    void listIamOrganizations()
      .then((rows) => {
        if (!cancelled) setDirectory(rows)
      })
      .catch(() => {
        /* non-admins or unavailable directory gracefully fall back to JWT orgs */
      })
    return () => {
      cancelled = true
    }
  }, [iam.isAuthenticated, iam.accessToken])

  const organizations = useMemo<Organization[]>(() => mergeOrgs(base.organizations, directory), [base.organizations, directory])

  const currentOrgId = useMemo<string | null>(
    () => pickOrg(selectedOrgId, organizations, base.currentOrgId),
    [selectedOrgId, organizations, base.currentOrgId],
  )

  const currentOrg = useMemo<Organization | null>(
    () => (currentOrgId ? (organizations.find((o) => o.name === currentOrgId) ?? null) : null),
    [currentOrgId, organizations],
  )

  const switchOrg = useCallback(
    (orgId: string) => {
      const clean = orgId.trim()
      if (!clean) return
      setSelectedOrgId(clean)
      try {
        window.localStorage.setItem(STORAGE_KEY, clean)
      } catch {
        /* ignore storage restrictions */
      }
      if (base.organizations.some((o) => o.name === clean)) {
        base.switchOrg(clean)
      }
      if (typeof window !== 'undefined') {
        const url = new URL(window.location.href)
        url.searchParams.set('org', clean)
        window.history.replaceState(null, '', url.toString())
      }
    },
    [base],
  )

  const findOrgs = useCallback(
    async (query: string): Promise<Organization[]> => {
      const q = query.trim().toLowerCase()
      return !q
        ? organizations
        : organizations.filter((o) => o.name.toLowerCase().includes(q) || (o.displayName ?? '').toLowerCase().includes(q))
    },
    [organizations],
  )

  const value = useMemo<OrgState>(
    () => ({
      ...base,
      organizations,
      currentOrgId,
      currentOrg,
      currentRole: currentOrgId ? (base.roles[currentOrgId] ?? null) : null,
      switchOrg,
      findOrgs: directory.length > 0 ? findOrgs : base.findOrgs,
    }),
    [base, organizations, currentOrgId, currentOrg, switchOrg, directory.length, findOrgs],
  )

  return <ActiveOrgContext.Provider value={value}>{children}</ActiveOrgContext.Provider>
}

export function useActiveOrg(): OrgState {
  const ctx = useContext(ActiveOrgContext)
  const fallback = useOrganizations()
  return ctx ?? fallback
}
