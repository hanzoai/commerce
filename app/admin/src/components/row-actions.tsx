'use client'

/**
 * The action column for lists whose rows can be acted on — inventory adjust and
 * fulfilment ship/cancel. A cell opens a `DialogTemplate`, sends the one request
 * `~/lib/fulfil` builds, and shows what the SERVER answered. Nothing is marked
 * shipped, canceled or restocked from the click: the list reloads from the server
 * when the dialog closes, and the dialog says only what the answer carries.
 */
import { useState } from 'react'
import { Button, Dialog, Text, XStack, YStack } from '@hanzo/gui'
import { DialogTemplate, FieldRow, FieldText, type Column } from '@hanzo/ui/product'

import { act, CommerceError } from '@/lib/commerce'
import {
  adjustOutcome,
  adjustRequest,
  available,
  cancelRequest,
  fulfilActions,
  fulfilOutcome,
  refusal,
  serverMessage,
  shipRequest,
  type Built,
  type FulfilmentRow,
  type Level,
  type Outcome,
} from '@/lib/fulfil'
import type { RowAction, Row } from '@/lib/resources'

type Ctx = { org: string | null; onChanged: () => void }

/** Send one built request and say what happened. A call that fails is the server's refusal, in its words. */
async function send(built: Built, org: string | null, say: (answer: unknown) => Outcome): Promise<Outcome> {
  if (!built.ok) return { state: 'refused', message: built.message }
  try {
    return say(await act<unknown>(built.request, org))
  } catch (e) {
    if (e instanceof CommerceError) return refusal(e.status, serverMessage(e.message, e.status))
    return { state: 'refused', message: e instanceof Error ? e.message : 'The request did not reach the server.' }
  }
}

const Outcome = ({ o }: { o: Outcome }) => (
  <Text fontSize="$3" color={o.state === 'done' ? '$green10' : '$red10'} role="status">
    {o.message}
  </Text>
)

/** A dialog that runs one request and then shows its outcome. Closing after a call reloads the list. */
function ActionDialog({
  trigger,
  label,
  title,
  description,
  confirmLabel,
  tone,
  build,
  say,
  ctx,
  children,
}: {
  trigger: string
  /** The trigger's accessible name: which row it acts on. */
  label: string
  title: string
  description: string
  confirmLabel: string
  tone?: 'default' | 'danger'
  build: () => Built
  say: (answer: unknown) => Outcome
  ctx: Ctx
  children?: React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const [outcome, setOutcome] = useState<Outcome | null>(null)
  const settled = outcome !== null && outcome.state !== 'refused'
  const change = (v: boolean) => {
    setOpen(v)
    if (!v) {
      if (outcome) ctx.onChanged()
      setOutcome(null)
    }
  }
  const run = async () => {
    setBusy(true)
    setOutcome(await send(build(), ctx.org, say))
    setBusy(false)
  }
  return (
    <Dialog open={open} onOpenChange={change}>
      <Button size="$2" onPress={() => setOpen(true)} aria-label={label}>
        {trigger}
      </Button>
      <DialogTemplate title={title} description={description} busy={busy} confirm={settled ? undefined : { label: confirmLabel, tone, onPress: run }} cancelLabel={settled ? 'Close' : 'Cancel'}>
        {settled ? null : children}
        {outcome ? <Outcome o={outcome} /> : null}
      </DialogTemplate>
    </Dialog>
  )
}

function AdjustCell({ row, ctx }: { row: Row; ctx: Ctx }) {
  const level = row as Level
  const [stocked, setStocked] = useState('')
  const [reserved, setReserved] = useState('')
  const [incoming, setIncoming] = useState('')
  const num = (v: string) => (v.trim() === '' ? undefined : Number(v))
  const a = available(level)
  return (
    <ActionDialog
      ctx={ctx}
      trigger="Adjust"
      label={`Adjust stock of ${String(row.inventoryItemId ?? row.id)} at ${String(row.locationName || row.locationId || 'its location')}`}
      title="Adjust stock"
      description={`Currently ${level.stockedQuantity ?? '?'} in stock, ${level.reservedQuantity ?? '?'} reserved${a === null ? '' : `, ${a} available`}. Enter a change: positive adds, negative removes.`}
      confirmLabel="Apply"
      build={() => adjustRequest(String(row.id ?? ''), { stocked: num(stocked), reserved: num(reserved), incoming: num(incoming) })}
      say={(answer) => adjustOutcome(answer as Level | null)}
    >
      <YStack gap="$2">
        <FieldRow label="Change in stock">
          <FieldText value={stocked} onChange={setStocked} placeholder="e.g. 5 or -2" />
        </FieldRow>
        <FieldRow label="Change in reserved">
          <FieldText value={reserved} onChange={setReserved} placeholder="0" />
        </FieldRow>
        <FieldRow label="Change in incoming">
          <FieldText value={incoming} onChange={setIncoming} placeholder="0" />
        </FieldRow>
        <Text fontSize="$2" color="$color10">
          The server refuses a change that would leave available stock below zero.
        </Text>
      </YStack>
    </ActionDialog>
  )
}

function FulfilCell({ row, ctx }: { row: Row; ctx: Ctx }) {
  const f = row as FulfilmentRow
  const id = String(row.id ?? '')
  const [tracking, setTracking] = useState('')
  const can = fulfilActions(f)
  if (!can.ship && !can.cancel) return null
  return (
    <XStack gap="$2" flexWrap="wrap">
      {can.ship ? (
        <ActionDialog
          ctx={ctx}
          trigger="Ship"
          label={`Ship order ${f.orderId ?? id}`}
          title="Ship fulfilment"
          description={`Records this fulfilment for order ${f.orderId ?? id} as shipped, now. It does not book a carrier or look up tracking.`}
          confirmLabel="Mark shipped"
          build={() => shipRequest(id, tracking)}
          say={(answer) => fulfilOutcome('ship', answer as FulfilmentRow | null)}
        >
          <FieldRow label="Tracking number">
            <FieldText value={tracking} onChange={setTracking} placeholder="Optional" />
          </FieldRow>
        </ActionDialog>
      ) : null}
      {can.cancel ? (
        <ActionDialog
          ctx={ctx}
          trigger="Cancel"
          label={`Cancel fulfilment of order ${f.orderId ?? id}`}
          title="Cancel fulfilment"
          description={`Cancels this fulfilment for order ${f.orderId ?? id}. The order itself is not changed.`}
          confirmLabel="Cancel fulfilment"
          tone="danger"
          build={() => cancelRequest(id)}
          say={(answer) => fulfilOutcome('cancel', answer as FulfilmentRow | null)}
        />
      ) : null}
    </XStack>
  )
}

/** The trailing column for a resource's `act`. */
export function actionColumn(kind: RowAction, ctx: Ctx): Column<Row> {
  return {
    key: '_actions',
    header: '',
    width: kind === 'fulfil' ? 150 : 90,
    render: (row) => (kind === 'adjust' ? <AdjustCell row={row} ctx={ctx} /> : <FulfilCell row={row} ctx={ctx} />),
  }
}
