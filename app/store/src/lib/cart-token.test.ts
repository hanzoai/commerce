import { test } from "node:test"
import assert from "node:assert/strict"

import { memoryStore, sendWithCartToken } from "../../../packages/sdk/src/cart-token.ts"

const BASE = "https://shop.example/v1/commerce"

// The server: it issues a secret with a new cart and 404s cart calls without it.
const server = () => {
  const seen: { path: string; method: string; token: string | null }[] = []
  const send = (async (url: URL, init: RequestInit & { headers: Headers }) => {
    const path = new URL(url).pathname.replace("/v1/commerce", "")
    const token = init.headers.get("x-cart-token")
    seen.push({ path, method: init.method ?? "GET", token })
    if (path === "/store/carts" && init.method === "POST") {
      return new Response("{}", { headers: { "X-Cart-Token": "secret-1" } })
    }
    const guarded = /^\/(store\/(carts|payment-collections|orders)|checkout\/sessions)/.test(path)
    return new Response("{}", { status: guarded && token !== "secret-1" ? 404 : 200 })
  }) as unknown as typeof fetch
  return { seen, send }
}

test("a guest adds, changes and removes with the cart's secret", async () => {
  const { seen, send } = server()
  const store = memoryStore()
  const call = (method: string, path: string) =>
    sendWithCartToken(new URL(BASE + path), { method, headers: new Headers() }, store, send)

  await call("POST", "/store/carts")
  for (const [method, path] of [
    ["POST", "/store/carts/cart_1/line-items"],
    ["POST", "/store/carts/cart_1/line-items/li_1"],
    ["DELETE", "/store/carts/cart_1/line-items/li_1"],
    ["GET", "/store/carts/cart_1"],
    ["POST", "/store/payment-collections"],
    ["GET", "/store/orders/ord_1"],
    ["POST", "/checkout/sessions"],
  ]) {
    assert.equal((await call(method, path)).status, 200, `${method} ${path}`)
  }
  await call("GET", "/store/products")
  assert.equal(seen.at(-1)!.token, null, "the secret goes to cart routes only")
})
