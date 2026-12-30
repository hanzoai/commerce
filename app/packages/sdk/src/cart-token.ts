/**
 * A guest's cart is theirs by a secret the server issues once, in the
 * X-Cart-Token response header. Every later cart and payment call presents it;
 * without it the server answers 404. It goes to those routes and no other.
 */
export const CART_TOKEN_HEADER = "x-cart-token"
export const CART_TOKEN_KEY = "hanzo_commerce_cart_token"

const CART_ROUTE = /\/(store\/(carts|payment-collections|orders)|checkout\/sessions)(\/|$)/

export type TokenStore = {
  getItem: (key: string) => string | null
  setItem: (key: string, value: string) => void
}

/** Holds the secret where there is no web storage (tests, private modes). */
export const memoryStore = (): TokenStore => {
  const held = new Map<string, string>()
  return {
    getItem: (k) => held.get(k) ?? null,
    setItem: (k, v) => void held.set(k, v),
  }
}

export async function sendWithCartToken(
  url: URL | RequestInfo,
  init: RequestInit & { headers: Headers },
  store: TokenStore,
  send: typeof fetch = fetch
): Promise<Response> {
  const href = url instanceof Request ? url.url : String(url)
  if (!CART_ROUTE.test(new URL(href).pathname)) {
    return send(url, init)
  }
  const held = store.getItem(CART_TOKEN_KEY)
  if (held) init.headers.set(CART_TOKEN_HEADER, held)
  const res = await send(url, init)
  const issued = res.headers.get(CART_TOKEN_HEADER)
  if (issued) store.setItem(CART_TOKEN_KEY, issued)
  return res
}
