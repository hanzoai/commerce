import { test } from "node:test"
import assert from "node:assert/strict"
import { getAuthHeaders, setAuthToken, removeAuthToken } from "./cookies.ts"

// retrieveCustomer asks `/store/customers/me` only when this is not null.
test("a guest has no auth headers; a signed-in shopper has a bearer", async () => {
  const jar = new Map<string, string>()
  const g = globalThis as Record<string, unknown>
  g.window = {
    localStorage: {
      getItem: (k: string) => jar.get(k) ?? null,
      setItem: (k: string, v: string) => jar.set(k, v),
      removeItem: (k: string) => jar.delete(k),
    },
  }
  try {
    assert.equal(await getAuthHeaders(), null)
    await setAuthToken("t0k")
    assert.deepEqual(await getAuthHeaders(), { authorization: "Bearer t0k" })
    await removeAuthToken()
    assert.equal(await getAuthHeaders(), null)
  } finally {
    delete g.window
  }
})
