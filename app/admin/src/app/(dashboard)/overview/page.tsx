'use client'

/**
 * Overview — real counts and wallet balance for the active organization.
 *
 * Reads live Hanzo Commerce & Billing endpoints scoped by `X-Org-Id`. Each tile
 * settles independently so one empty or unavailable resource never hides the
 * rest of the organization's numbers, and clicking any tile opens that surface.
 * The store is read the same way: a store that could not be read is shown as
 * that (its own state card), never folded into "this org has no store".
 */
import { useCallback, useEffect, useState } from 'react'
import { useRouter } from 'next/navigation'
import { Button, XStack, YStack } from '@hanzo/gui'
import {
  CreditCard,
  FileText,
  Package,
  RefreshCw,
  Repeat,
  ShoppingBag,
  ShoppingCart,
  Store as StoreIcon,
  Wallet,
} from '@hanzogui/lucide-icons-2'
import { MetricCard, PageHeader } from '@hanzo/ui/product'

import { AnswerCard } from '@/components/answer'
import { answerOf, type Answer } from '@/lib/answer'
import { today, type Today } from '@/lib/today'
import { currentStore, list, orgBalance, type OrgBalance, type Store } from '@/lib/commerce'
import { useActiveOrg } from '@/lib/org'

const TILES = [
  { slug: 'payments', kind: '/v1/billing/transactions', label: 'Payments', icon: CreditCard },
  { slug: 'ledger', kind: '/v1/billing/ledger', label: 'Ledger (90d)', icon: Wallet },
  { slug: 'subscriptions', kind: '/v1/billing/subscriptions', label: 'Subscriptions', icon: Repeat },
  { slug: 'orders', kind: 'order', label: 'Orders', icon: ShoppingBag },
  { slug: 'invoices', kind: '/v1/billing/invoices', label: 'Invoices', icon: FileText },
  { slug: 'carts', kind: 'cart', label: 'Carts', icon: ShoppingCart },
  { slug: 'products', kind: 'product', label: 'Products', icon: Package },
  { slug: 'stores', kind: 'store', label: 'Stores', icon: StoreIcon },
] as const

type Failure = { answer: Answer; message: string }
const failure = (e: unknown): Failure => ({ answer: answerOf(e), message: e instanceof Error ? e.message : '' })

type State =
  | { phase: 'loading' }
  | { phase: 'error'; error: Failure }
  | {
      phase: 'ready'
      counts: (number | null)[]
      store: Store | null
      /** Why the store is not shown: its own answer, never folded into "no store". */
      storeError: Failure | null
      balance: OrgBalance | null
      today: Today | Failure
    }

function formatMoney(cents: number, currency = 'usd'): string {
  try {
    return new Intl.NumberFormat(undefined, { style: 'currency', currency: currency.toUpperCase() }).format(cents / 100)
  } catch {
    return `$${(cents / 100).toFixed(2)}`
  }
}

export default function OverviewPage() {
  const { currentOrgId, currentOrg } = useActiveOrg()
  const router = useRouter()
  const [state, setState] = useState<State>({ phase: 'loading' })

  const reload = useCallback(() => {
    setState({ phase: 'loading' })
    Promise.all([
      Promise.allSettled(TILES.map((t) => list(t.kind, currentOrgId).then((r) => r.count))),
      currentStore(currentOrgId).then(
        (store) => ({ store, storeError: null as Failure | null }),
        (e: unknown) => ({ store: null as Store | null, storeError: failure(e) as Failure | null }),
      ),
      orgBalance(currentOrgId).catch(() => null),
      list<{ createdAt?: unknown }>('order', currentOrgId, 200).then(
        (r): Today | Failure => today(r.rows, r.count, new Date()),
        failure,
      ),
    ])
      .then(([settled, { store, storeError }, balance, todayView]) => {
        const allFailed = settled.every((s) => s.status === 'rejected')
        if (allFailed && settled[0]?.status === 'rejected') {
          setState({ phase: 'error', error: failure(settled[0].reason) })
          return
        }
        const counts = settled.map((s) => (s.status === 'fulfilled' ? s.value : null))
        setState({ phase: 'ready', counts, store, storeError, balance, today: todayView })
      })
      .catch((e) => setState({ phase: 'error', error: failure(e) }))
  }, [currentOrgId])

  useEffect(() => reload(), [reload])

  const orgLabel = currentOrg?.displayName || currentOrgId || 'Organization'
  const title = state.phase === 'ready' && state.store ? state.store.name : `${orgLabel} · Commerce`

  return (
    <>
      <PageHeader
        title={title}
        subtitle={state.phase === 'ready' ? `Live Hanzo Commerce & Billing data for org "${currentOrgId}".` : undefined}
        actions={
          <Button size="$2" icon={<RefreshCw size={15} />} onPress={reload}>
            Refresh
          </Button>
        }
      />
      {state.phase === 'error' ? (
        <AnswerCard
          answer={state.error.answer}
          message={state.error.message}
          onRetry={reload}
          hint="endpoint · GET /v1/billing/transactions (Hanzo Commerce)"
        />
      ) : (
        <YStack gap="$3">
          {state.phase === 'ready' && state.storeError ? (
            <AnswerCard
              answer={state.storeError.answer}
              message={state.storeError.message}
              onRetry={reload}
              hint="endpoint · GET /v1/commerce/store/current"
            />
          ) : null}
          {state.phase === 'ready' ? <TodayCard view={state.today} onOpen={() => router.push('/orders')} /> : null}
          <XStack gap="$3" flexWrap="wrap">
            <YStack minW={200} flex={1} cursor="pointer" onPress={() => router.push('/ledger')}>
              <MetricCard
                icon={<Wallet size={15} color="$color10" />}
                label="Available Balance"
                value={
                  state.phase === 'ready' && state.balance
                    ? formatMoney(state.balance.available ?? state.balance.balance, state.balance.currency || 'usd')
                    : '—'
                }
              />
            </YStack>
            {TILES.map((t, i) => (
              <YStack key={t.slug} minW={200} flex={1} cursor="pointer" onPress={() => router.push(`/${t.slug}`)}>
                <MetricCard
                  icon={<t.icon size={15} color="$color10" />}
                  label={t.label}
                  value={state.phase === 'ready' && state.counts[i] !== null ? String(state.counts[i]) : '—'}
                />
              </YStack>
            ))}
          </XStack>
        </YStack>
      )}
    </>
  )
}

/** Today: orders the API served, or the reason there is no number. Never a sample. */
function TodayCard({ view, onOpen }: { view: Today | Failure; onOpen: () => void }) {
  if ('answer' in view) {
    return <AnswerCard answer={view.answer} message={view.message} hint="endpoint · GET /v1/commerce/order" />
  }
  const [value, caption] =
    view.kind === 'counted'
      ? [String(view.orders), view.orders === 0 ? 'No orders placed yet today.' : 'Orders placed today']
      : view.kind === 'empty'
        ? ['—', 'This organization has no orders yet.']
        : ['—', `${view.total} orders exist; today is counted only when they fit one page (showing ${view.shown}).`]
  return (
    <XStack cursor="pointer" onPress={onOpen} maxW={420}>
      <MetricCard icon={<ShoppingBag size={15} color="$color10" />} label="Orders today" value={value} caption={caption} />
    </XStack>
  )
}
