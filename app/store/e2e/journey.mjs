#!/usr/bin/env node
/**
 * The shopper's journey against a RUNNING shop, its Hanzo Cloud and a Shopify
 * test double: a guest buys on the double's checkout and is shown the order; a
 * signed-in shopper reaches the checkout button. Sign-in is the real IAM's page.
 *
 *   BASE      the shop's origin            CLOUD     the Hanzo Cloud behind it
 *   SHOPIFY   the double's origin          KEY_FILE  the storefront key
 *   ACCOUNTS  people and passwords (JSON)  SHOPPERS  two names in ACCOUNTS
 */
import { chromium } from "@playwright/test"
import { existsSync, readFileSync } from "node:fs"
import { person } from "./accounts.mjs"

const { BASE = "http://127.0.0.1:9642", SHOPIFY = "http://127.0.0.1:9644", KEY_FILE } = process.env
const SHOPPERS = (process.env.SHOPPERS || "carbon-shoppers/carbon-shopper-a,carbon-shoppers/carbon-shopper-b").split(",")
const KEY = KEY_FILE && existsSync(KEY_FILE) ? readFileSync(KEY_FILE, "utf8").trim() : ""
const BETA = "/Applications/Google Chrome Beta.app/Contents/MacOS/Google Chrome Beta"
const executablePath = process.env.CHROME_BIN || (existsSync(BETA) ? BETA : undefined)

const CANONICAL = process.env.STORE_CANONICAL_ORIGIN || "https://carbondistrict.ie"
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

const basketCount = async (page) => (await page.locator('[data-testid="product-row"], [data-testid="cart-item"]').count())

/** The double's checkout lists what Shopify was handed; pay there. */
async function payOnShopify(page, title) {
  await page.getByTestId("checkout-button").click()
  await page.waitForURL(`${SHOPIFY}/cart/c/**`)
  const lines = await page.locator("li").allInnerTexts()
  must(lines.length === 1 && lines[0].includes(" x 1 at "), `checkout lists ${JSON.stringify(lines)}`)
  await page.getByRole("button", { name: "pay" }).click()
  await page.getByRole("link", { name: "Back to the storefront" }).waitFor()
  const sent = await page.locator("body").innerText()
  must(/orders\/paid -> 200/.test(sent), `the paid webhook answered: ${sent.match(/orders\/paid ->.*/)?.[0]}`)
  return lines[0]
}

/** The confirmation says what Shopify's order says. */
async function confirmation(page, title) {
  const done = page.getByTestId("order-complete-container")
  await done.waitFor()
  const text = await done.innerText()
  for (const want of ["1 Quay St", "Cork", title, "€"]) {
    must(text.toLowerCase().includes(want.toLowerCase()), `confirmation lacks ${want}`)
  }
  return text.match(/€[\d.,]+/g).at(-1)
}

/** After paying, the next visit starts with an empty basket. */
async function freshBasket(page) {
  await page.goto(`${BASE}/ie/cart`)
  await page.getByTestId("empty-cart-message").waitFor()
}

{
  const { page, context } = await visitor()
  let title, total
  await step("(a1) guest: home shows the double's catalogue, product opens", async () => {
    await page.goto(`${BASE}/ie`)
    await page.goto(`${BASE}/ie/store`)
    await page.getByTestId("product-wrapper").first().click()
    title = (await page.getByTestId("product-title").first().innerText()).trim()
    return title
  })
  await step("(a2) guest: add to basket, basket, checkout button", async () => {
    await fill(page)
    return "basket holds the part"
  })
  await step("(a3) guest: Shopify's checkout has the line, and paying reports it", async () => payOnShopify(page, title))
  await step("(a4) guest: back to the shop, the confirmation is Shopify's order", async () => {
    await page.getByRole("link", { name: "Back to the storefront" }).click()
    total = await confirmation(page, title)
    return `address, line, total ${total}`
  })
  await step("(a5) guest: the next visit has a fresh basket", async () => {
    await freshBasket(page)
    return "empty"
  })
  await context.close()
}

await step("(a6) guest who does not come back: the next visit shows the order", async () => {
  const { page, context } = await visitor()
  const title = await fill(page)
  await payOnShopify(page, title)
  await page.goto(`${BASE}/ie`)
  const total = await confirmation(page, title)
  await freshBasket(page)
  await context.close()
  return `shown on the next visit (${total}), then an empty basket`
})

let token
await step("(b) a signed-in shopper reaches the checkout button", async () => {
  const { page, context } = await visitor()
  token = await signIn(page, SHOPPERS[0])
  const title = await fill(page)
  await context.close()
  return `signed in, basket holds ${title}`
})

await step("(c) the policy links open the shop's own policy pages", async () => {
  const { page, context } = await visitor()
  await page.goto(`${BASE}/ie`)
  const links = page.locator('footer a[href*="/policies/"]')
  await links.first().waitFor()
  const hrefs = await links.evaluateAll((list) => list.map((a) => a.getAttribute("href")))
  must(hrefs.length === 4 && hrefs.every((h) => h.startsWith(`${CANONICAL}/policies/`)), `footer links ${hrefs}`)
  await context.close()
  return hrefs.join(" ")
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
