import { test } from "node:test"
import assert from "node:assert/strict"
import { readdirSync, readFileSync } from "node:fs"

import { accessToken, completeSignIn, signInEnabled, startSignIn } from "./iam.ts"
import { getAuthHeaders } from "./data/cookies.ts"

const ORIGIN = "https://carbon.example"

// The least browser the SDK needs: an address, one store, and IAM's endpoints.
const store = new Map<string, string>()
const location = { origin: ORIGIN, protocol: "https:", href: `${ORIGIN}/ie/account` }
const g = globalThis as Record<string, any>
g.window = { location, __STORE_CONFIG__: { STORE_IAM_CLIENT_ID: "carbon-store" } }
Object.defineProperty(g, "localStorage", {
  configurable: true,
  value: {
    get length() {
      return store.size
    },
    key: (i: number) => [...store.keys()][i] ?? null,
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => store.set(k, String(v)),
    removeItem: (k: string) => store.delete(k),
    clear: () => store.clear(),
  },
})

let tokenRequests: URLSearchParams[] = []
let tokenAnswer = () => new Response("{}", { status: 500 })
g.fetch = async (url: string, init?: { body?: string }) => {
  if (String(url).endsWith("/.well-known/openid-configuration")) {
    return Response.json({
      authorization_endpoint: "https://hanzo.ai/v1/iam/oauth/authorize",
      token_endpoint: "https://hanzo.ai/v1/iam/oauth/token",
    })
  }
  assert.equal(String(url), "https://hanzo.ai/v1/iam/oauth/token")
  tokenRequests.push(new URLSearchParams(init?.body))
  return tokenAnswer()
}

const start = async (join = false) => {
  await startSignIn(join)
  return new URL(location.href)
}
const back = (query: string) => completeSignIn(`${ORIGIN}/auth/callback?${query}`)

test("sign in leaves for IAM with PKCE and the shop's application", async () => {
  const url = await start()
  const p = url.searchParams
  assert.equal(url.origin + url.pathname, "https://hanzo.ai/v1/iam/oauth/authorize")
  assert.equal(p.get("client_id"), "carbon-store")
  assert.equal(p.get("response_type"), "code")
  assert.equal(p.get("redirect_uri"), `${ORIGIN}/auth/callback`)
  assert.equal(p.get("code_challenge_method"), "S256")
  assert.ok(p.get("code_challenge") && p.get("state"))
  assert.equal(p.get("signup"), null)
  assert.equal((await start(true)).searchParams.get("signup"), "true")
})

test("a callback with another state is refused before any token request", async () => {
  await start()
  tokenRequests = []
  await assert.rejects(back("code=c1&state=forged"), /state mismatch/i)
  await assert.rejects(back("error=access_denied&state=forged"), /did not start/)
  assert.equal(tokenRequests.length, 0)
  assert.equal(accessToken(), null)
})

test("what IAM refuses is said to the person", async () => {
  let state = (await start()).searchParams.get("state")
  await assert.rejects(
    back(`error=access_denied&error_description=Sign-in+cancelled&state=${state}`),
    /Sign-in cancelled/
  )
  state = (await start()).searchParams.get("state")
  tokenAnswer = () => new Response('{"error":"invalid_grant"}', { status: 400 })
  await assert.rejects(back(`code=c2&state=${state}`), /invalid_grant/)
  assert.equal(accessToken(), null)
  assert.equal(await getAuthHeaders(), null)
})

test("the session is the IAM token, until it expires", async () => {
  const url = await start()
  tokenRequests = []
  tokenAnswer = () => Response.json({ access_token: "at-1", expires_in: 3600 })
  await back(`code=c3&state=${url.searchParams.get("state")}`)
  const sent = tokenRequests[0]
  assert.equal(sent.get("grant_type"), "authorization_code")
  assert.equal(sent.get("client_id"), "carbon-store")
  assert.equal(sent.get("redirect_uri"), `${ORIGIN}/auth/callback`)
  assert.ok(sent.get("code_verifier"))
  assert.equal(sent.get("client_secret"), null)
  assert.deepEqual(await getAuthHeaders(), { authorization: "Bearer at-1" })

  store.set("hanzo_iam_expires_at", String(Date.now() - 1))
  assert.equal(await getAuthHeaders(), null)
})

test("a shop without an IAM application has no sign-in", async () => {
  g.window.__STORE_CONFIG__ = {}
  location.href = `${ORIGIN}/ie/account`
  assert.equal(signInEnabled(), false)
  await startSignIn()
  assert.equal(location.href, `${ORIGIN}/ie/account`)
  assert.equal(accessToken(), null)
})

// The storefront has no password of its own: nothing in it calls a password login.
test("no password sign-in remains in the source", () => {
  const src = new URL("..", import.meta.url)
  for (const name of readdirSync(src, { recursive: true, encoding: "utf8" })) {
    if (!/\.tsx?$/.test(name) || name.endsWith(".test.ts")) continue
    assert.doesNotMatch(readFileSync(new URL(name, src), "utf8"), /emailpass|sdk\.auth\./, name)
  }
})
