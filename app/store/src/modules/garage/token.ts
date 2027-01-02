/**
 * The only credential fitment reads carry: the shop's IAM publishable key (pk-).
 * Fitment is scoped to the key's org, so a shopper's own token must never stand
 * in for it: it would read the shopper's org, not the merchant's.
 */
export const storefrontHeaders = (
  env: NodeJS.ProcessEnv
): { "x-publishable-api-key": string } | null => {
  const key = env.HANZO_COMMERCE_PUBLISHABLE_KEY?.trim()
  return key ? { "x-publishable-api-key": key } : null
}
