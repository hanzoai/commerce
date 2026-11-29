'use client'

import { useCallback, useMemo, useState } from 'react'
import { CommerceResource } from '@hanzo/ui/product'

import { endpointPath, list } from '@/lib/commerce'
import { actionColumn } from '@/components/row-actions'
import { toColumn } from '@/lib/columns'
import { joinNames } from '@/lib/fulfil'
import { useActiveOrg } from '@/lib/org'
import { resourceBySlug, type Row } from '@/lib/resources'

/** Binds one catalog row to the shared list surface for the active organization. */
export function ResourceList({ slug }: { slug: string }) {
  const { currentOrgId } = useActiveOrg()
  const spec = resourceBySlug(slug)
  const kind = spec?.kind ?? ''
  // Bumped when a row action changed something, so the list is read again from the server.
  const [rev, setRev] = useState(0)
  const join = spec?.join
  const load = useCallback(async () => {
    const page = await list<Row>(kind, currentOrgId)
    if (!join) return page
    // A name join is a second read; if it fails the rows keep their ids rather than the page failing.
    const others = await list<Row>(join.kind, currentOrgId, 200).then((p) => p.rows, () => null)
    return { ...page, rows: joinNames(page.rows, others, join) }
  }, [kind, currentOrgId, join])
  const act = spec?.act
  const columns = useMemo(() => {
    const cols = (spec?.columns ?? []).map(toColumn)
    // Second column, not last: a narrow table clips its right edge, and an action nobody can reach is no action.
    return act ? [cols[0], actionColumn(act, { org: currentOrgId, onChanged: () => setRev((n) => n + 1) }), ...cols.slice(1)] : cols
  }, [spec, act, currentOrgId])
  if (!spec) return null

  return (
    <CommerceResource<Row>
      key={`${spec.slug}:${currentOrgId ?? ''}:${rev}`}
      title={spec.label}
      subtitle={`${spec.subtitle} (org: ${currentOrgId ?? 'default'})`}
      load={load}
      columns={columns}
      rowKey={(r) => String(r.id ?? r.transactionId ?? r.code ?? r.slug ?? JSON.stringify(r))}
      empty={spec.empty}
      hint={`endpoint · GET ${endpointPath(spec.kind)} (X-Org-Id: ${currentOrgId ?? 'default'})`}
    />
  )
}
