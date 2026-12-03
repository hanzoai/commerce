import { redirect } from "@lib/router"
import { removeBrowserCookie } from "./cookies"

export async function resetOnboardingState(orderId: string) {
  removeBrowserCookie("_hanzo_onboarding")
  redirect(`http://localhost:7001/a/orders/${orderId}`)
}
