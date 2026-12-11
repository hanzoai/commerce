"use client"

import { loadStripe, type Stripe } from "@stripe/stripe-js"
import React, { useMemo } from "react"
import StripeWrapper from "./stripe-wrapper"
import { HttpTypes } from "@hanzo/commerce-types"
import { isStripeLike } from "@lib/constants"
import { getRuntimeEnv } from "@lib/runtime-env"

type PaymentWrapperProps = {
  cart: HttpTypes.StoreCart
  children: React.ReactNode
}

const stripePromiseCache = new Map<string, Promise<Stripe | null>>()

function getStripeConfig() {
  const env = getRuntimeEnv()
  const stripeKey =
    env.STRIPE_KEY ||
    env.NEXT_PUBLIC_STRIPE_KEY ||
    env.HANZO_COMMERCE_PAYMENTS_KEY ||
    env.NEXT_PUBLIC_HANZO_COMMERCE_PAYMENTS_KEY
  const commerceAccountId =
    env.HANZO_COMMERCE_PAYMENTS_ACCOUNT_ID ||
    env.NEXT_PUBLIC_HANZO_COMMERCE_PAYMENTS_ACCOUNT_ID

  if (!stripeKey) return { stripeKey: undefined, stripePromise: null }

  const cacheKey = `${stripeKey}:${commerceAccountId ?? ""}`
  let stripePromise = stripePromiseCache.get(cacheKey) ?? null
  if (!stripePromise) {
    stripePromise = loadStripe(
      stripeKey,
      commerceAccountId ? { stripeAccount: commerceAccountId } : undefined
    )
    stripePromiseCache.set(cacheKey, stripePromise)
  }
  return { stripeKey, stripePromise }
}

const PaymentWrapper: React.FC<PaymentWrapperProps> = ({ cart, children }) => {
  const { stripeKey, stripePromise } = useMemo(() => getStripeConfig(), [])
  const paymentSession = cart.payment_collection?.payment_sessions?.find(
    (s) => s.status === "pending"
  )

  if (
    isStripeLike(paymentSession?.provider_id) &&
    paymentSession &&
    stripePromise
  ) {
    return (
      <StripeWrapper
        paymentSession={paymentSession}
        stripeKey={stripeKey}
        stripePromise={stripePromise}
      >
        {children}
      </StripeWrapper>
    )
  }

  return <div>{children}</div>
}

export default PaymentWrapper
