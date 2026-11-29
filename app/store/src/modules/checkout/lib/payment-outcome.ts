export type PaymentIntentLike = { status: string }

export type ConfirmResult = {
  error?: { message?: string; type?: string; payment_intent?: PaymentIntentLike }
  paymentIntent?: PaymentIntentLike
}

export type Outcome = {
  action: "place" | "recover" | "fail"
  message: string | null
}

/** What to do with the answer of `stripe.confirmCardPayment`. */
export function outcomeOf(result: ConfirmResult): Outcome {
  const { error, paymentIntent } = result
  if (error) {
    const pi = error.payment_intent
    if (pi && (pi.status === "requires_capture" || pi.status === "succeeded")) {
      return { action: "place", message: error.message ?? null }
    }
    return { action: "fail", message: error.message ?? null }
  }
  if (
    paymentIntent &&
    (paymentIntent.status === "requires_capture" ||
      paymentIntent.status === "succeeded")
  ) {
    return { action: "place", message: null }
  }
  return { action: "fail", message: null }
}
