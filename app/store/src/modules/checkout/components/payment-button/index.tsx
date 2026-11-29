"use client"

import { isManual, isStripeLike } from "@lib/constants"
import { placeOrder } from "@lib/data/cart"
import { HttpTypes } from "@hanzo/commerce-types"
import { Button } from "@hanzo/commerce-ui"
import { useElements, useStripe } from "@stripe/react-stripe-js"
import { unstable_rethrow, useParams } from "next/navigation"
import React, { useRef, useState } from "react"
import { outcomeOf, recoveryOf } from "../../lib/payment-outcome"
import { singleFlight } from "../../lib/single-flight"
import ErrorMessage from "../error-message"

type PaymentButtonProps = {
  cart: HttpTypes.StoreCart
  "data-testid": string
}

const PaymentButton: React.FC<PaymentButtonProps> = ({
  cart,
  "data-testid": dataTestId,
}) => {
  const notReady =
    !cart ||
    !cart.shipping_address ||
    !cart.billing_address ||
    !cart.email ||
    (cart.shipping_methods?.length ?? 0) < 1

  const paymentSession = cart.payment_collection?.payment_sessions?.[0]

  switch (true) {
    case isStripeLike(paymentSession?.provider_id):
      return (
        <StripePaymentButton
          notReady={notReady}
          cart={cart}
          data-testid={dataTestId}
        />
      )
    case isManual(paymentSession?.provider_id):
      return (
        <ManualTestPaymentButton notReady={notReady} data-testid={dataTestId} />
      )
    default:
      return <Button disabled>Select a payment method</Button>
  }
}

const StripePaymentButton = ({
  cart,
  notReady,
  "data-testid": dataTestId,
}: {
  cart: HttpTypes.StoreCart
  notReady: boolean
  "data-testid"?: string
}) => {
  const [submitting, setSubmitting] = useState(false)
  const [errorMessage, setErrorMessage] = useState<string | null>(null)
  // The outcome of the last payment is unknown: the next click re-reads it
  // from the server and never confirms the card again.
  const [uncertain, setUncertain] = useState(false)
  const countryCode = useParams<{ countryCode?: string }>()?.countryCode
  const lock = useRef({ busy: false })

  const stripe = useStripe()
  const elements = useElements()
  const card = elements?.getElement("card")

  const session = cart.payment_collection?.payment_sessions?.find(
    (s) => s.status === "pending"
  )

  const disabled = !stripe || !elements ? true : false

  const place = async () => {
    setErrorMessage((await placeOrder(undefined, countryCode)) ?? null)
  }

  // Ask Stripe, not the cart: the cart's payment session stays pending until
  // completion, so only the intent says whether the card was authorized.
  const reconcile = async () => {
    const clientSecret = session?.data?.client_secret as string | undefined
    if (!stripe || !clientSecret) {
      setErrorMessage("The payment form is not ready. Please reload the page.")
      return
    }
    const { paymentIntent } = await stripe.retrievePaymentIntent(clientSecret)
    const recovery = recoveryOf(paymentIntent)
    if (recovery.action === "place") return place()
    setUncertain(recovery.action === "uncertain")
    setErrorMessage(
      recovery.action === "fail"
        ? recovery.message
        : "Your payment is still being confirmed. Check again in a moment and do not pay again."
    )
  }

  const confirm = async () => {
    const clientSecret = session?.data?.client_secret as string | undefined
    if (!stripe || !elements || !card || !cart || !clientSecret) {
      setErrorMessage("The payment form is not ready. Please reload the page.")
      return
    }

    const result = await stripe.confirmCardPayment(clientSecret, {
      payment_method: {
        card: card,
        billing_details: {
          name:
            cart.billing_address?.first_name +
            " " +
            cart.billing_address?.last_name,
          address: {
            city: cart.billing_address?.city ?? undefined,
            country: cart.billing_address?.country_code ?? undefined,
            line1: cart.billing_address?.address_1 ?? undefined,
            line2: cart.billing_address?.address_2 ?? undefined,
            postal_code: cart.billing_address?.postal_code ?? undefined,
            state: cart.billing_address?.province ?? undefined,
          },
          email: cart.email,
          phone: cart.billing_address?.phone ?? undefined,
        },
      },
    })

    const outcome = outcomeOf(result)
    if (outcome.action === "place") return place()
    if (outcome.action === "recover") {
      setUncertain(true)
      return reconcile()
    }
    setUncertain(false)
    setErrorMessage(outcome.message)
  }

  const handlePayment = singleFlight(async () => {
    setSubmitting(true)
    setErrorMessage(null)
    try {
      await (uncertain ? reconcile() : confirm())
    } catch (err: any) {
      // Next's redirect() is not a failure.
      unstable_rethrow(err)
      // Thrown after the card was submitted (a dropped connection): unknown,
      // so the next click asks the server what happened.
      setUncertain(true)
      setErrorMessage(
        "We could not confirm your payment. Check its status before trying again; do not pay twice."
      )
    } finally {
      setSubmitting(false)
    }
  }, lock.current)

  return (
    <>
      <Button
        disabled={disabled || notReady}
        onClick={handlePayment}
        size="large"
        isLoading={submitting}
        data-testid={dataTestId}
      >
        {uncertain ? "Check payment status" : "Place order"}
      </Button>
      <ErrorMessage
        error={errorMessage}
        data-testid="stripe-payment-error-message"
      />
    </>
  )
}

const ManualTestPaymentButton = ({ notReady }: { notReady: boolean }) => {
  const [submitting, setSubmitting] = useState(false)
  const [errorMessage, setErrorMessage] = useState<string | null>(null)
  const countryCode = useParams<{ countryCode?: string }>()?.countryCode
  const lock = useRef({ busy: false })

  const handlePayment = singleFlight(async () => {
    setSubmitting(true)
    setErrorMessage(null)
    try {
      setErrorMessage((await placeOrder(undefined, countryCode)) ?? null)
    } catch (err: any) {
      unstable_rethrow(err)
      setErrorMessage(err.message)
    } finally {
      setSubmitting(false)
    }
  }, lock.current)

  return (
    <>
      <Button
        disabled={notReady}
        isLoading={submitting}
        onClick={handlePayment}
        size="large"
        data-testid="submit-order-button"
      >
        Place order
      </Button>
      <ErrorMessage
        error={errorMessage}
        data-testid="manual-payment-error-message"
      />
    </>
  )
}

export default PaymentButton
