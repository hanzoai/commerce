import React, { useEffect } from "react"
import { ArrowUpRightMini } from "@hanzo/commerce-icons"
import { Heading, Text } from "@hanzo/commerce-ui"
import { getBrand } from "@lib/brand"
import { resolveConfiguredBaseUrl } from "@lib/config-url"
import { retrieveCart } from "@lib/data/cart"
import { listProductsByIds } from "@lib/data/catalog"
import { fetchCategoryByHandle } from "@lib/data/categories"
import { fetchCollectionByHandle } from "@lib/data/collections"
import { readBrowserCookie } from "@lib/data/cookies"
import { retrieveCustomer } from "@lib/data/customer"
import { listEligible, listVehicles } from "@lib/data/fitment"
import { listMenuCollections } from "@lib/data/menu-collections"
import {
  acceptTransferRequest,
  declineTransferRequest,
  listOrders,
  retrieveOrder,
} from "@lib/data/orders"
import { listProducts } from "@lib/data/products"
import { fetchRegion, getRegion, listRegions } from "@lib/data/regions"
import { useStoreData } from "@lib/hooks/use-store-data"
import { resolveAsyncViewState } from "@lib/util/async-view-state"
import Link from "@lib/link"
import { usePathname, useSearchParams } from "@lib/router"
import { getRuntimeEnv } from "@lib/runtime-env"
import { applySeo, resolveSeo } from "@lib/seo"
import { parseCatalogState } from "@lib/util/catalog-url"
import AddressBook from "@modules/account/components/address-book"
import OrderOverview from "@modules/account/components/order-overview"
import Overview from "@modules/account/components/overview"
import ProfileBillingAddress from "@modules/account/components/profile-billing-address"
import ProfileEmail from "@modules/account/components/profile-email"
import ProfileName from "@modules/account/components/profile-name"
import ProfilePassword from "@modules/account/components/profile-password"
import ProfilePhone from "@modules/account/components/profile-phone"
import TransferRequestForm from "@modules/account/components/transfer-request-form"
import CartTemplate from "@modules/cart/templates"
import CategoryTemplate from "@modules/categories/templates"
import PaymentWrapper from "@modules/checkout/components/payment-wrapper"
import CheckoutForm from "@modules/checkout/templates/checkout-form"
import CheckoutSummary from "@modules/checkout/templates/checkout-summary"
import CollectionTemplate from "@modules/collections/templates"
import Divider from "@modules/common/components/divider"
import InteractiveLink from "@modules/common/components/interactive-link"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import Spinner from "@modules/common/icons/spinner"
import { GARAGE_COOKIE, activeEntry, parseGarage } from "@modules/garage/garage"
import GaragePanel from "@modules/garage/garage-panel"
import { vehicleLabel } from "@modules/garage/picker"
import { offered } from "@modules/garage/verdict"
import {
  buildQuery,
  chosenParts,
  parseBuild,
  partOptions,
  totals,
} from "@modules/studio/build"
import BuildView from "@modules/studio/build-view"
import SavedBuilds from "@modules/studio/saved-builds"
import FeaturedProducts from "@modules/home/components/featured-products"
import Hero from "@modules/home/components/hero"
import TransferActions from "@modules/order/components/transfer-actions"
import TransferImage from "@modules/order/components/transfer-image"
import OrderCompletedTemplate from "@modules/order/templates/order-completed-template"
import OrderDetailsTemplate from "@modules/order/templates/order-details-template"
import { productPageImages } from "@modules/products/lib/page-data"
import {
  buildProductJsonLd,
  jsonLdScript,
} from "@modules/products/lib/structured-data"
import ProductTemplate from "@modules/products/templates"
import SkeletonCartPage from "@modules/skeletons/templates/skeleton-cart-page"
import SkeletonOrderConfirmed from "@modules/skeletons/templates/skeleton-order-confirmed"
import SkeletonProductGrid from "@modules/skeletons/templates/skeleton-product-grid"
import StoreTemplate from "@modules/store/templates"

function useDocumentTitle(title: string) {
  useEffect(() => {
    const brand = getBrand().name
    document.title = title === brand ? brand : `${title} | ${brand}`
  }, [title])
}

function searchParamsToRecord(sp: URLSearchParams): Record<string, string | string[] | undefined> {
  const rec: Record<string, string | string[] | undefined> = {}
  sp.forEach((value, key) => {
    const existing = rec[key]
    if (existing === undefined) rec[key] = value
    else if (Array.isArray(existing)) existing.push(value)
    else rec[key] = [existing, value]
  })
  return rec
}

export function NotFoundPage({ message }: { message?: string }) {
  useDocumentTitle("404")
  return (
    <div className="flex flex-col gap-4 items-center justify-center min-h-[calc(100vh-64px)]">
      <h1 className="text-2xl-semi text-ui-fg-base">Page not found</h1>
      <p className="text-small-regular text-ui-fg-base">
        {message ?? "The page you tried to access does not exist."}
      </p>
      <Link className="flex gap-x-1 items-center group" href="/">
        <Text className="text-ui-fg-interactive">Go to frontpage</Text>
        <ArrowUpRightMini
          className="group-hover:rotate-45 ease-in-out duration-150"
          color="var(--fg-interactive)"
        />
      </Link>
    </div>
  )
}

export function StoreUnavailableState({
  title = "Storefront temporarily unavailable",
  message = "We could not load live catalog data right now. Please try again shortly.",
  onRetry,
}: {
  title?: string
  message?: string
  onRetry?: () => void
}) {
  return (
    <div
      className="flex flex-col gap-4 items-center justify-center min-h-[calc(60vh-64px)] content-container py-12 text-center"
      role="alert"
      data-testid="store-unavailable"
    >
      <h1 className="text-2xl-semi text-ui-fg-base">{title}</h1>
      <p className="text-small-regular text-ui-fg-subtle max-w-md">{message}</p>
      <div className="flex items-center gap-4">
        {onRetry && (
          <button
            type="button"
            onClick={onRetry}
            className="px-4 py-2 text-sm font-medium border border-ui-border-base rounded hover:bg-ui-bg-base-hover"
            data-testid="store-retry"
          >
            Try again
          </button>
        )}
        <Link className="flex gap-x-1 items-center group" href="/">
          <Text className="text-ui-fg-interactive">Go to frontpage</Text>
          <ArrowUpRightMini
            className="group-hover:rotate-45 ease-in-out duration-150"
            color="var(--fg-interactive)"
          />
        </Link>
      </div>
    </div>
  )
}

export function HomePage({ countryCode }: { countryCode: string }) {
  const brand = getBrand()
  useDocumentTitle(brand.name)

  const { data, loading, error, reload } = useStoreData(
    async () => {
      const [region, collections] = await Promise.all([
        fetchRegion(countryCode),
        listMenuCollections(),
      ])
      return { region, collections }
    },
    [countryCode],
    ["regions", "collections"]
  )

  return (
    <>
      <Hero />
      <div className="py-12">
        {error ? (
          <div
            className="content-container py-6"
            role="alert"
            data-testid="home-catalog-error"
          >
            <p className="text-ui-fg-base font-medium mb-1">
              Catalog data could not be loaded.
            </p>
            <p className="text-ui-fg-subtle text-sm mb-3">
              Live pricing and collections are temporarily unavailable. Please try again.
            </p>
            <button
              type="button"
              onClick={reload}
              className="underline text-sm"
              data-testid="home-retry"
            >
              Try again
            </button>
          </div>
        ) : (
          <ul className="flex flex-col gap-x-6">
            {loading && data === undefined ? (
              <li className="content-container">
                <SkeletonProductGrid />
              </li>
            ) : data?.region && data.collections && data.collections.length > 0 ? (
              <FeaturedProducts
                collections={data.collections}
                region={data.region}
              />
            ) : (
              <li
                className="content-container text-ui-fg-subtle"
                data-testid="home-collections-unavailable"
              >
                Catalog is syncing — check back shortly.
              </li>
            )}
          </ul>
        )}
      </div>
    </>
  )
}

export function StorePage({ countryCode }: { countryCode: string }) {
  useDocumentTitle("Store")
  const sp = useSearchParams()
  const state = parseCatalogState(searchParamsToRecord(sp))
  return <StoreTemplate state={state} countryCode={countryCode} />
}

export function CollectionPage({
  countryCode,
  handle,
}: {
  countryCode: string
  handle: string
}) {
  const sp = useSearchParams()
  const state = parseCatalogState(searchParamsToRecord(sp))
  const { data: collection, loading, error, reload } = useStoreData(
    () => fetchCollectionByHandle(handle),
    [handle],
    ["collections"]
  )

  useDocumentTitle(collection?.title ?? "Collection")

  const view = resolveAsyncViewState({ data: collection, loading, error })
  if (view === "loading") {
    return (
      <div className="content-container py-12">
        <SkeletonProductGrid />
      </div>
    )
  }
  if (view === "error") {
    return (
      <StoreUnavailableState
        title="Collection could not be loaded"
        message="Live collection data is temporarily unavailable. Please try again."
        onRetry={reload}
      />
    )
  }
  if (!collection) {
    return <NotFoundPage />
  }
  return (
    <CollectionTemplate
      collection={collection}
      state={state}
      countryCode={countryCode}
    />
  )
}

export function CategoryPage({
  countryCode,
  categorySegments,
}: {
  countryCode: string
  categorySegments: string[]
}) {
  const sp = useSearchParams()
  const state = parseCatalogState(searchParamsToRecord(sp))
  const key = categorySegments.join("/")
  const { data: productCategory, loading, error, reload } = useStoreData(
    () => fetchCategoryByHandle(categorySegments),
    [key],
    ["categories"]
  )

  useDocumentTitle(productCategory?.name ?? "Category")

  const view = resolveAsyncViewState({ data: productCategory, loading, error })
  if (view === "loading") {
    return (
      <div className="content-container py-12">
        <SkeletonProductGrid />
      </div>
    )
  }
  if (view === "error") {
    return (
      <StoreUnavailableState
        title="Category could not be loaded"
        message="Live category data is temporarily unavailable. Please try again."
        onRetry={reload}
      />
    )
  }
  if (!productCategory) {
    return <NotFoundPage />
  }
  return (
    <CategoryTemplate
      category={productCategory}
      state={state}
      countryCode={countryCode}
    />
  )
}

export function ProductPage({
  countryCode,
  handle,
}: {
  countryCode: string
  handle: string
}) {
  const sp = useSearchParams()
  const selectedVariantId = sp.get("v_id") ?? undefined

  const { data, loading, error, reload } = useStoreData(
    async () => {
      const region = await fetchRegion(countryCode)
      if (!region) return null
      const pricedProduct = await listProducts({
        countryCode,
        queryParams: { handle },
      }).then(({ response }) => response.products[0])
      return pricedProduct ? { region, product: pricedProduct } : null
    },
    [countryCode, handle],
    ["products", "regions"]
  )

  useDocumentTitle(data?.product?.title ?? "Product")

  const pathname = usePathname()
  const product = data?.product
  useEffect(() => {
    if (loading) return
    applySeo(
      document,
      product
        ? resolveSeo({
            pathname,
            selfOrigin: window.location.origin,
            env: getRuntimeEnv(),
            productMeta: product.metadata,
          })
        : { noindex: true }
    )
  }, [loading, product, pathname])

  const view = resolveAsyncViewState({ data, loading, error })
  if (view === "loading") {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  if (view === "error") {
    return (
      <StoreUnavailableState
        title="Product could not be loaded"
        message="Live product pricing and availability could not be reached. Please try again."
        onRetry={reload}
      />
    )
  }

  const images = productPageImages(data?.product, selectedVariantId)
  if (!data?.product || !data.region || !images) {
    return <NotFoundPage />
  }

  const baseUrl = resolveConfiguredBaseUrl()
  const jsonLd = buildProductJsonLd({
    product: data.product,
    url: baseUrl ? `${baseUrl}/${countryCode}/products/${data.product.handle}` : null,
  })

  return (
    <>
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: jsonLdScript(jsonLd) }}
      />
      <ProductTemplate
        product={data.product}
        region={data.region}
        countryCode={countryCode}
        images={images}
        variantId={selectedVariantId}
      />
    </>
  )
}

export function CartPage() {
  useDocumentTitle("Cart")
  const { data, loading } = useStoreData(
    async () => {
      const [cart, customer] = await Promise.all([
        retrieveCart().catch(() => null),
        retrieveCustomer().catch(() => null),
      ])
      return { cart, customer }
    },
    [],
    ["carts", "customers"]
  )

  if (loading && !data) {
    return <SkeletonCartPage />
  }
  return <CartTemplate cart={data?.cart ?? null} customer={data?.customer ?? null} />
}

export function CheckoutPage() {
  useDocumentTitle("Checkout")
  const { data, loading } = useStoreData(
    async () => {
      const [cart, customer] = await Promise.all([
        retrieveCart().catch(() => null),
        retrieveCustomer().catch(() => null),
      ])
      return { cart, customer }
    },
    [],
    ["carts", "customers"]
  )

  if (loading && !data) {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  if (!data?.cart) {
    return (
      <div className="flex flex-col gap-4 items-center justify-center min-h-[calc(100vh-64px)]">
        <h1 className="text-2xl-semi text-ui-fg-base">Your cart is empty</h1>
        <InteractiveLink href="/store">Browse products</InteractiveLink>
      </div>
    )
  }
  return (
    <div className="grid grid-cols-1 small:grid-cols-[1fr_416px] content-container gap-x-40 py-12">
      <PaymentWrapper cart={data.cart}>
        <CheckoutForm cart={data.cart} customer={data.customer} />
      </PaymentWrapper>
      <CheckoutSummary cart={data.cart} />
    </div>
  )
}

export function GaragePage() {
  useDocumentTitle("My garage")
  const { data: result } = useStoreData(() => listVehicles(), [])

  return (
    <div className="content-container py-12">
      <h1 className="text-2xl-semi mb-8">My garage</h1>
      <GaragePanel
        vehicles={result?.ok ? result.vehicles : null}
        unavailable={result && !result.ok ? result.message : undefined}
      />
    </div>
  )
}

/**
 * The build studio. The build is the URL (`parseBuild`); with no vehicle in it,
 * the garage's active vehicle is used. Parts come from the fitment API's
 * eligibility for that vehicle, joined to the catalogue: nothing else can be
 * chosen, and a part in a link that no longer fits is left out and counted.
 */
export function BuildPage({ countryCode }: { countryCode: string }) {
  const title = `${getBrand().name} Studio`
  useDocumentTitle(title)
  const sp = useSearchParams()
  const fromUrl = parseBuild(Object.fromEntries(sp))
  const active = activeEntry(parseGarage(readBrowserCookie(GARAGE_COOKIE)))
  const vehicle = fromUrl.vehicle ?? active?.id ?? null

  const { data, loading, error, reload } = useStoreData(async () => {
    if (!vehicle) return null
    const result = await listEligible(vehicle, false)
    if (!result.ok) return { result, fits: [], catalogue: null }
    const fits = offered(result.eligible.items, false)
    const catalogue = await listProductsByIds(
      [...new Set(fits.map((r) => r.productId))],
      countryCode
    )
    return { result, fits, catalogue }
    // A toggled part changes the URL, not the vehicle's fits: no refetch.
  }, [vehicle, countryCode])

  const shell = (children: React.ReactNode, current?: string) => (
    <div className="content-container py-12" data-testid="build-page">
      <h1 className="text-2xl-semi mb-2" data-testid="build-heading">
        {title}
      </h1>
      {children}
      <SavedBuilds current={current} />
    </div>
  )
  const change = (
    <LocalizedClientLink href="/garage" className="underline">
      {vehicle ? "Change vehicle" : "Add your vehicle"}
    </LocalizedClientLink>
  )

  if (!vehicle) {
    return shell(
      <p data-testid="build-no-vehicle">
        Pick your vehicle first and the studio shows only the parts that fit it. {change}
      </p>
    )
  }
  const buildView = resolveAsyncViewState({ data, loading, error })
  if (buildView === "loading") return shell(<Spinner size={28} />)
  if (buildView === "error" || !data) {
    return shell(
      <div role="alert" data-testid="build-unavailable" className="space-y-3">
        <p>
          The build studio could not reach the catalog or fitment service. Try again shortly.{" "}
          {change}
        </p>
        <button type="button" onClick={reload} className="underline text-sm">
          Try again
        </button>
      </div>
    )
  }
  if (!data.result.ok) {
    return shell(
      <p role="status" data-testid="build-unavailable">
        {data.result.message} {change}
      </p>
    )
  }
  const { fits, catalogue } = data
  // Without the whole catalogue a part could look gone when it is not: say so,
  // and leave the build (the URL) as it is rather than redraw it without them.
  if (!catalogue?.complete) {
    return shell(
      <p role="status" data-testid="build-unavailable">
        The catalogue could not be reached, so this build cannot be shown. Try again shortly.{" "}
        {change}
      </p>
    )
  }

  const name = vehicleLabel(data.result.eligible.vehicle)
  const options = partOptions(fits, catalogue.products)
  const { chosen, dropped } = chosenParts({ ...fromUrl, vehicle }, options)
  const build = { vehicle, parts: chosen.map((c) => c.variant.id), budget: fromUrl.budget }

  return shell(
    <>
      <p className="mb-8 text-ui-fg-subtle" data-testid="build-vehicle">
        {name} · {change}
      </p>
      <BuildView
        countryCode={countryCode}
        vehicleName={name}
        build={build}
        options={options}
        chosen={chosen}
        totals={totals(chosen, build.budget)}
        dropped={dropped}
        unresolved={fits.filter((r) => !catalogue.products.has(r.productId)).length}
      />
    </>,
    buildQuery(build)
  )
}
export function AccountOverviewPage() {
  useDocumentTitle("Account")
  const { data } = useStoreData(
    async () => {
      const [customer, orders] = await Promise.all([
        retrieveCustomer().catch(() => null),
        listOrders().catch(() => null),
      ])
      return { customer, orders }
    },
    [],
    ["customers", "orders"]
  )
  if (!data?.customer) return null
  return <Overview customer={data.customer} orders={data.orders} />
}

export function AccountProfilePage() {
  useDocumentTitle("Profile")
  const { data } = useStoreData(
    async () => {
      const [customer, regions] = await Promise.all([
        retrieveCustomer().catch(() => null),
        listRegions().catch(() => []),
      ])
      return { customer, regions }
    },
    [],
    ["customers", "regions"]
  )
  if (!data?.customer) return null
  return (
    <div className="w-full" data-testid="profile-page-wrapper">
      <div className="mb-8 flex flex-col gap-y-4">
        <h1 className="text-2xl-semi">Profile</h1>
        <p className="text-base-regular">
          View and update your profile information, including your name, email,
          and phone number. You can also update your billing address, or change
          your password.
        </p>
      </div>
      <div className="flex flex-col gap-y-8 w-full">
        <ProfileName customer={data.customer} />
        <div className="w-full h-px bg-gray-200" />
        <ProfileEmail customer={data.customer} />
        <div className="w-full h-px bg-gray-200" />
        <ProfilePhone customer={data.customer} />
        <div className="w-full h-px bg-gray-200" />
        <ProfilePassword customer={data.customer} />
        <div className="w-full h-px bg-gray-200" />
        <ProfileBillingAddress customer={data.customer} regions={data.regions} />
      </div>
    </div>
  )
}

export function AccountAddressesPage({ countryCode }: { countryCode: string }) {
  useDocumentTitle("Addresses")
  const { data } = useStoreData(
    async () => {
      const [customer, region] = await Promise.all([
        retrieveCustomer().catch(() => null),
        getRegion(countryCode).catch(() => null),
      ])
      return { customer, region }
    },
    [countryCode],
    ["customers", "regions"]
  )
  if (!data?.customer || !data.region) return null
  return (
    <div className="w-full" data-testid="addresses-page-wrapper">
      <div className="mb-8 flex flex-col gap-y-4">
        <h1 className="text-2xl-semi">Shipping Addresses</h1>
        <p className="text-base-regular">
          View and update your shipping addresses, you can add as many as you
          like. Saving your addresses will make them available during checkout.
        </p>
      </div>
      <AddressBook customer={data.customer} region={data.region} />
    </div>
  )
}

export function AccountOrdersPage() {
  useDocumentTitle("Orders")
  const { data: orders } = useStoreData(
    () => listOrders().catch(() => []),
    [],
    ["orders"]
  )
  if (!orders) return null
  return (
    <div className="w-full" data-testid="orders-page-wrapper">
      <div className="mb-8 flex flex-col gap-y-4">
        <h1 className="text-2xl-semi">Orders</h1>
        <p className="text-base-regular">
          View your previous orders and their status. You can also create
          returns or exchanges for your orders if needed.
        </p>
      </div>
      <div>
        <OrderOverview orders={orders} />
        <Divider className="my-16" />
        <TransferRequestForm />
      </div>
    </div>
  )
}

export function AccountOrderDetailPage({ id }: { id: string }) {
  const { data: order, loading } = useStoreData(
    () => retrieveOrder(id).catch(() => null),
    [id],
    ["orders"]
  )
  useDocumentTitle(order ? `Order #${order.display_id}` : "Order")
  if (loading && order === undefined) {
    return (
      <div className="flex items-center justify-center py-12">
        <Spinner size={36} />
      </div>
    )
  }
  if (!order) return <NotFoundPage />
  return <OrderDetailsTemplate order={order} />
}

export function OrderConfirmedPage({ id }: { id: string }) {
  useDocumentTitle("Order Confirmed")
  const { data: order, loading } = useStoreData(
    () => retrieveOrder(id).catch(() => null),
    [id],
    ["orders"]
  )
  if (loading && order === undefined) {
    return <SkeletonOrderConfirmed />
  }
  if (!order) return <NotFoundPage />
  return <OrderCompletedTemplate order={order} />
}

export function OrderTransferPage({ id, token }: { id: string; token: string }) {
  useDocumentTitle("Order Transfer")
  return (
    <div className="flex flex-col gap-y-4 items-start w-2/5 mx-auto mt-10 mb-20">
      <TransferImage />
      <div className="flex flex-col gap-y-6">
        <Heading level="h1" className="text-xl text-zinc-900">
          Transfer request for order {id}
        </Heading>
        <Text className="text-zinc-600">
          You&#39;ve received a request to transfer ownership of your order ({id}).
          If you agree to this request, you can approve the transfer by clicking
          the button below.
        </Text>
        <div className="w-full h-px bg-zinc-200" />
        <Text className="text-zinc-600">
          If you accept, the new owner will take over all responsibilities and
          permissions associated with this order.
        </Text>
        <Text className="text-zinc-600">
          If you do not recognize this request or wish to retain ownership, no
          further action is required.
        </Text>
        <div className="w-full h-px bg-zinc-200" />
        <TransferActions id={id} token={token} />
      </div>
    </div>
  )
}

export function OrderTransferActionPage({
  id,
  token,
  action,
}: {
  id: string
  token: string
  action: "accept" | "decline"
}) {
  useDocumentTitle(action === "accept" ? "Order Transferred" : "Order Transfer Declined")
  const { data, loading, error, reload } = useStoreData(
    () =>
      action === "accept"
        ? acceptTransferRequest(id, token)
        : declineTransferRequest(id, token),
    [id, token, action]
  )
  const transferView = resolveAsyncViewState({ data, loading, error })
  if (transferView === "loading") {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  if (transferView === "error" || !data) {
    return (
      <StoreUnavailableState
        title="Order transfer request failed"
        message={error?.message || "We could not complete your order transfer request. Please try again."}
        onRetry={reload}
      />
    )
  }
  return (
    <div className="flex flex-col gap-y-4 items-start w-2/5 mx-auto mt-10 mb-20">
      <TransferImage />
      <div className="flex flex-col gap-y-6">
        {data.success ? (
          <>
            <Heading level="h1" className="text-xl text-zinc-900">
              {action === "accept" ? "Order transfered!" : "Order transfer declined!"}
            </Heading>
            <Text className="text-zinc-600">
              {action === "accept"
                ? `Order ${id} has been successfully transfered to the new owner.`
                : `Transfer of order ${id} has been successfully declined.`}
            </Text>
          </>
        ) : (
          <>
            <Text className="text-zinc-600">
              There was an error {action === "accept" ? "accepting" : "declining"} the
              transfer. Please try again.
            </Text>
            {data.error && (
              <Text className="text-red-500">Error message: {data.error}</Text>
            )}
          </>
        )}
      </div>
    </div>
  )
}
