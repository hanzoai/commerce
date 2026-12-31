#!/usr/bin/env node
/**
 * The shopper's journey against a RUNNING shop, its Hanzo Cloud and a Shopify
 * test double: a guest and a signed-in shopper buy on the double's checkout and
 * are shown their orders, and nobody else is. Sign-in is the real IAM's page.
 *
 *   BASE      the shop's origin            CLOUD     the Hanzo Cloud behind it
 *   SHOPIFY   the double's origin          KEY_FILE  the storefront key
 *   ACCOUNTS  people and passwords (JSON)  SHOPPERS  two names in ACCOUNTS
 *   VIEWPORT  desktop (1440x900) or mobile (390x844)
 *   SHOTS     directory for a screenshot of each thing proven, and index.json
 */
import { at, framed, key, launch, PATIENCE, until } from "./browser.mjs"
import { shots } from "./proof.mjs"
import { existsSync, readFileSync } from "node:fs"
import { person } from "./accounts.mjs"
import { staff } from "./admin.mjs"

const { BASE = "http://127.0.0.1:9642", SHOPIFY = "http://127.0.0.1:9644", KEY_FILE } = process.env
const SHOPPERS = (process.env.SHOPPERS || "carbon-shoppers/carbon-shopper-a,carbon-shoppers/carbon-shopper-b").split(",")
const KEY = KEY_FILE && existsSync(KEY_FILE) ? readFileSync(KEY_FILE, "utf8").trim() : ""
const SHOP = process.env.SHOPIFY_SHOP || ""
const VIEWPORT = process.env.VIEWPORT === "mobile" ? "mobile" : "desktop"
const SCREEN = VIEWPORT === "mobile" ? { width: 390, height: 844 } : { width: 1440, height: 900 }
const proof = shots(process.env.SHOTS, VIEWPORT)
const shot = proof.shot
// The live shop these links belong to.
const CANONICAL = process.env.STORE_CANONICAL_ORIGIN || "https://carbondistrict.ie"
async function step(name, run) {
  proof.begin(name)
  let line
  try {
    line = `PASS ${name}: ${(await run()) ?? "ok"}`
  } catch (e) {
    process.exitCode = 1
    line = `FAIL ${name}: ${e.message.split("\n")[0]}`
  }
  await proof.end(line)
  console.log(line)
}
const must = (cond, what) => {
  if (!cond) throw new Error(what)
}

const browser = await launch()

async function visitor() {
  const seen = await browser.visitor(SCREEN)
  proof.watch(seen.page)
  return seen
}

const see = (page, id) => page.getByTestId(id).first().waitFor(PATIENCE)
const press = (page, id) => page.getByTestId(id).first().click(PATIENCE)
const read = (page, id) => page.getByTestId(id).first().innerText(PATIENCE.timeout)
const has = (page, selector) => page.evaluate((s) => document.querySelectorAll(s).length, selector)

/** Sign in on IAM's own page and return the access token the shop then holds. */
async function signIn(page, name) {
  await page.goto(`${BASE}/ie/account`)
  await see(page, "sign-in-button")
  must((await has(page, 'input[type="password"]')) === 0, "the shop shows a password field")
  await press(page, "sign-in-button")
  const user = 'input[type="email"], input[name="username"], input[type="text"]'
  await page.locator(user).first().waitFor(PATIENCE)
  await shot("Sign in happens on IAM's own page")
  const { email, password } = person(name)
  await page.locator(user).first().fill(email, PATIENCE)
  const secret = page.locator('input[type="password"]')
  if (!(await secret.isVisible())) await page.locator('button[type="submit"]').first().click(PATIENCE)
  await secret.first().fill(password, PATIENCE)
  await page.locator('button[type="submit"]').first().click(PATIENCE)
  await see(page, "overview-page-wrapper")
  await shot("The account page of the signed-in shopper, with their orders", { full: true })
  const token = await page.evaluate(() =>
    Object.entries({ ...sessionStorage, ...localStorage }).find(([k]) => /access_token$/.test(k))?.[1]
  )
  must(token, "no access token after sign-in")
  return token
}

/** Choose a finish, or the first one offered, where the part has finishes. */
const pick = (page, value) =>
  until(
    () =>
      page.evaluate((v) => {
        const all = [...document.querySelectorAll('[data-testid="option-button"]')]
        const found = v
          ? all.find((b) => b.textContent.trim().startsWith(v))
          : all.find((b) => !["soldOut", "unavailable"].includes(b.dataset.state))
        found?.click()
        return !!found
      }, value),
    `the finish ${value ?? "choice"}`
  )

/** Home to the basket's checkout button, returning what the basket holds. */
async function fill(page) {
  await page.goto(`${BASE}/ie`)
  // A part with no finishes: the finishes have a step of their own.
  const plain = JSON.parse(readFileSync(process.env.SHOP_FILE, "utf8")).products.find(
    (p) => p.status !== "draft" && p.variants.length === 1
  )
  await page.goto(`${BASE}/ie/products/${plain.handle}`)
  const title = (await read(page, "product-title")).trim()
  await press(page, "add-product-button")
  // The header's basket count says the server took the line.
  await until(() => page.evaluate(() => /\(1\)/.test(document.querySelector("header, nav")?.textContent ?? "")), "the line in the basket")
  await page.goto(`${BASE}/ie/cart`)
  await see(page, "product-row")
  must((await read(page, "product-row")).includes(title), `basket lacks ${title}`)
  await see(page, "checkout-button")
  return title
}

const ask = (path, token) =>
  fetch(`${BASE}/v1/commerce${path}`, {
    headers: { ...(KEY && { "x-publishable-api-key": KEY }), ...(token && { Authorization: `Bearer ${token}` }) },
  })

const basketCount = async (page) => (await page.locator('[data-testid="product-row"], [data-testid="cart-item"]').count())

/**
 * The double's checkout lists what Shopify was handed. The buyer types where it
 * goes there, so what the shop shows afterwards can only have come from the order.
 */
async function payOnShopify(page, email, prefilled = "", { asTest = false, webhooks = "once" } = {}) {
  await press(page, "checkout-button")
  await at(page, (u) => u.startsWith(SHOPIFY) && u.includes("/cart/c/"))
  await page.locator('input[name="email"]').waitFor(PATIENCE)
  const lines = await page.evaluate(() => [...document.querySelectorAll("li")].map((e) => e.innerText))
  must(lines.length === 1 && lines[0].includes(" x 1 at "), `checkout lists ${JSON.stringify(lines)}`)
  const field = (name) => page.locator(`input[name="${name}"]`)
  const given = await field("email").inputValue()
  must(given === prefilled, `email pre-filled as ${given}`)
  const typed = { email, first_name: "Aoife", last_name: "Byrne", address1: "7 Shopify Lane", city: "Sligo", country: "IE" }
  for (const [name, value] of Object.entries(typed)) await field(name).fill(value, PATIENCE)
  if (asTest) await page.locator('input[name="test"]').click(PATIENCE)
  if (webhooks !== "once") {
    await page.evaluate((v) => (document.querySelector('select[name="deliver"]').value = v), webhooks)
  }
  await shot("Shopify's checkout holds the line, the buyer's email and address", { full: true })
  await page.getByRole("button", { name: "pay" }).click(PATIENCE)
  await page.getByRole("link", { name: "Back to the storefront" }).waitFor(PATIENCE)
  const sent = await page.locator("body").innerText()
  must(webhooks === "late" ? sent.includes("orders/paid in") : /orders\/paid -> 200/.test(sent), `the double says: ${sent.match(/orders\/paid.*/)?.[0]}`)
  return lines[0]
}

/** The confirmation says what Shopify's order says. */
async function confirmation(page, title, email) {
  const text = await read(page, "order-complete-container")
  for (const want of [email, "Aoife Byrne", "7 Shopify Lane", "Sligo", title, "€"]) {
    must(text.toLowerCase().includes(want.toLowerCase()), `confirmation lacks ${want}`)
  }
  const method = await read(page, "shipping-method-summary")
  must(!/^Method\s*- /.test(method), "the delivery method has no name")
  await shot("The confirmation shows the order's own email, name, address, part and delivery", { full: true })
  return text.match(/(?:^|\n)Total\s*(€[\d.,]+)/)?.[1] ?? "no total"
}

/** After paying, the next visit starts with an empty basket. */
/** The account's row for the order of that part. */
async function row(page, title) {
  const found = page.locator('[data-testid="order-row"]').first()
  await until(async () => (await found.innerText(1000)).includes(title), `an order of ${title}`)
  return found
}

async function freshBasket(page) {
  await page.goto(`${BASE}/ie/cart`)
  await see(page, "empty-cart-message")
  await shot("The basket is empty after paying")
}

{
  const { page, close } = await visitor()
  let title, total
  await step("(a1) guest: home shows the double's catalogue, product opens", async () => {
    await page.goto(`${BASE}/ie`)
    await page.locator("footer").waitFor(PATIENCE)
    await shot("Home")
    await page.goto(`${BASE}/ie/store`)
    await see(page, "product-wrapper")
    await shot("The catalogue pulled from the Shopify store")
    await press(page, "product-wrapper")
    title = (await read(page, "product-title")).trim()
    await see(page, "add-product-button")
    await shot("A product with its price")
    return title
  })
  await step("(a2) guest: add to basket, basket, checkout button", async () => {
    title = await fill(page)
    await shot("The basket holds the part, with the checkout button", { full: true })
    return "basket holds the part"
  })
  await step("(a3) guest: Shopify's checkout has the line, and paying reports it", async () => payOnShopify(page, "guest@example.ie"))
  await step("(a4) guest: back to the shop, the confirmation is Shopify's order", async () => {
    await page.getByRole("link", { name: "Back to the storefront" }).click(PATIENCE)
    total = await confirmation(page, title, "guest@example.ie")
    return `email, name, address, part, delivery, total ${total}`
  })
  await step("(a5) guest: the next visit has a fresh basket", async () => {
    await freshBasket(page)
    return "empty"
  })
  await close()
}

await step("(a6) guest who does not come back: the next visit shows the order", async () => {
  const { page, close } = await visitor()
  const title = await fill(page)
  await payOnShopify(page, "guest@example.ie")
  await page.goto(`${BASE}/ie`)
  const total = await confirmation(page, title, "guest@example.ie")
  await freshBasket(page)
  await close()
  return `shown on the next visit (${total}), then an empty basket`
})

let token, mine, mineId
await step("(b) a signed-in shopper buys and finds the order under the account", async () => {
  const { page, close } = await visitor()
  token = await signIn(page, SHOPPERS[0])
  const { email } = person(SHOPPERS[0])
  const title = await fill(page)
  await payOnShopify(page, email, email)
  await page.getByRole("link", { name: "Back to the storefront" }).click(PATIENCE)
  const total = await confirmation(page, title, email)
  mine = new URL(page.url()).pathname.split("/")[3]
  mineId = (await (await ask(`/store/orders/${mine}`, token)).json()).order.id
  await page.goto(`${BASE}/ie/account`)
  await row(page, title)
  await shot("My orders lists the paid order", { full: true })
  await close()

  // Another browser, with no basket and no cart secret.
  const elsewhere = await visitor()
  await signIn(elsewhere.page, SHOPPERS[0])
  await (await row(elsewhere.page, title)).click(PATIENCE)
  await confirmation(elsewhere.page, title, email)
  await elsewhere.close()
  return `paid ${total}, listed, and opened from a second browser`
})

await step("(c) the policy links open the shop's own policy pages", async () => {
  const { page, close } = await visitor()
  await page.goto(`${BASE}/ie`)
  await page.locator('footer a[href*="/policies/"]').first().waitFor(PATIENCE)
  const hrefs = await page.evaluate(() =>
    [...document.querySelectorAll('footer a[href*="/policies/"]')].map((a) => a.getAttribute("href"))
  )
  must(hrefs.length === 4 && hrefs.every((h) => h.startsWith(`${CANONICAL}/policies/`)), `footer links ${hrefs}`)
  await page.evaluate(() => document.querySelector("footer").scrollIntoView())
  await shot("The footer's four policy links open the shop's own pages")
  await close()
  return hrefs.join(" ")
})

await step("(d) the shop has no password form", async () => {
  const { page, close } = await visitor()
  await page.goto(`${BASE}/ie/account`)
  await see(page, "sign-in-button")
  must((await has(page, 'input[type="password"], input[type="email"]')) === 0, "a credential field is shown")
  await shot("Signed out: one Sign in button and no password form")
  await close()
  return "one Sign in button, no email or password field"
})

await step("(e) a shopper's token is refused on staff routes", async () => {
  must(token, "no shopper token")
  const codes = []
  for (const path of ["/order", "/product", "/source/sources", "/store/current"]) {
    const res = await ask(path, token)
    must(res.status === 401 || res.status === 403, `${path} answered ${res.status}`)
    codes.push(`${path} ${res.status}`)
  }
  return codes.join(", ")
})

await step("(f) a second shopper cannot read the first one's order", async () => {
  must(token && mine, "no first order")
  const { page, close } = await visitor()
  const other = await signIn(page, SHOPPERS[1])
  await page.goto(`${BASE}/ie/order/${mine}/confirmed`)
  await page.getByText("Page not found").first().waitFor(PATIENCE)
  await shot("A second shopper opening the first one's order gets Page not found")
  await close()
  const res = await ask(`/store/orders/${mine}`, other)
  must(res.status === 404, `read answered ${res.status}`)
  const list = await (await ask("/store/orders", other)).json()
  must(Array.isArray(list.orders) && !list.orders.some((o) => o.id === mineId), "the order is in their list")
  const own = await ask(`/store/orders/${mine}`, token)
  must(own.status === 200, `the owner reads it: ${own.status}`)
  const anon = await ask("/store/orders")
  must(anon.status === 401, `a guest lists: ${anon.status}`)
  return "404 for them, not listed; 200 for its owner; 401 for a guest"
})

await step("(g) a Shopify test order is shown as a test", async () => {
  const { page, close } = await visitor()
  await signIn(page, SHOPPERS[1])
  const { email } = person(SHOPPERS[1])
  const title = await fill(page)
  await payOnShopify(page, email, email, { asTest: true })
  await page.getByRole("link", { name: "Back to the storefront" }).click(PATIENCE)
  await confirmation(page, title, email)
  await see(page, "test-order")
  await page.goto(`${BASE}/ie/account`)
  const newest = await read(page, "order-row")
  must(newest.startsWith("Test order"), `the list shows it as ${newest}`)
  await shot("My orders marks the test order", { full: true })
  await close()
  return "marked on the confirmation and in the list"
})

await step("(h) signing out returns the shop to signed out", async () => {
  const { page, close } = await visitor()
  await signIn(page, SHOPPERS[0])
  await press(page, "logout-button")
  // IAM ends its own session and sends the browser back to the shop.
  await until(async () => (await has(page, '[data-testid="logout-button"]')) === 0, "signed out")
  await at(page, (u) => u.startsWith(`${BASE}/`))
  await page.goto(`${BASE}/ie/account`)
  await see(page, "sign-in-button")
  await shot("After Log out the account page asks to sign in again")
  await close()
  return "signed out"
})

await step("(i) the Shopify admin frames the Hanzo app for this shop", async () => {
  const admin = await visitor()
  const { page, close } = admin
  await page.goto(`${SHOPIFY}/${SHOP}/admin/apps/hanzo`)
  await page.locator('iframe[title="app"]').waitFor(PATIENCE)
  const said = await framed(admin, "/source/shopify/app")
  must(!/invalid/i.test(said), `the app says: ${said.slice(0, 80)}`)
  await page.waitForTimeout(3000)
  await shot("The Shopify admin (test double) with the Hanzo app framed")
  await close()
  return "framed"
})

await step("(j) commerce answers its status", async () => {
  const { page, close } = await visitor()
  const res = await fetch(`${BASE}/v1/commerce/health`)
  await page.goto(`${BASE}/v1/commerce/health`)
  must(res.ok && (await page.locator("body").innerText()).includes('"ok"'), `health answered ${res.status}`)
  await shot("Commerce's status answer; its admin app is not served locally")
  await close()
  return `GET /v1/commerce/health ${res.status}`
})

/** The basket the server holds, as this browser asks for it. */
const basket = (page) =>
  page.evaluate(async (key) => {
    const id = localStorage.getItem("_hanzo_cart_id")
    const headers = { "x-publishable-api-key": key, "x-cart-token": localStorage.getItem("hanzo_commerce_cart_token") ?? "" }
    const res = await fetch(`/v1/commerce/store/carts/${id}`, { headers })
    return res.ok ? (await res.json()).cart : null
  }, KEY)

/** Pick an option of a native select, as a person would. */
const choose = (page, id, value) =>
  page.evaluate(
    ([testid, v]) => {
      const el = document.querySelector(`[data-testid="${testid}"] select, select[data-testid="${testid}"]`)
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value").set.call(el, v)
      el.dispatchEvent(new Event("change", { bubbles: true }))
    },
    [id, value]
  )

await step("(k) changing a quantity and removing a line follow the server's totals", async () => {
  const { page, close } = await visitor()
  const title = await fill(page)
  const one = await basket(page)
  await choose(page, "product-select-button", "3")
  const three = await until(async () => {
    const c = await basket(page)
    return c?.items?.[0]?.quantity === 3 && c
  }, "a quantity of three")
  must(Math.round(three.item_total * 100) === Math.round(one.item_total * 300), `totals ${one.item_total} then ${three.item_total}`)
  await until(async () => (await read(page, "product-row")).includes(three.item_total.toLocaleString("en-US", { minimumFractionDigits: 2 })), "the new line total on screen")
  await shot(`Three of the part: the server's line total ${three.item_total.toFixed(2)}`, { full: true })
  await page.locator('[data-testid="product-delete-button"] button, [data-testid="product-row"] button').first().click(PATIENCE)
  await see(page, "empty-cart-message")
  await shot("The line removed: an empty basket", { full: true })
  must((await basket(page)).items.length === 0, "the server still holds the line")
  await close()
  return `${title}: 1 to 3 to none, total ${one.item_total} to ${three.item_total}`
})

/** The double's variant of the basket's first line. */
async function doubleVariant(sku) {
  const shop = JSON.parse(readFileSync(process.env.SHOP_FILE, "utf8"))
  return shop.products.flatMap((p) => p.variants).find((v) => v.sku === sku)
}
const stock = (variant, n) => fetch(`${SHOPIFY}/${SHOP}/_double/stock?variant=${variant}&stock=${n}`, { method: "POST" })

await step("(l) a part that sold out meanwhile is refused at checkout by name", async () => {
  const { page, close } = await visitor()
  const title = await fill(page)
  const sku = (await basket(page)).items[0].variant_sku ?? (await basket(page)).items[0].variant?.sku
  const variant = await doubleVariant(sku)
  must(variant, `the shop file has no variant ${sku}`)
  await stock(variant.id, 0)
  try {
    await press(page, "checkout-button")
    await see(page, "checkout-error-message")
    const said = await read(page, "checkout-error-message")
    must(/sold out|not for sale|out of stock/i.test(said), `it says: ${said}`)
    must(said.includes(`${title}, `), `it does not name the part and finish: ${said}`)
    must((await page.evaluate("location.pathname")).endsWith("/checkout"), "the buyer was sent on")
    await shot("Checkout refused by name; the buyer stays in the shop", { full: true })
    return said
  } finally {
    await stock(variant.id, variant.stock)
    await close()
  }
})

await step("(m) a payment not yet reported waits, then shows the order", async () => {
  const { page, close } = await visitor()
  const title = await fill(page)
  await payOnShopify(page, "guest@example.ie", "", { webhooks: "late" })
  await page.getByRole("link", { name: "Back to the storefront" }).click(PATIENCE)
  await see(page, "order-pending")
  await shot("The payment is still being confirmed", { full: true })
  await see(page, "order-complete-container")
  await confirmation(page, title, "guest@example.ie")
  await close()
  return "waited, then the confirmation"
})

await step("(q) a shop not marked indexable is closed to search engines", async () => {
  const robots = await (await fetch(`${BASE}/robots.txt`)).text()
  must(robots === "User-agent: *\nDisallow: /\n", `robots.txt says ${JSON.stringify(robots)}`)
  const { page, close } = await visitor()
  for (const path of ["/ie", "/ie/cart"]) {
    await page.goto(`${BASE}${path}`)
    await page.locator("footer").waitFor(PATIENCE)
    const meta = await until(() => page.evaluate(() => document.querySelector('meta[name="robots"]')?.content), "a robots tag")
    must(meta.includes("noindex"), `${path} robots ${meta}`)
  }
  await shot("The shop's pages ask not to be indexed")
  await close()
  return "robots.txt: Disallow: /; pages noindex"
})

const shopFile = () => JSON.parse(readFileSync(process.env.SHOP_FILE, "utf8"))
const admin = () =>
  staff(process.env.CLOUD, "carbon/carbon-admin", { clientId: "carbon-admin", redirectUri: `${BASE}/auth/callback` })
const published = async () => (await (await ask("/store/products?limit=100")).json()).products

await step("(o1) the shop's admin brings the Shopify catalogue in", async () => {
  const as = await admin()
  const res = await as("/source/sources/shopify_carbon-district-local/reconcile", {})
  must(res.ok, `reconcile answered ${res.status}`)
  const want = shopFile().products.filter((p) => p.status !== "draft").length
  await until(async () => (await published()).length === want, `${want} published products`)
  return `POST /v1/commerce/source/sources/.../reconcile ${res.status}; ${want} products`
})

await step("(o2) search, paging, and a collection show the store's own parts", async () => {
  const { page, close } = await visitor()
  const parts = shopFile().products.filter((p) => p.status !== "draft")
  const draft = shopFile().products.find((p) => p.status === "draft")
  await page.goto(`${BASE}/ie/store`)
  await see(page, "product-wrapper")
  const first = await has(page, '[data-testid="product-wrapper"]')
  await shot(`The shop's first page of ${parts.length} parts, with pictures`, { full: true })
  await page.goto(`${BASE}/ie/store?page=2`)
  await see(page, "product-wrapper")
  await shot("The second page", { full: true })
  const second = await has(page, '[data-testid="product-wrapper"]')
  must(first + second === parts.length, `pages hold ${first} and ${second} of ${parts.length}`)
  await page.goto(`${BASE}/ie/store?q=${encodeURIComponent(draft.title)}`)
  await until(async () => (await page.locator("body").innerText()).length > 100, "results")
  await page.waitForTimeout(1500)
  must(!(await page.locator("main").innerText()).includes(draft.title) || (await has(page, '[data-testid="product-wrapper"]')) === 0, "the draft is listed")
  await shot("A search for the unpublished part finds no product")
  const wanted = parts.at(-1)
  await page.goto(`${BASE}/ie/store?q=${encodeURIComponent(wanted.title)}`)
  await until(async () => (await read(page, "product-title")) === wanted.title, "the part searched for")
  await shot(`A search finds ${wanted.title}`, { full: true })
  const collection = shopFile().collections[0]
  await page.goto(`${BASE}/ie/collections/${collection.handle}`)
  await see(page, "product-wrapper")
  const held = await has(page, '[data-testid="product-wrapper"]')
  const want = parts.filter((p) => collection.products.includes(p.id)).length
  await shot(`The ${collection.title} collection`, { full: true })
  must(held === want, `collection shows ${held} of ${want}`)
  await close()
  return `pages ${first}+${second}, draft absent, collection of ${held}`
})

await step("(o3) a part with finishes: picking one changes the price, a sold-out one cannot be added", async () => {
  const { page, close } = await visitor()
  const two = shopFile().products.find((p) => p.variants.length > 1 && p.variants.every((v) => v.stock > 0))
  await page.goto(`${BASE}/ie/products/${two.handle}`)
  await see(page, "add-product-button")
  // Both finishes are still offered, after the sales this journey made.
  must((await has(page, '[data-testid="option-button"][data-state="unavailable"]')) === 0, "a finish stopped being offered")
  await shot("A part with two finishes and pictures")
  must((await has(page, '[data-testid="option-button"]')) > 0, "no finish can be chosen: the part has two variants and no options")
  await pick(page, "Matte")
  const price = Number(two.variants[1].price).toFixed(2)
  await until(async () => (await read(page, "product-price")).includes(price), `the price ${price}`)
  await shot(`The second finish at its own price ${price}`)
  const gone = shopFile().products.find((p) => p.variants.some((v) => v.stock === 0))
  await page.goto(`${BASE}/ie/products/${gone.handle}`)
  await pick(page, "Matte")
  await until(() => page.evaluate(() => document.querySelector('[data-testid="add-product-button"]').disabled), "a disabled button")
  await shot("The sold-out finish cannot be added")
  await close()
  return `picked at ${price}; sold-out finish disabled`
})

await step("(n) a discount code made in Shopify is taken in the basket", async () => {
  const { page, close } = await visitor()
  await fill(page)
  const before = (await basket(page)).total
  await press(page, "add-discount-button")
  await page.getByTestId("discount-input").first().fill("SAVE10", PATIENCE)
  await press(page, "discount-apply-button")
  await see(page, "shopify-estimate")
  const after = await basket(page)
  const said = await read(page, "shopify-estimate")
  await shot("SAVE10 with Shopify's estimate beside an unchanged basket total", { full: true })
  must(after.total === before, "the basket total moved: Shopify sets the price")
  must(after.promotions.some((p) => p.code === "SAVE10" && p.applicable === true), "Shopify did not say the code applies")
  const off = (before * 0.1).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })
  must(said.includes(off), `the estimate says ${said.replace(/\s+/g, " ")}, not ${off} off`)
  must(!(await read(page, "discount-row")).includes("()"), "a code with empty brackets")
  await close()
  return `estimate takes ${off} off ${before}; the basket total is unchanged`
})

await step("(p) another country keeps the store's currency and prices", async () => {
  const { page, close } = await visitor()
  await page.goto(`${BASE}/de/store`)
  await see(page, "product-wrapper")
  const text = await page.locator("main").innerText()
  must(text.includes("€"), "no euro prices")
  await shot("The German address of the shop: euro prices")
  await close()
  return "/de lists euro prices; no market pricing is passed"
})

await step("(r) the garage takes a car and the shop shows what fits it", async () => {
  const as = await admin()
  const car = { make: "BMW", model: "3 Series", generation: "F30", yearFrom: 2012, yearTo: 2019 }
  const made = await as("/vehicle", car)
  must(made.status === 201 || made.status === 409, `vehicle answered ${made.status}`)
  const cars = await (await as("/vehicle?make=BMW&model=3%20Series")).json()
  const vehicle = (cars.items ?? cars.vehicles ?? cars.models ?? cars)[0]
  const part = (await published())[0]
  const fits = await as("/fitment", {
    productId: part.id,
    vehicleId: vehicle.id,
    verdict: "verified",
    evidence: [{ kind: "supplier_spec", source: "local test fixture" }],
  })
  must(fits.status === 201 || fits.status === 409, `fitment answered ${fits.status}: ${await fits.text()}`)
  const { page, close } = await visitor()
  await page.goto(`${BASE}/ie/garage`)
  for (const [at, value] of [["make", "BMW"], ["model", "3 Series"], ["generation", "F30"], ["year", "2015"]]) {
    await see(page, `picker-${at}`)
    await until(() => page.evaluate(([t, v]) => {
      const el = document.querySelector(`[data-testid="picker-${t}"]`)
      const found = [...el.options].find((o) => o.text.trim() === v)
      if (!found) return false
      Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value").set.call(el, found.value)
      el.dispatchEvent(new Event("change", { bubbles: true }))
      return true
    }, [at, value]), `${at} ${value}`)
  }
  await shot("The vehicle picker with the car chosen")
  await press(page, "picker-add")
  await see(page, "garage-item")
  await shot("The car in the garage", { full: true })
  await page.goto(`${BASE}/ie/products/${part.handle}`)
  await see(page, "product-fitment")
  await until(async () => (await read(page, "product-fitment")).includes("F30"), "the verdict for this car")
  await shot("The part's fitment for this car", { full: true })
  await close()
  return `car created ${made.status}, fitment ${fits.status}`
})

await step("(s) the collections menu works from the keyboard", async () => {
  // The menu is the desktop header's; a phone has the side menu.
  if (VIEWPORT === "mobile") return "not on a phone: the header has no collections menu there"
  const seen = await visitor()
  const { page, close } = seen
  const links = [...(await (await ask("/store/collections")).json()).collections.map((c) => c.title), "Shop all"]
  await page.goto(`${BASE}/ie`)
  await see(page, "mega-menu-button")
  const focused = () => page.evaluate(() => document.activeElement?.textContent)
  const onButton = () => page.evaluate(() => document.activeElement?.dataset.testid === "mega-menu-button")
  const open = () => page.evaluate(() => document.querySelector('[data-testid="mega-menu-button"]').getAttribute("aria-expanded"))
  const press = async (name, test, what) => {
    await key(seen, name)
    await until(test, what, { timeout: 5000 })
  }
  await press("Tab", async () => (await focused()) === "Skip to content", "the skip link first")
  await press("Tab", onButton, "the menu button second")
  must((await open()) === "false", "the menu starts open")
  await press("Enter", async () => (await open()) === "true", "Enter opens")
  await press("Escape", async () => (await open()) === "false" && (await onButton()), "Escape closes, focus returns")
  await press("ArrowDown", async () => (await focused()) === links[0], "ArrowDown opens on the first collection")
  await shot("The collections menu, open from the keyboard")
  for (const link of links.slice(1)) await press("ArrowDown", async () => (await focused()) === link, `ArrowDown reaches ${link}`)
  await press("ArrowDown", async () => (await focused()) === links[0], "ArrowDown wraps to the first")
  await press("ArrowUp", async () => (await focused()) === links.at(-1), "ArrowUp wraps to the last")
  await press("Escape", async () => (await open()) === "false" && (await onButton()), "Escape from the panel returns focus")
  await close()
  return `${links.length} links walked and wrapped; Escape returns focus`
})

await browser.close()
proof.write()
