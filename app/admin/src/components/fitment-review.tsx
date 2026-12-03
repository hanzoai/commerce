'use client'

/**
 * Fitment review for one vehicle: every verdict recorded for it, the evidence
 * behind each and its revision history, and the two acts a reviewer has — record
 * a new verdict, add evidence. Both are commerce's own append-only routes; the
 * server decides whether a verdict stands and the screen shows its refusal in its
 * own words. A row changes only to the fitment the server answered with.
 */
import { useCallback, useEffect, useState } from 'react'
import { Button, Text, XStack, YStack } from '@hanzo/gui'
import {
  BackendStateCard,
  DataTable,
  FieldRow,
  FieldSelect,
  FieldText,
  Fieldset,
  SlideOver,
  StatusTag,
  classifyBackend,
  type Column,
} from '@hanzo/ui/product'

import { OutcomeLine } from '@/components/answer'
import { attempt, list, read } from '@/lib/commerce'
import {
  EVIDENCE_KINDS,
  VERDICTS,
  assessRequest,
  evidenceRequest,
  fitmentOutcome,
  newer,
  reviewOrder,
  reviewQuery,
  tally,
  toneOf,
  vehicleLabel,
  type Fitment,
  type Vehicle,
} from '@/lib/fitment'
import { joinNames, type Outcome } from '@/lib/fulfil'
import type { Ctx, Row } from '@/lib/resources'

type Named = Fitment & { productName?: string }

const when = (iso: string) => (iso ? new Date(iso).toLocaleString() : '—')

const Verdict = ({ v }: { v: string }) => <StatusTag status={v} tone={toneOf(v)} />

const Small = ({ children }: { children: React.ReactNode }) => (
  <Text fontSize="$2" color="$color11">
    {children}
  </Text>
)

/** The lineage the server holds, oldest first, exactly as recorded. */
function Lineage({ f }: { f: Fitment }) {
  const evidence = f.evidence ?? []
  const revisions = f.revisions ?? []
  return (
    <YStack gap="$3">
      <YStack gap="$2">
        <Text fontSize="$3" fontWeight="600">
          Evidence ({evidence.length})
        </Text>
        {evidence.length === 0 ? <Small>No evidence recorded.</Small> : null}
        {evidence.map((e) => (
          <YStack key={e.seq} gap="$1" borderLeftWidth={2} borderColor="$borderColor" pl="$2">
            <XStack gap="$2" flexWrap="wrap" items="center">
              <Text fontSize="$3" fontWeight="500">
                {e.seq}. {e.kind}
              </Text>
              <Small>
                {e.recordedBy} · {when(e.recordedAt)}
              </Small>
            </XStack>
            <Text fontSize="$3" color="$color12" style={{ wordBreak: 'break-all' }}>
              {e.source}
            </Text>
            {e.note ? <Small>{e.note}</Small> : null}
          </YStack>
        ))}
      </YStack>
      <YStack gap="$2">
        <Text fontSize="$3" fontWeight="600">
          History ({revisions.length})
        </Text>
        {revisions.map((r) => (
          <YStack key={r.seq} gap="$1" borderLeftWidth={2} borderColor="$borderColor" pl="$2">
            <XStack gap="$2" flexWrap="wrap" items="center">
              <Text fontSize="$3">{r.seq}.</Text>
              <Verdict v={r.verdict} />
              {r.conditions ? <Text fontSize="$3">{r.conditions}</Text> : null}
              <Small>
                {r.recordedBy} · {when(r.recordedAt)}
              </Small>
            </XStack>
            {r.note ? <Small>{r.note}</Small> : null}
          </YStack>
        ))}
      </YStack>
    </YStack>
  )
}

/** One write: runs the built request, shows what the server said, and hands back the fitment it answered with. */
function useWrite(org: string | null, f: Fitment, onAnswer: (next: Fitment) => void) {
  const [busy, setBusy] = useState(false)
  const [outcome, setOutcome] = useState<Outcome | null>(null)
  /** Resolves true when the server recorded it, so the form can clear and a second press records nothing twice. */
  const run = async (action: 'assess' | 'evidence', built: Parameters<typeof attempt>[0]): Promise<boolean> => {
    setBusy(true)
    let answered: Fitment | null = null
    const o = await attempt(built, org, (answer) => {
      answered = answer as Fitment | null
      return fitmentOutcome(action, f, answered)
    })
    setOutcome(o)
    setBusy(false)
    if (answered) onAnswer(answered)
    return o.state === 'done'
  }
  return { busy, outcome, run }
}

function Assess({ f, org, onAnswer }: { f: Fitment; org: string | null; onAnswer: (next: Fitment) => void }) {
  const [verdict, setVerdict] = useState('')
  const [conditions, setConditions] = useState('')
  const [note, setNote] = useState('')
  const w = useWrite(org, f, onAnswer)
  return (
    <Fieldset title="Record a new verdict" description="Adds a revision. The verdicts before it stay in the history.">
      <FieldRow label="Verdict">
        <FieldSelect value={verdict} options={[...VERDICTS]} onChange={setVerdict} placeholder="Choose a verdict" disabled={w.busy} />
      </FieldRow>
      {verdict === 'conditional' ? (
        <FieldRow label="Fits only when">
          <FieldText value={conditions} onChange={setConditions} placeholder="e.g. M Sport bumper, pre-LCI" disabled={w.busy} />
        </FieldRow>
      ) : null}
      <FieldRow label="Note">
        <FieldText value={note} onChange={setNote} placeholder="Why this verdict (optional)" disabled={w.busy} />
      </FieldRow>
      <XStack gap="$2" items="center" flexWrap="wrap">
        <Button
          size="$3"
          disabled={w.busy}
          onPress={async () => {
            if (await w.run('assess', assessRequest(f.id, verdict, conditions, note))) {
              setVerdict('')
              setConditions('')
              setNote('')
            }
          }}
        >
          Record verdict
        </Button>
        {w.outcome ? <OutcomeLine o={w.outcome} /> : null}
      </XStack>
    </Fieldset>
  )
}

function AddEvidence({ f, org, onAnswer }: { f: Fitment; org: string | null; onAnswer: (next: Fitment) => void }) {
  const [kind, setKind] = useState('')
  const [source, setSource] = useState('')
  const [note, setNote] = useState('')
  const w = useWrite(org, f, onAnswer)
  return (
    <Fieldset title="Add evidence" description="Appends an item. Recorded evidence is never edited or removed.">
      <FieldRow label="Kind">
        <FieldSelect value={kind} options={[...EVIDENCE_KINDS]} onChange={setKind} placeholder="Choose a kind of evidence" disabled={w.busy} />
      </FieldRow>
      <FieldRow label="Source">
        <FieldText value={source} onChange={setSource} placeholder="Document link, photo, order or part number" disabled={w.busy} />
      </FieldRow>
      <FieldRow label="Note">
        <FieldText value={note} onChange={setNote} placeholder="What it shows (optional)" disabled={w.busy} />
      </FieldRow>
      <XStack gap="$2" items="center" flexWrap="wrap">
        <Button
          size="$3"
          disabled={w.busy}
          onPress={async () => {
            if (await w.run('evidence', evidenceRequest(f.id, kind, source, note))) {
              setKind('')
              setSource('')
              setNote('')
            }
          }}
        >
          Add evidence
        </Button>
        {w.outcome ? <OutcomeLine o={w.outcome} /> : null}
      </XStack>
    </Fieldset>
  )
}

type Loaded = { state: 'loading' } | { state: 'error'; error: unknown } | { state: 'ok'; rows: Named[] }

/** Every verdict for one vehicle, unsettled first, with the selected row's lineage and acts beneath it. */
export function FitmentReview({ vehicle, org }: { vehicle: Vehicle; org: string | null }) {
  const [loaded, setLoaded] = useState<Loaded>({ state: 'loading' })
  const [open, setOpen] = useState<string | null>(null)
  const [rev, setRev] = useState(0)

  const load = useCallback(async () => {
    setLoaded({ state: 'loading' })
    try {
      const rows = await read<Fitment[]>('fitment', reviewQuery(vehicle.id), org)
      // Product names are a second read; if it fails each row keeps its product id.
      const products = await list<Row>('product', org, 200).then((p) => p.rows, () => null)
      const named = joinNames(rows as Named[], products, { kind: 'product', key: 'productId', field: 'name', as: 'productName' })
      setLoaded({ state: 'ok', rows: reviewOrder(named) })
    } catch (error) {
      setLoaded({ state: 'error', error })
    }
  }, [vehicle.id, org])

  useEffect(() => {
    void load()
  }, [load, rev])

  if (loaded.state === 'error') {
    return <BackendStateCard state={classifyBackend(loaded.error)} onRetry={() => setRev((n) => n + 1)} hint={`GET /v1/commerce/fitment${reviewQuery(vehicle.id)}`} />
  }

  const rows = loaded.state === 'ok' ? loaded.rows : []
  const replace = (next: Fitment) => setLoaded((l) => (l.state === 'ok' ? { state: 'ok', rows: l.rows.map((r) => newer(r, next)) } : l))
  const toggle = (id: string) => setOpen((o) => (o === id ? null : id))

  const columns: Column<Named>[] = [
    // Three columns, so a phone-width pane shows the whole row and the lineage under it without sideways scrolling.
    {
      key: 'productName',
      header: 'Product',
      render: (r) => (
        <YStack>
          <Text fontSize="$3" fontWeight="600">
            {r.productName || r.productId}
          </Text>
          <Small>
            {r.variantId ? `Variant ${r.variantId}` : 'All variants'} · {(r.evidence ?? []).length} evidence
          </Small>
        </YStack>
      ),
    },
    { key: 'verdict', header: 'Verdict', width: 116, render: (r) => <Verdict v={r.verdict} /> },
    {
      // The one way to open a row: a real button, so a keyboard reaches the lineage and the two acts.
      key: '_open',
      header: '',
      width: 76,
      render: (r) => (
        <Button size="$2" onPress={() => toggle(r.id)} aria-expanded={r.id === open} aria-label={`${r.id === open ? 'Close' : 'Open'} ${r.productName || r.productId}`}>
          {r.id === open ? 'Close' : 'Open'}
        </Button>
      ),
    },
  ]

  return (
    <YStack gap="$3">
      {loaded.state === 'ok' ? (
        <XStack gap="$3" flexWrap="wrap" items="center" aria-label="Verdicts for this vehicle">
          {tally(rows).map(([v, n]) => (
            <XStack key={v} gap="$1.5" items="center">
              <Verdict v={v} />
              <Text fontSize="$3">
                {n}
              </Text>
            </XStack>
          ))}
        </XStack>
      ) : null}
      <DataTable<Named>
        columns={columns}
        rows={rows}
        loading={loaded.state === 'loading'}
        empty="No verdicts recorded for this vehicle. Every part is unknown for it until one is."
        rowKey={(r) => r.id}
        isRowExpanded={(r) => r.id === open}
        renderExpanded={(r) => (
          <YStack gap="$3" p="$3">
            {r.conditions ? <Text fontSize="$3">Fits only when: {r.conditions}</Text> : null}
            <Lineage f={r} />
            <Assess key={`a:${r.id}`} f={r} org={org} onAnswer={replace} />
            <AddEvidence key={`e:${r.id}`} f={r} org={org} onAnswer={replace} />
          </YStack>
        )}
      />
    </YStack>
  )
}

/** The vehicles list's action: open that vehicle's review. Fitment writes change no vehicle, so the list is not reloaded. */
export function FitmentCell({ row, ctx }: { row: Row; ctx: Ctx }) {
  const [open, setOpen] = useState(false)
  const vehicle = row as unknown as Vehicle
  const label = vehicleLabel(vehicle)
  return (
    <>
      <Button size="$2" onPress={() => setOpen(true)} aria-label={`Review fitment for ${label}`}>
        Review
      </Button>
      <SlideOver open={open} onClose={() => setOpen(false)} size={760} title={`Fitment · ${label}`}>
        {open ? <FitmentReview vehicle={vehicle} org={ctx.org} /> : null}
      </SlideOver>
    </>
  )
}
