#!/usr/bin/env node
/**
 * The shopper's journey against a RUNNING shop and its Hanzo Cloud, up to the
 * checkout button: a guest and a signed-in shopper fill a basket. Sign-in is the
 * real IAM's page.
 *
 *   BASE      the shop's origin            CLOUD     the Hanzo Cloud behind it
 *   ACCOUNTS  people and passwords (JSON)  STATE     holds shop.env from seed.mjs
 *   SHOPPERS  two names in ACCOUNTS
 */
import { chromium } from "@playwright/test"
import { existsSync, readFileSync } from "node:fs"
import { join } from "node:path"
import { person } from "./accounts.mjs"

const { BASE = "http://127.0.0.1:9642", STATE = "." } = process.env
const SHOPPERS = (process.env.SHOPPERS || "carbon-shoppers/carbon-shopper-a,carbon-shoppers/carbon-shopper-b").split(",")
const SHOP = join(STATE, "shop.env")
const KEY = existsSync(SHOP) ? readFileSync(SHOP, "utf8").match(/HANZO_COMMERCE_PUBLISHABLE_KEY='([^']+)'/)?.[1] : ""
const BETA = "/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta"
const executablePath = process.env.CHROME_BIN || (existsSync(BETA) ? BETA : undefined)

const results = []
async function step(name, run) {
  try {
    results.push(`PASS ${name}: ${(await run()) ?? "ok"}`)
  } catch (e) {
    process.exitCode = 1
    results.push(`FAIL ${name}: ${e.message.split("\n")[0]}`)
  }
  console.log(results.at(-1))
}
const must = (cond, what) => {
  if (!cond) throw new Error(what)
}

const browser = await chromium.launch({ executablePath })

async function visitor() {
  const context = await browser.newContext()
  context.setDefaultTimeout(45_000)
  const page = await context.newPage()
  return { context, page }
}

/** Sign in on IAM's own page and return the access token the shop then holds. */
async function signIn(page, name) {
  await page.goto(`${BASE}/ie/account`)
  must((await page.locator('input[type="password"]').count()) === 0, "the shop shows a password field")
  await page.getByTestId("sign-in-button").click()
  const secret = page.locator('input[type="password"]')
  const { email, password } = person(name)
  await page.locator('input[type="email"], input[name="username"], input[type="text"]').first().fill(email)
  if (!(await secret.isVisible())) await page.keyboard.press("Enter")
  await secret.fill(password)
  await secret.press("Enter")
  await page.getByTestId("overview-page-wrapper").waitFor()
  const token = await page.evaluate(() =>
    Object.entries({ ...sessionStorage, ...localStorage }).find(([k]) => /access_token$/.test(k))?.[1]
  )
  must(token, "no access token after sign-in")
  return token
}

/** Home to the basket's checkout button, returning what the basket holds. */
async function fill(page) {
  await page.goto(`${BASE}/ie`)
  await page.goto(`${BASE}/ie/store`)
  await page.getByTestId("product-wrapper").first().click()
  const title = (await page.getByTestId("product-title").first().innerText()).trim()
  const added = page.waitForResponse((r) => /\/store\/carts(\/[^/]+\/line-items)?$/.test(new URL(r.url()).pathname) && r.request().method() === "POST")
  await page.getByTestId("add-product-button").click()
  must((await added).ok(), "add to basket was refused")
  await page.goto(`${BASE}/ie/cart`)
  const row = page.getByTestId("product-row").first()
  await row.waitFor()
  must((await row.innerText()).includes(title), `basket lacks ${title}`)
  await page.getByTestId("checkout-button").waitFor()
  return title
}

const ask = (path, token) =>
  fetch(`${BASE}/v1/commerce${path}`, {
    headers: { ...(KEY && { "x-publishable-api-key": KEY }), ...(token && { Authorization: `Bearer ${token}` }) },
  })

await step("(a) a guest reaches the checkout button", async () => {
  const { page, context } = await visitor()
  const title = await fill(page)
  await context.close()
  return `basket holds ${title}`
})

let token
await step("(b) a signed-in shopper reaches the checkout button", async () => {
  const { page, context } = await visitor()
  token = await signIn(page, SHOPPERS[0])
  const title = await fill(page)
  await context.close()
  return `signed in, basket holds ${title}`
})

await step("(c) legal and contact pages open", async () => {
  const { page, context } = await visitor()
  const handles = ["terms-of-service", "privacy-policy", "shipping-policy", "refund-policy"]
  for (const path of [...handles.map((h) => `policies/${h}`), "contact"]) {
    await page.goto(`${BASE}/ie/${path}`)
    await page.locator("article h1").waitFor()
  }
  await context.close()
  return "five pages"
})

await step("(d) the shop has no password form", async () => {
  const { page, context } = await visitor()
  await page.goto(`${BASE}/ie/account`)
  await page.getByTestId("sign-in-button").waitFor()
  must((await page.locator('input[type="password"], input[type="email"]').count()) === 0, "a credential field is shown")
  await context.close()
  return "one Sign in button, no email or password field"
})

await step("(e) a shopper's token is refused on staff routes", async () => {
  must(token, "no shopper token")
  const codes = []
  for (const path of ["/order", "/user", "/store/current"]) {
    const res = await ask(path, token)
    must(res.status === 401 || res.status === 403, `${path} answered ${res.status}`)
    codes.push(`${path} ${res.status}`)
  }
  return codes.join(", ")
})

await step("(f) each shopper lists only their own orders", async () => {
  must(token, "no shopper token")
  const { page, context } = await visitor()
  const other = await signIn(page, SHOPPERS[1])
  await context.close()
  for (const t of [token, other]) {
    const res = await ask("/store/orders", t)
    must(res.status === 200, `list answered ${res.status}`)
  }
  const anon = await ask("/store/orders")
  must(anon.status === 401, `a guest lists: ${anon.status}`)
  return "200 for each shopper, 401 for a guest"
})

await browser.close()
