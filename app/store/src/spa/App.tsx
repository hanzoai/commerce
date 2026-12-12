import React, { useEffect } from "react"
import { getBrand } from "@lib/brand"
import { resolveDefaultRegion } from "@lib/config-url"
import { getRuntimeEnv } from "@lib/runtime-env"
import { applySeo, resolveSeo } from "@lib/seo"
import {
  navigate,
  RouteParamsProvider,
  usePathname,
  useSearchParams,
} from "@lib/router"
import { AnalyticsRoot } from "@modules/analytics"
import SkipLink from "@modules/layout/components/skip-link"
import Providers from "./providers"
import { AccountShell, CheckoutLayout, MainLayout } from "./layouts"
import {
  AccountAddressesPage,
  AccountOrderDetailPage,
  AccountOrdersPage,
  AccountOverviewPage,
  AccountProfilePage,
  BuildPage,
  CartPage,
  CategoryPage,
  CheckoutPage,
  CollectionPage,
  GaragePage,
  HomePage,
  NotFoundPage,
  OrderConfirmedPage,
  OrderTransferActionPage,
  OrderTransferPage,
  ProductPage,
  StorePage,
} from "./pages"

const COUNTRY_CODE_RE = /^[a-z]{2}$/

class RootErrorBoundary extends React.Component<
  { children: React.ReactNode },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null }
  static getDerivedStateFromError(error: Error) {
    return { error }
  }
  render() {
    if (!this.state.error) return this.props.children
    return (
      <div className="min-h-screen flex items-center justify-center p-6 bg-white text-zinc-900">
        <div className="max-w-md w-full border border-zinc-200 rounded-lg p-6">
          <h1 className="text-lg font-semibold mb-2">Something went wrong</h1>
          <p className="text-sm text-zinc-600 mb-4">
            Please reload the page to try again.
          </p>
          <button
            type="button"
            onClick={() => window.location.reload()}
            className="px-4 py-2 text-sm font-medium bg-zinc-900 text-white rounded"
          >
            Reload
          </button>
        </div>
      </div>
    )
  }
}

function StoreRoutes() {
  const rawPathname = usePathname()
  const searchParams = useSearchParams()
  const segments = rawPathname.split("/").filter(Boolean)
  const first = segments[0]?.toLowerCase()
  const hasCountryCode = Boolean(first && COUNTRY_CODE_RE.test(first))
  const defaultRegion = resolveDefaultRegion()
  const countryCode = hasCountryCode ? first! : defaultRegion

  useEffect(() => {
    if (!hasCountryCode) {
      const rest = rawPathname === "/" ? "" : rawPathname
      const qs = searchParams.toString()
      const target = `/${defaultRegion}${rest}${qs ? `?${qs}` : ""}`
      navigate(target, "replace", false)
    }
  }, [hasCountryCode, rawPathname, searchParams, defaultRegion])

  const sub = hasCountryCode ? segments.slice(1) : segments

  // A product page decides for itself once its product is known (ProductPage).
  const ownsSeo = sub[0] === "products"
  useEffect(() => {
    if (ownsSeo || !hasCountryCode) return
    applySeo(
      document,
      resolveSeo({ pathname: rawPathname, selfOrigin: window.location.origin, env: getRuntimeEnv() })
    )
  }, [ownsSeo, hasCountryCode, rawPathname])

  // Checkout has its own minimal chrome
  if (sub.length === 1 && sub[0] === "checkout") {
    return (
      <RouteParamsProvider params={{ countryCode }}>
        <CheckoutLayout>
          <CheckoutPage />
        </CheckoutLayout>
      </RouteParamsProvider>
    )
  }

  let params: Record<string, string | string[]> = { countryCode }
  let page: React.ReactNode

  if (sub.length === 0) {
    page = <HomePage countryCode={countryCode} />
  } else if (sub.length === 1 && sub[0] === "store") {
    page = <StorePage countryCode={countryCode} />
  } else if (sub.length === 2 && sub[0] === "collections") {
    params = { countryCode, handle: sub[1] }
    page = <CollectionPage countryCode={countryCode} handle={sub[1]} />
  } else if (sub.length >= 2 && sub[0] === "categories") {
    const category = sub.slice(1)
    params = { countryCode, category }
    page = <CategoryPage countryCode={countryCode} categorySegments={category} />
  } else if (sub.length === 2 && sub[0] === "products") {
    params = { countryCode, handle: sub[1] }
    page = <ProductPage countryCode={countryCode} handle={sub[1]} />
  } else if (sub.length === 1 && sub[0] === "cart") {
    page = <CartPage />
  } else if (sub.length === 1 && sub[0] === "garage") {
    page = <GaragePage />
  } else if (sub.length === 2 && sub[0] === "garage" && sub[1] === "build") {
    page = <BuildPage countryCode={countryCode} />
  } else if (sub[0] === "account") {
    let accountChild: React.ReactNode
    if (sub.length === 1) {
      accountChild = <AccountOverviewPage />
    } else if (sub.length === 2 && sub[1] === "profile") {
      accountChild = <AccountProfilePage />
    } else if (sub.length === 2 && sub[1] === "addresses") {
      accountChild = <AccountAddressesPage countryCode={countryCode} />
    } else if (sub.length === 2 && sub[1] === "orders") {
      accountChild = <AccountOrdersPage />
    } else if (sub.length === 4 && sub[1] === "orders" && sub[2] === "details") {
      params = { countryCode, id: sub[3] }
      accountChild = <AccountOrderDetailPage id={sub[3]} />
    } else {
      accountChild = <NotFoundPage />
    }
    page = <AccountShell>{accountChild}</AccountShell>
  } else if (sub.length === 3 && sub[0] === "order" && sub[2] === "confirmed") {
    params = { countryCode, id: sub[1] }
    page = <OrderConfirmedPage id={sub[1]} />
  } else if (sub.length === 4 && sub[0] === "order" && sub[2] === "transfer") {
    params = { countryCode, id: sub[1], token: sub[3] }
    page = <OrderTransferPage id={sub[1]} token={sub[3]} />
  } else if (
    sub.length === 5 &&
    sub[0] === "order" &&
    sub[2] === "transfer" &&
    (sub[4] === "accept" || sub[4] === "decline")
  ) {
    params = { countryCode, id: sub[1], token: sub[3] }
    page = (
      <OrderTransferActionPage
        id={sub[1]}
        token={sub[3]}
        action={sub[4]}
      />
    )
  } else {
    page = <NotFoundPage />
  }

  return (
    <RouteParamsProvider params={params}>
      <MainLayout>{page}</MainLayout>
    </RouteParamsProvider>
  )
}

export default function App() {
  useEffect(() => {
    const brand = getBrand()
    const { colors } = brand
    const root = document.documentElement
    root.lang = "en"
    root.dataset.mode = "light"
    root.classList.add("light")
    root.style.setProperty("--brand-accent", colors.accent)
    root.style.setProperty("--brand-on-accent", colors.onAccent)
    root.style.setProperty("--brand-bg", colors.bg)
    root.style.setProperty("--brand-fg", colors.fg)
    const metaDesc = document.querySelector('meta[name="description"]')
    if (metaDesc) {
      metaDesc.setAttribute("content", brand.description)
    }
  }, [])

  return (
    <RootErrorBoundary>
      <SkipLink />
      <Providers>
        <AnalyticsRoot>
          <main id="main-content" tabIndex={-1} className="relative outline-none">
            <StoreRoutes />
          </main>
        </AnalyticsRoot>
      </Providers>
    </RootErrorBoundary>
  )
}
