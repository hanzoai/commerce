import { IAM } from "@hanzo/iam/browser"
import { resolveIamUrl, resolveStoreClientId } from "./config-url.ts"

/**
 * The shopper's sign-in: Hanzo IAM, authorization code with PKCE. The storefront
 * keeps no password and has no login of its own.
 *
 * A shop signs shoppers in once it names its IAM application in
 * STORE_IAM_CLIENT_ID (`<org>-store`, the audience commerce requires). Without
 * one there is no sign-in and no account entry anywhere.
 */

/** Where IAM sends the browser back; registered on the application, per origin. */
export const CALLBACK_PATH = "/auth/callback"

export const signInEnabled = (): boolean => Boolean(resolveStoreClientId())

let client: IAM | null = null

function iam(): IAM | null {
  const clientId = resolveStoreClientId()
  if (!clientId || typeof window === "undefined") return null
  const { origin } = window.location
  client ??= new IAM({
    serverUrl: resolveIamUrl(),
    clientId,
    redirectUri: `${origin}${CALLBACK_PATH}`,
    postLogoutRedirectUri: `${origin}/`,
  })
  return client
}

/** The session's access token, or null for a guest or an expired session. */
export function accessToken(): string | null {
  const c = iam()
  return c && !c.isTokenExpired() ? c.getAccessToken() : null
}

/** Leave for IAM's sign-in page, or with `join` its registration page. */
export async function startSignIn(join = false): Promise<void> {
  await iam()?.signinRedirect(join ? { additionalParams: { signup: "true" } } : undefined)
}

/** Finish the round trip on the callback route. Throws what went wrong. */
export async function completeSignIn(url?: string): Promise<void> {
  const c = iam()
  if (!c) throw new Error("Sign-in is not available on this store.")
  await c.handleCallback(url)
}

/** Clear the session here, then end it at IAM. */
export async function endSession(): Promise<void> {
  await iam()?.logout()
}
