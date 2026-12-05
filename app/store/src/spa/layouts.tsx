import React from "react"
import { listCartOptions, retrieveCart } from "@lib/data/cart"
import { retrieveCustomer } from "@lib/data/customer"
import { getBrand } from "@lib/brand"
import { useStoreData } from "@lib/hooks/use-store-data"
import { StoreCartShippingOption } from "@hanzo/commerce-types"
import { Toaster } from "@hanzo/commerce-ui"
import CartMismatchBanner from "@modules/layout/components/cart-mismatch-banner"
import Footer from "@modules/layout/templates/footer"
import Nav from "@modules/layout/templates/nav"
import FreeShippingPriceNudge from "@modules/shipping/components/free-shipping-price-nudge"
import { AnalyticsIdentify } from "@modules/analytics"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import ChevronDown from "@modules/common/icons/chevron-down"
import HanzoCTA from "@modules/layout/components/hanzo-cta"
import AccountLayout from "@modules/account/templates/account-layout"
import LoginTemplate from "@modules/account/templates/login-template"
import Spinner from "@modules/common/icons/spinner"

export function MainLayout({ children }: { children: React.ReactNode }) {
  const { data } = useStoreData(
    async () => {
      const [customer, cart] = await Promise.all([
        retrieveCustomer().catch(() => null),
        retrieveCart().catch(() => null),
      ])
      let shippingOptions: StoreCartShippingOption[] = []
      if (cart) {
        const res = await listCartOptions().catch(() => null)
        shippingOptions = res?.shipping_options ?? []
      }
      return { customer, cart, shippingOptions }
    },
    [],
    ["carts", "customers", "fulfillment"]
  )

  const customer = data?.customer ?? null
  const cart = data?.cart ?? null
  const shippingOptions = data?.shippingOptions ?? []

  return (
    <>
      <AnalyticsIdentify personId={customer?.id} />
      <Nav />
      {customer && cart && (
        <CartMismatchBanner customer={customer} cart={cart} />
      )}
      {cart && (
        <FreeShippingPriceNudge
          variant="popup"
          cart={cart}
          shippingOptions={shippingOptions}
        />
      )}
      {children}
      <Footer />
    </>
  )
}

export function CheckoutLayout({ children }: { children: React.ReactNode }) {
  const brand = getBrand()
  return (
    <div className="w-full bg-white relative small:min-h-screen">
      <div className="h-16 bg-white border-b">
        <nav className="flex h-full items-center content-container justify-between">
          <LocalizedClientLink
            href="/cart"
            className="text-small-semi text-ui-fg-base flex items-center gap-x-2 uppercase flex-1 basis-0"
            data-testid="back-to-cart-link"
          >
            <ChevronDown className="rotate-90" size={16} />
            <span className="mt-px hidden small:block text-ui-fg-subtle hover:text-ui-fg-base">
              Back to shopping cart
            </span>
            <span className="mt-px block small:hidden text-ui-fg-subtle hover:text-ui-fg-base">
              Back
            </span>
          </LocalizedClientLink>
          <LocalizedClientLink
            href="/"
            className="txt-compact-xlarge-plus text-ui-fg-subtle hover:text-ui-fg-base uppercase"
            data-testid="store-link"
          >
            {brand.logoUrl ? (
              <img src={brand.logoUrl} alt={brand.name} className="h-7 w-auto" />
            ) : (
              brand.name
            )}
          </LocalizedClientLink>
          <div className="flex-1 basis-0" />
        </nav>
      </div>
      <div className="relative" data-testid="checkout-container">
        {children}
      </div>
      <div className="py-4 w-full flex items-center justify-center">
        <HanzoCTA />
      </div>
    </div>
  )
}

export function AccountShell({ children }: { children: React.ReactNode }) {
  const { data: customer, loading } = useStoreData(
    () => retrieveCustomer().catch(() => null),
    [],
    ["customers"]
  )

  return (
    <AccountLayout customer={customer ?? null}>
      {loading && customer === undefined ? (
        <div className="flex items-center justify-center w-full h-full py-12 text-ui-fg-base">
          <Spinner size={36} />
        </div>
      ) : customer ? (
        children
      ) : (
        <LoginTemplate />
      )}
      <Toaster />
    </AccountLayout>
  )
}
