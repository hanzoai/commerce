/**
 * The only credential fitment reads carry: the merchant org's Published
 * storefront token (minted by POST /v1/store/token), server side. Fitment is
 * scoped to the CALLER's org, so a shopper's own token must never stand in for
 * it: it would read the shopper's org, not the merchant's.
 */
export const storefrontHeaders = (
  env: NodeJS.ProcessEnv
): { authorization: string } | null => {
  const token = env.HANZO_COMMERCE_STOREFRONT_TOKEN?.trim()
  return token ? { authorization: `Bearer ${token}` } : null
}
