import React, { useEffect } from "react"
import { ArrowUpRightMini } from "@hanzo/commerce-icons"
import { Heading, Text } from "@hanzo/commerce-ui"
import { getBrand } from "@lib/brand"
import { resolveConfiguredBaseUrl } from "@lib/config-url"
import { retrieveCart } from "@lib/data/cart"
import { listProductsByIds } from "@lib/data/catalog"
import { fetchCategoryByHandle } from "@lib/data/categories"
import { fetchCollectionByHandle } from "@lib/data/collections"
import {
  getCartId,
  readBrowserCookie,
  removeCartId,
  revalidateCacheTag,
} from "@lib/data/cookies"
import { startCheckout } from "@lib/data/checkout"
import { retrieveCustomer } from "@lib/data/customer"
import { retrievePage } from "@lib/data/pages"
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
import Overview from "@modules/account/components/overview"
import ErrorMessage from "@modules/checkout/components/error-message"
import OrderPending from "@modules/order/components/pending"
import { awaitOrder } from "@modules/order/lib/await-order"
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

/** A merchant's written page: its own words from its record, line breaks kept. */
export function ContentPage({ handle }: { handle: string }) {
  const { data, loading, error } = useStoreData(() => retrievePage(handle), [handle])
  useDocumentTitle(data?.title ?? "")

  if (loading) {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  // An outage is not a missing page: the error boundary offers a reload.
  if (error) throw error
  if (!data) return <NotFoundPage />
  return (
    <article className="content-container max-w-3xl py-12">
      <h1 className="text-2xl-semi text-ui-fg-base mb-6">{data.title}</h1>
      <div className="text-base-regular text-ui-fg-base whitespace-pre-line">{data.body}</div>
    </article>
  )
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

  // The server says where this cart is paid, before this page offers to take payment.
  const [here, setHere] = React.useState(false)
  const [refused, setRefused] = React.useState<string | null>(null)
  const cart = data?.cart

  useEffect(() => {
    if (!cart?.id || !cart.items?.length) return
    let gone = false
    setRefused(null)
    startCheckout(cart).then(
      (address) => {
        if (gone) return
        // replace: Back from the hosted checkout lands on the basket, not here.
        if (address) window.location.replace(address)
        else setHere(true)
      },
      (e: Error) => {
        if (!gone) setRefused(e.message)
      }
    )
    return () => {
      gone = true
    }
  }, [cart?.id])

  if (refused) {
    return (
      <div className="flex flex-col gap-4 items-center justify-center py-24">
        <ErrorMessage error={refused} data-testid="checkout-error-message" />
        <InteractiveLink href="/cart">Go to cart</InteractiveLink>
      </div>
    )
  }
  if ((loading && !data) || (cart?.items?.length && !here)) {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  if (!data?.cart?.items?.length) {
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
  const { data: customer } = useStoreData(
    () => retrieveCustomer(),
    [],
    ["customers"]
  )
  const { data: orders } = useStoreData(
    () => listOrders().catch(() => null),
    [],
    ["orders"]
  )
  if (!customer) return null
  return <Overview customer={customer} orders={orders ?? null} />
}

export function OrderConfirmedPage({ id }: { id: string }) {
  useDocumentTitle("Order Confirmed")
  const [order, setOrder] = React.useState<
    Awaited<ReturnType<typeof retrieveOrder>> | null | "pending" | undefined
  >(undefined)
  const [waiting, setWaiting] = React.useState(true)
  const [round, setRound] = React.useState(0)

  useEffect(() => {
    let gone = false
    setWaiting(true)
    awaitOrder(
      async () => {
        const got = await retrieveOrder(id)
          .then((o) => o ?? ("pending" as const))
          .catch(() => null)
        if (!gone) setOrder(got)
        return got
      },
      { stopped: () => gone }
    ).then(async (got) => {
      if (gone) return
      setWaiting(false)
      // Paid: the basket that became this order is done with.
      if (got && got !== "pending" && (await getCartId()) === id) {
        await removeCartId()
        await revalidateCacheTag("carts")
      }
    })
    return () => {
      gone = true
    }
  }, [id, round])

  if (order === undefined) {
    return <SkeletonOrderConfirmed />
  }
  if (order === "pending") {
    return <OrderPending waiting={waiting} again={() => setRound((n) => n + 1)} />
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
