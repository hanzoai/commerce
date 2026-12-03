'use client'

import { useEffect } from 'react'
import { Card, Text, YStack } from '@hanzo/gui'
import { useIam } from '@hanzo/iam/react'
import { HanzoMark, PrimaryButton } from '@hanzo/ui/product'

import { iamConfig } from '@/lib/iam'
import { useRouter } from '@/lib/router'

export default function LoginPage() {
  const router = useRouter()
  const { isAuthenticated, isLoading } = useIam()

  useEffect(() => {
    if (!isLoading && isAuthenticated) router.replace('/overview')
  }, [isLoading, isAuthenticated, router])

  const signIn = async () => {
    const { IAM } = await import('@hanzo/iam/browser')
    await new IAM(iamConfig()).signinRedirect()
  }

  return (
    <Card width="100%" maxWidth={360} p="$6" gap="$4" borderWidth={1} borderColor="$borderColor" items="center">
      <HanzoMark size={40} />
      <YStack gap="$1" items="center">
        <Text fontSize="$6" fontWeight="500">
          Hanzo Commerce
        </Text>
        <Text fontSize="$3" color="$color11">
          Sign in to build and run your store
        </Text>
      </YStack>
      <PrimaryButton width="100%" onPress={() => void signIn()}>
        Sign in with Hanzo ID
      </PrimaryButton>
      <Text fontSize="$2" color="$color10" text="center">
        You will be redirected to {new URL(iamConfig().serverUrl).host} to authenticate via OIDC.
      </Text>
    </Card>
  )
}
