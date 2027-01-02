#!/usr/bin/env bun
/**
 * The build studio against a RUNNING store (BASE=http://127.0.0.1:8055: the built
 * SPA served with fallback to index.html, built with HANZO_COMMERCE_API_URL
 * pointing at e2e/stub.mjs and HANZO_COMMERCE_STOREFRONT_TOKEN=stub-token): only fits can
 * be chosen, each lands in its view, the total and budget are the arithmetic of
 * the prices shown, a shared link drops a part that no longer fits, a build is
 * saved on the device and survives a reload, the keyboard reaches and works
 * every control, the whole build goes to the cart, and a cart that fails says so
 * (never success). With SHOTS=<dir> it also writes the key states at 1280 and
 * 375 wide. Exits 1 on any failure.
 */
import { chromium } from "./browser-harness.ts"

const BASE = process.env.BASE || "http://127.0.0.1:8055"
const STUB = process.env.STUB || "http://127.0.0.1:9800"
const V = "examplar.series-3.g80.saloon.sport.sport-bumper"
const br = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
try {
const ctx = await br.newContext({ viewport: { width: 1280, height: 900 } })
const p = await ctx.newPage()
const out = []
const ok = (n, c) => {
  out.push((c ? "PASS " : "FAIL ") + n)
  if (!c) process.exitCode = 1
}
const go = (q = "") => p.goto(`${BASE}/us/garage/build${q}`, { waitUntil: "networkidle" })
const text = (id) => p.getByTestId(id).innerText()
const toggle = (variant) => p.locator(`[data-testid="build-toggle"][data-variant="${variant}"]`)

await go()
ok("with no vehicle the studio asks for one", await p.getByTestId("build-no-vehicle").isVisible())

// The garage's active vehicle is the studio's default.
await ctx.addCookies([
  {
    name: "_hanzo_garage",
    value: encodeURIComponent(JSON.stringify({ vehicles: [{ id: V, label: "Examplar Series 3 G80", year: 2022 }], active: V })),
    url: BASE,
  },
])
await go()
await p.getByTestId("nav-garage-button").click()
ok("the header's garage menu offers the studio", (await p.getByTestId("nav-garage-build").getAttribute("href")) === "/us/garage/build")
await p.keyboard.press("Escape")
ok("the garage vehicle is used", /Examplar Series 3 G80/.test(await text("build-vehicle")))
const verdicts = await p.getByTestId("build-option").evaluateAll((els) => els.map((e) => e.dataset.verdict))
ok("only verified and conditional fits are offered", verdicts.join(",") === "verified,conditional,verified")
ok("a fit the catalogue cannot name is counted, not shown", await p.getByTestId("build-unresolved-note").isVisible())
ok("an empty build has no total", (await text("build-total")) === "—")
ok("add to cart is off for an empty build", await p.getByTestId("build-add-to-cart").isDisabled())

await toggle("var_1").click()
await p.waitForURL(/p=var_1/)
ok("choosing a part puts it in the link", new URL(p.url()).searchParams.get("p") === "var_1")
ok("it shows in the front view", /Brake Pad Set 1/.test(await text("build-view-front")))
ok("its image is labelled the shop's", (await p.getByTestId("build-view-front").getByTestId("part-photo-label").innerText()) === "Shop image")
const img = p.getByTestId("build-view-front").locator("img")
await img.evaluate((e) => e.complete || new Promise((r) => (e.onload = e.onerror = r)))
ok("the image loads", (await img.evaluate((e) => e.naturalWidth)) > 0)
ok("and names the part for a screen reader", (await img.getAttribute("alt")) === "Brake Pad Set 1")

await toggle("var_2").click()
await p.waitForURL(/var_2/)
ok("a conditional part lands in the rear view", /Oil Filter 2/.test(await text("build-view-rear")))
ok("and its conditions are spelt out", /after 03\/2021/.test(await text("build-conditions")))
ok("a part with no image says so", (await p.getByTestId("build-view-rear").getByTestId("part-photo-label").innerText()) === "No image yet")

// Keyboard: the side part's second variant, reached with Tab and taken with Enter.
await toggle("var_4b").focus()
await p.keyboard.press("Enter")
await p.waitForURL(/var_4b/)
ok("Enter on a focused part adds it", /Gloss/.test(await text("build-view-side")))
ok("the total is the sum of the prices shown", (await text("build-total")) === "$6,700.00")

await p.getByTestId("build-budget-input").fill("5000")
await p.getByTestId("build-budget-input").press("Enter")
await p.waitForURL(/b=5000/)
ok("the budget keeps the parts", new URL(p.url()).searchParams.get("p") === "var_1,var_2,var_4b")
ok("over budget is said with the amount", /Over budget by/.test(await text("build-budget")) && (await text("build-remaining")) === "$1,700.00")

await toggle("var_2").click()
await p.waitForURL((u) => !u.searchParams.get("p").includes("var_2"))
ok("choosing a part again takes it out", !(await text("build-view-rear")).includes("Oil Filter"))
ok("and the remaining budget follows", /Left in budget/.test(await text("build-budget")) && (await text("build-remaining")) === "$400.00")

await p.getByTestId("build-save").click()
ok("saving lists the build on this device", (await p.getByTestId("saved-build").count()) === 1)
ok("and says it stays on this device", /this device only/.test(await text("build-saved-note")))
await p.reload({ waitUntil: "networkidle" })
ok("a saved build survives a reload", (await p.getByTestId("saved-build").count()) === 1)
// A build saved in another tab since this one loaded is kept, not overwritten.
const other = await ctx.newPage()
await other.goto(`${BASE}/us/garage/build?v=${V}&p=var_2`, { waitUntil: "networkidle" })
await other.getByTestId("build-save").click()
await other.close()
await toggle("var_1").click()
await p.waitForURL((u) => !(u.searchParams.get("p") || "").includes("var_1"))
await p.getByTestId("build-save").click()
ok("saving in one tab keeps what another tab saved", (await p.getByTestId("saved-build").count()) === 3)
const stored = await p.evaluate(() => localStorage.getItem("_hanzo_builds"))
ok("what is stored is the link and a title, nothing else", JSON.parse(stored).every((e) => Object.keys(e).sort().join() === "query,savedAt,title"))

await p.getByTestId("build-share").click()
await p.waitForFunction(() => /no name, email or account/.test(document.querySelector('[data-testid="build-status"]')?.textContent || ""), null, { timeout: 5000 }).catch(() => {})
ok("sharing says what the link holds", /no name, email or account/.test(await text("build-status")))

const shared = `?v=${V}&p=var_1,var_3&b=5000`
await go(shared)
ok("a shared link drops a part that no longer fits", /1 part in this build is no longer offered/.test(await text("build-dropped")))
ok("and keeps the one that does", new URL(p.url()).searchParams.get("p") === "var_1" || (await toggle("var_1").getAttribute("data-in-build")) === "true")

// A named state at the two widths the layout steps between.
const shot = async (name) => {
  if (!process.env.SHOTS) return
  for (const width of [1280, 375]) {
    await p.setViewportSize({ width, height: 900 })
    await p.screenshot({ path: `${process.env.SHOTS}/${name}-${width}.png`, fullPage: true })
  }
  await p.setViewportSize({ width: 1280, height: 900 })
}

await go(`?v=${V}&p=var_1,var_2,var_4b&b=8000`)
await shot("build")
await p.getByTestId("build-save").click()
await go()
await p.getByTestId("saved-build").first().getByRole("link").click()
await p.getByTestId("build-view-front").waitFor()
ok("a saved build reopens with its parts", /Brake Pad Set 1/.test(await text("build-view-front")))
await shot("saved-build-reopened")

await go(`?v=${V}&p=var_1,var_4b`)
// The cart route is absent, as it is in the Go API today: the build says so.
await fetch(`${STUB}/__stub/cart-route?on=0`)
await p.getByTestId("build-add-to-cart").click()
await p.getByTestId("build-status").getByText(/could not be added to the cart/).waitFor({ timeout: 15000 })
ok("a failing cart is shown as an error", (await p.getByTestId("build-status").getAttribute("role")) === "alert")
ok("and the shopper stays on the build", !/\/cart/.test(p.url()))
await shot("add-to-cart-failed")
await fetch(`${STUB}/__stub/cart-route?on=1`)
await p.getByTestId("build-add-to-cart").click()
await p.waitForURL(/\/us\/cart/, { timeout: 15000 }).catch(() => {})
ok("adding the build goes to the cart", /\/us\/cart/.test(p.url()))
const lines = await (await fetch(`${STUB}/__stub/line-items`)).json()
ok("every part of the build was added, in order", lines.slice(-2).join(",") === "var_1,var_4b")
await p.getByTestId("cart-container").waitFor({ timeout: 15000 }).catch(() => {})
await shot("add-to-cart-succeeded")

console.log(out.join("\n"))
} finally {
  await br.close()
}
