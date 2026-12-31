'use client'

/**
 * The merchant shell — sidebar + top bar, drawn from the ONE resource catalog.
 *
 * Auth is the only gate: an unauthenticated visitor goes to `/login`, and the IAM
 * bearer is synced into the commerce client so every `/v1` read is org-scoped.
 * The top bar exposes both `OrgProjectSwitcher` (with cross-tenant search for
 * admins across `hanzo`, `hanzo-inc`, `lecce`, `lux`, `zoo`, `pars`, etc.) and
 * `UserMenu` on the same `useActiveOrg()` state.
 */
import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { usePathname, useRouter } from '@/lib/router'
import { Text, XStack, YStack, useMedia } from '@hanzo/gui'
import { OrgProjectSwitcher, UserMenu, useIam } from '@hanzo/iam/react'
import { HanzoMark, ThemeToggle } from '@hanzo/ui/product'
import {
  Activity,
  ArrowLeftRight,
  Boxes,
  Car,
  Coins,
  CreditCard,
  FileText,
  Gift,
  LayoutDashboard,
  MapPin,
  Package,
  Percent,
  Receipt,
  Repeat,
  Settings,
  RotateCcw,
  ShoppingBag,
  ShoppingCart,
  Store,
  Wallet,
} from '@hanzogui/lucide-icons-2'

import { Palette, openPalette } from '@/components/palette'
import { AnswerCard } from '@/components/answer'
import { answerForAccess, answerOf, type Answer } from '@/lib/answer'
import { list, setAccessToken, storeAccess } from '@/lib/commerce'
import { surfacesFor, withFitment } from '@/lib/nav'
import { useActiveOrg } from '@/lib/org'
import { RESOURCES } from '@/lib/resources'

/** Glyph per surface — the catalog stays glyph-free, the chrome draws it. */
const ICONS: Record<string, typeof Package> = {
  overview: LayoutDashboard,
  settings: Settings,
  payments: CreditCard,
  ledger: Wallet,
  orders: ShoppingBag,
  subscriptions: Repeat,
  invoices: FileText,
  payouts: Coins,
  carts: ShoppingCart,
  stores: Store,
  products: Package,
  vehicles: Car,
  collections: Boxes,
  discounts: Percent,
  returns: RotateCcw,
  credits: Gift,
  usage: Activity,
  'sales-channels': Store,
  'stock-locations': MapPin,
  transfers: ArrowLeftRight,
  claims: Receipt,
}

const NAV = [
  { slug: 'overview', label: 'Overview', kind: null as string | null },
  ...RESOURCES.map((r) => ({ slug: r.slug, label: r.label, kind: r.kind as string | null })),
  { slug: 'settings', label: 'Settings', kind: null as string | null },
]

/**
 * What the API says about the org's entitlement (`GET /store/access`), shown above
 * the page and never in place of it: billing and the pages themselves answer their
 * own way, so a refusal here must not hide a surface the API still serves. A 404
 * (a deployment without the route) says nothing; any other failure is shown.
 */
function useEntitlement(org: string | null, token: string | null): Answer | null {
  const [answer, setAnswer] = useState<Answer | null>(null)
  useEffect(() => {
    setAnswer(null)
    if (!org || !token) return
    let live = true
    storeAccess(org).then(
      (a) => live && setAnswer(answerForAccess(a)),
      (e: unknown) => {
        const next = answerOf(e)
        if (live) setAnswer(next.kind === 'not_mounted' ? null : next)
      },
    )
    return () => {
      live = false
    }
  }, [org, token])
  return answer
}

/** How many vehicles the store holds (see withFitment). */
function useVehicles(org: string | null, token: string | null): number | null | undefined {
  const [count, setCount] = useState<number | null>()
  useEffect(() => {
    setCount(undefined)
    if (!org || !token) return
    let live = true
    list('vehicle', org, 1).then(
      (r) => live && setCount(r.count),
      () => live && setCount(null),
    )
    return () => {
      live = false
    }
  }, [org, token])
  return count
}

export default function DashboardLayout({ children }: { children: ReactNode }) {
  const { isAuthenticated, isLoading, accessToken } = useIam()
  const orgs = useActiveOrg()
  const media = useMedia()
  const router = useRouter()
  const pathname = usePathname() ?? ''

  useEffect(() => setAccessToken(accessToken), [accessToken])
  const vehicles = useVehicles(orgs.currentOrgId, accessToken)
  const nav = useMemo(() => withFitment(surfacesFor(NAV, orgs.currentRole ?? null), vehicles), [orgs.currentRole, vehicles])
  const entitlement = useEntitlement(orgs.currentOrgId, accessToken)

  useEffect(() => {
    if (!isLoading && !isAuthenticated) router.replace('/login')
  }, [isLoading, isAuthenticated, router])

  if (isLoading || !isAuthenticated) return null

  return (
    <XStack minH="100vh" bg="$background">
      <Palette surfaces={nav} />
      {media.sm ? (
        <YStack width={232} borderRightWidth={1} borderColor="$borderColor" p="$3" gap="$1">
          <XStack items="center" gap="$2" px="$2" py="$3">
            <HanzoMark size={20} />
            <Text fontSize="$4" fontWeight="600">
              Commerce
            </Text>
          </XStack>
          {nav.map((item) => {
            const href = `/${item.slug}`
            const active = pathname === href || pathname.startsWith(`${href}/`)
            const Icon = ICONS[item.slug] ?? Package
            return (
              <XStack
                key={item.slug}
                items="center"
                gap="$2.5"
                px="$2"
                py="$1.5"
                rounded="$3"
                cursor="pointer"
                bg={active ? '$color3' : undefined}
                hoverStyle={{ bg: '$color2' }}
                onPress={() => router.push(href)}
              >
                <Icon size={15} color={active ? '$color12' : '$color10'} />
                <Text fontSize="$3" color={active ? '$color12' : '$color11'} numberOfLines={1}>
                  {item.label}
                </Text>
              </XStack>
            )
          })}
        </YStack>
      ) : null}

      <YStack flex={1} minW={0}>
        <XStack
          className="hz-topbar"
          items="center"
          justify="space-between"
          gap="$2"
          px="$4"
          py="$2"
          borderBottomWidth={1}
          borderColor="$borderColor"
        >
          <XStack items="center" gap="$2" minW={0}>
            {!media.sm ? (
              <XStack
                items="center"
                gap="$2"
                px="$2.5"
                py="$1.5"
                rounded="$3"
                cursor="pointer"
                borderWidth={1}
                borderColor="$borderColor"
                onPress={openPalette}
                accessibilityLabel="Go to"
                accessibilityRole="button"
              >
                <LayoutDashboard size={15} color="$color11" />
                <Text fontSize="$2" color="$color11">
                  Go to…
                </Text>
              </XStack>
            ) : null}
            <OrgProjectSwitcher
              organizations={orgs.organizations}
              currentOrgId={orgs.currentOrgId}
              switchOrg={orgs.switchOrg}
              findOrgs={orgs.findOrgs}
              alwaysShow
            />
          </XStack>
          <XStack items="center" gap="$2">
            <ThemeToggle />
            <UserMenu orgState={orgs} align="down" />
          </XStack>
        </XStack>
        <YStack flex={1} p="$5" gap="$4">
          {orgs.currentOrgId === null ? (
            orgs.isLoading ? null : <AnswerCard answer={{ kind: 'org_required' }} />
          ) : (
            <>
              {entitlement ? <AnswerCard answer={entitlement} hint="endpoint · GET /v1/commerce/store/access" /> : null}
              {children}
            </>
          )}
        </YStack>
      </YStack>
    </XStack>
  )
}
