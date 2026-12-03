import { Button, Card, Text, YStack } from '@hanzo/gui'

import AuthLayout from './app/(auth)/layout'
import CallbackPage from './app/(auth)/callback/page'
import LoginPage from './app/(auth)/login/page'
import DashboardLayout from './app/(dashboard)/layout'
import InvestorPage from './app/(dashboard)/investor/page'
import OverviewPage from './app/(dashboard)/overview/page'
import SettingsPage from './app/(dashboard)/settings/page'
import { ResourceList } from './app/(dashboard)/[resource]/resource-list'
import IndexPage from './app/page'
import { usePathname, useRouter } from '@/lib/router'
import { resourceBySlug } from '@/lib/resources'

function NotFoundView() {
  const router = useRouter()
  return (
    <AuthLayout>
      <Card maxWidth={420} p="$5" gap="$3" borderWidth={1} borderColor="$borderColor" items="center">
        <Text fontSize="$6" fontWeight="500">
          Page not found
        </Text>
        <Text fontSize="$3" color="$color11" text="center">
          This route does not exist in Hanzo Commerce Admin.
        </Text>
        <YStack mt="$2">
          <Button size="$3" onPress={() => router.replace('/overview')}>
            Go to overview
          </Button>
        </YStack>
      </Card>
    </AuthLayout>
  )
}

export function App() {
  const pathname = usePathname()

  if (pathname === '/') {
    return <IndexPage />
  }

  if (pathname === '/login') {
    return (
      <AuthLayout>
        <LoginPage />
      </AuthLayout>
    )
  }

  if (pathname === '/callback') {
    return (
      <AuthLayout>
        <CallbackPage />
      </AuthLayout>
    )
  }

  if (pathname === '/overview') {
    return (
      <DashboardLayout>
        <OverviewPage />
      </DashboardLayout>
    )
  }

  if (pathname === '/investor') {
    return (
      <DashboardLayout>
        <InvestorPage />
      </DashboardLayout>
    )
  }

  if (pathname === '/settings') {
    return (
      <DashboardLayout>
        <SettingsPage />
      </DashboardLayout>
    )
  }

  const slug = pathname.slice(1)
  if (slug && !slug.includes('/') && resourceBySlug(slug)) {
    return (
      <DashboardLayout>
        <ResourceList slug={slug} />
      </DashboardLayout>
    )
  }

  return <NotFoundView />
}
