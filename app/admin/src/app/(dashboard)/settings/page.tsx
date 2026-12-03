'use client'

/**
 * Settings — the organization's store, read from `GET /store/current`.
 *
 * Read-only: the API serves no store update through this admin yet, so there is
 * no form to save into. What is shown is what the API answered for the selected
 * org, and a refusal (403 / 409 currency_required / 503) is shown as that.
 */
import { useCallback, useEffect, useState } from 'react'
import { Button, Card, Text, XStack, YStack } from '@hanzo/gui'
import { RefreshCw } from '@hanzogui/lucide-icons-2'
import { PageHeader } from '@hanzo/ui/product'

import { AnswerCard } from '@/components/answer'
import { answerOf, type Answer } from '@/lib/answer'
import { currentStore, type Store } from '@/lib/commerce'
import { useActiveOrg } from '@/lib/org'

type State = { phase: 'loading' } | { phase: 'error'; answer: Answer; message: string } | { phase: 'ready'; store: Store }

export default function SettingsPage() {
  const { currentOrgId, currentOrg, currentRole } = useActiveOrg()
  const [state, setState] = useState<State>({ phase: 'loading' })

  const reload = useCallback(() => {
    setState({ phase: 'loading' })
    currentStore(currentOrgId).then(
      (store) => setState({ phase: 'ready', store }),
      (e: unknown) => setState({ phase: 'error', answer: answerOf(e), message: e instanceof Error ? e.message : '' }),
    )
  }, [currentOrgId])
  useEffect(() => reload(), [reload])

  const rows: [string, string | undefined][] =
    state.phase === 'ready'
      ? [
          ['Store name', state.store.name],
          ['Slug', state.store.slug],
          ['Domain', state.store.domain],
          ['Currency', state.store.currency?.toUpperCase()],
          ['Countries', state.store.countries?.map((c) => c.toUpperCase()).join(', ') || undefined],
          ['Email', state.store.email],
          ['Phone', state.store.phone],
          ['Time zone', state.store.timezone],
        ]
      : []

  return (
    <>
      <PageHeader
        title="Settings"
        subtitle={`The store for ${currentOrg?.displayName || currentOrgId}${currentRole ? ` · your role: ${currentRole}` : ''}`}
        actions={
          <Button size="$2" icon={<RefreshCw size={15} />} onPress={reload}>
            Refresh
          </Button>
        }
      />
      {state.phase === 'error' ? (
        <AnswerCard answer={state.answer} message={state.message} onRetry={reload} hint="endpoint · GET /v1/commerce/store/current" />
      ) : state.phase === 'ready' ? (
        <Card borderWidth={1} borderColor="$borderColor" p="$4" gap="$3" maxWidth={640}>
          {rows.map(([label, value]) => (
            <XStack key={label} gap="$3" justify="space-between" flexWrap="wrap">
              <Text fontSize="$3" color="$color11">
                {label}
              </Text>
              <Text fontSize="$3">{value || 'Not set'}</Text>
            </XStack>
          ))}
          <YStack>
            <Text fontSize="$2" color="$soft">
              Read-only: the commerce API does not accept store edits from this admin yet.
            </Text>
          </YStack>
        </Card>
      ) : null}
    </>
  )
}
