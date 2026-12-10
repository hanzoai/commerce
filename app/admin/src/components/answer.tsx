'use client'

/**
 * The screen for an API answer (`lib/answer.ts`). One card, copy per kind, drawn
 * from the same `@hanzo/ui/product` pieces as every other state. Answers that
 * have no store-specific meaning (not mounted, other errors) fall through to the
 * shared `BackendStateCard`, so a 404 or a 500 reads the way it does everywhere.
 */
import { Button, Card, Text, XStack } from '@hanzo/gui'
import { TriangleAlert } from '@hanzogui/lucide-icons-2'
import { BackendStateCard, classifyBackend, useHost } from '@hanzo/ui/product'

import type { Answer } from '@/lib/answer'
import type { Outcome } from '@/lib/fulfil'

const COPY: Record<Exclude<Answer['kind'], 'not_mounted' | 'error'>, { title: string; body: string }> = {
  signin: { title: 'Your session expired', body: 'Sign in again to continue where you left off.' },
  org_required: {
    title: 'Choose an organization',
    body: 'No organization is selected, so there is no store to show. Pick one from the switcher at the top.',
  },
  forbidden: {
    title: 'Not an admin of this organization',
    body: 'You are signed in, but this organization has not made you an admin, so its store is not yours to manage. Choose another organization, or ask an owner to change your role.',
  },
  currency_required: {
    title: 'This organization has no currency',
    body: 'A store is created in the organization’s currency and none is set, so no store exists yet. Nothing was created.',
  },
  unavailable: {
    title: 'The store service is unavailable',
    body: 'The store could not be read or created right now. Nothing was changed. Retry in a moment.',
  },
  no_store: {
    title: 'This organization has no store yet',
    body: 'The organization has no store, so there is nothing to manage yet. This is not a billing problem.',
  },
  subscription_required: {
    title: 'This organization has no active plan',
    body: 'The commerce admin needs a paid plan. The pages below show what the API says for this organization.',
  },
}

export function AnswerCard({
  answer,
  status,
  message,
  onRetry,
  hint,
}: {
  answer: Answer
  /** The raw failure, for kinds this card does not word itself. */
  status?: number
  message?: string
  onRetry?: () => void
  hint?: string
}) {
  const { signIn, addCredits } = useHost()
  if (answer.kind === 'not_mounted' || answer.kind === 'error') {
    return (
      <BackendStateCard
        state={classifyBackend(Object.assign(new Error(message ?? ''), { status: status ?? (answer.kind === 'error' ? answer.status : 404) }))}
        onRetry={onRetry}
        hint={hint}
      />
    )
  }
  const copy = COPY[answer.kind]
  return (
    <Card borderWidth={1} borderColor="$borderColor" p="$4" gap="$2" maxWidth={640} data-answer={answer.kind}>
      <XStack gap="$2" items="center">
        <TriangleAlert size={16} />
        <Text fontSize="$4" fontWeight="700">
          {copy.title}
        </Text>
      </XStack>
      <Text fontSize="$3" color="$quiet">
        {copy.body}
      </Text>
      {hint ? (
        <Text fontSize="$2" color="$soft">
          {hint}
        </Text>
      ) : null}
      <XStack gap="$2">
        {answer.kind === 'signin' && signIn ? (
          <Button size="$2" theme="light" onPress={signIn}>
            Sign in again
          </Button>
        ) : null}
        {answer.kind === 'subscription_required' && addCredits ? (
          <Button size="$2" theme="light" onPress={addCredits}>
            Choose a plan
          </Button>
        ) : null}
        {answer.kind === 'unavailable' && onRetry ? (
          <Button size="$2" onPress={onRetry}>
            Retry
          </Button>
        ) : null}
      </XStack>
    </Card>
  )
}

/** What one write's answer said, in one line: done in green, anything else in red. Announced to screen readers. */
export const OutcomeLine = ({ o }: { o: Outcome }) => (
  <Text fontSize="$3" color={o.state === 'done' ? '$green10' : '$red10'} role="status">
    {o.message}
  </Text>
)
