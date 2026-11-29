export type PaymentIntentLike = { status: string }

export type ConfirmResult = {
  error?: {
    message?: string
    type?: string
    payment_intent?: PaymentIntentLike
  }
  paymentIntent?: PaymentIntentLike
}

/**
 * place    the card was authorized: place the order.
 * fail     the person can fix this and try again (`message` says what).
 * recover  the outcome is unknown (a dropped connection, an intent still
 *          processing): re-read the payment from the server. Never confirm
 *          again blind, which is how a card is charged twice.
 */
export type Outcome = {
  action: "place" | "recover" | "fail"
  message: string | null
}

const AUTHORIZED = new Set(["requires_capture", "succeeded"])

// Errors Stripe raises when it answered and said no. Anything else (a network
// error, an API error, a rate limit) leaves the outcome unknown.
const DEFINITE = new Set([
  "card_error",
  "validation_error",
  "invalid_request_error",
  "idempotency_error",
])

/** What to do with the answer of `stripe.confirmCardPayment`. */
export function outcomeOf(result: ConfirmResult): Outcome {
  const { error, paymentIntent } = result

  if (error) {
    const pi = error.payment_intent
    if (pi && AUTHORIZED.has(pi.status)) {
      // The money was taken whatever else went wrong: say nothing of failure.
      return { action: "place", message: null }
    }
    if (pi?.status === "processing") return { action: "recover", message: null }
    if (error.type && DEFINITE.has(error.type)) {
      return { action: "fail", message: error.message ?? FAILED }
    }
    return { action: "recover", message: error.message ?? null }
  }

  if (paymentIntent) {
    if (AUTHORIZED.has(paymentIntent.status)) {
      return { action: "place", message: null }
    }
    if (paymentIntent.status === "requires_action") {
      return {
        action: "fail",
        message: "Your bank's authentication was not completed. Please try again.",
      }
    }
    if (paymentIntent.status === "requires_payment_method") {
      return { action: "fail", message: FAILED }
    }
  }

  return { action: "recover", message: null }
}

const FAILED = "Your payment could not be completed. Please try another card."

export type Recovery = {
  action: "place" | "fail" | "uncertain"
  message: string | null
}

/**
 * What a re-read of the payment intent (`stripe.retrievePaymentIntent`, with
 * the secret the client already holds) says about an outcome that was unknown.
 * Stripe's intent is the authority: the cart's payment session stays pending
 * until completion, so it cannot answer "was the card authorized".
 */
export function recoveryOf(intent: PaymentIntentLike | undefined): Recovery {
  if (intent && AUTHORIZED.has(intent.status)) {
    return { action: "place", message: null }
  }
  if (
    intent &&
    (intent.status === "requires_payment_method" || intent.status === "canceled")
  ) {
    return { action: "fail", message: FAILED }
  }
  return { action: "uncertain", message: null }
}
