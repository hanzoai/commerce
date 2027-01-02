#!/usr/bin/env bun
/**
 * Vehicle-aware search against a BUILT store served by `hanzo serve out`
 * (BASE=http://127.0.0.1:3410; built with HANZO_COMMERCE_API_URL pointing at
 * e2e/stub.mjs and HANZO_COMMERCE_STOREFRONT_TOKEN=stub-token; the stub is a
 * fixture, its vehicles and parts are not real). SHOTS=<dir> also writes
 * screenshots at 1280 and 375 wide. A catalogue that does not answer is said,
 * never drawn as an empty one.
 * a chassis code in the search offers the real vehicles it names and never
 * applies one on its own; choosing one (by keyboard) scopes the list to the
 * eligible parts with the rest of the search kept; every card carries its
 * verdict; a vehicle with no fits and an unknown vehicle say so. Exits 1 on
 * any failure.
 */
import { chromium } from "./browser-harness.ts"

const BASE = process.env.BASE || "http://127.0.0.1:3410"
const SPORT = "examplar.series-3.g80.saloon.sport.sport-bumper"
const br = await chromium.launch({
  executablePath: process.env.CHROMIUM_PATH,
  channel: process.env.PW_CHANNEL,
})
try {
const p = await br.newPage({ viewport: { width: 1280, height: 900 } })
const out = []
const ok = (n, c) => {
  out.push((c ? "PASS " : "FAIL ") + n)
  if (!c) process.exitCode = 1
}
const go = (path) => p.goto(`${BASE}${path}`, { waitUntil: "load" })
// Only what a person can see counts.
const seen = (id) => p.locator(`[data-testid="${id}"]:visible`)
const texts = (id) => seen(id).allInnerTexts()

await go("/us/store?q=G80%20brake")
await seen("no-results").first().waitFor()
const offered = await texts("vehicle-suggestion")
ok("a chassis code offers every vehicle of that chassis", offered.length === 2 && offered.every((t) => /G80/.test(t)))
ok("nothing is applied on its own", (await seen("vehicle-scope").count()) === 0)
ok("the product-name search still ran on the whole query", /match "G80 brake"/.test(await seen("no-results").first().innerText()))

const sport = seen("vehicle-suggestion").filter({ hasText: "Sport" }).first()
await sport.focus()
await p.keyboard.press("Enter")
await p.waitForURL(/vehicle=/)
const url = new URL(p.url())
ok("Enter on a vehicle scopes the list to it", url.searchParams.get("vehicle") === SPORT)
ok("the rest of the search is kept", url.searchParams.get("q") === "brake")
await seen("vehicle-scope").first().waitFor()
ok("the scope names the vehicle", /Examplar Series 3 G80 Saloon Sport/.test(await seen("vehicle-scope").first().innerText()))
ok("only eligible parts that match are listed", (await texts("product-title")).sort().join("|") === "Brake Pad Set 1|Brake Pad Set 7")
ok("each card says its verdict", (await texts("fit-label")).sort().join("|") === "Fits with conditions|Verified fit")

await go(`/us/store?vehicle=${SPORT}`)
await seen("products-list").first().waitFor()
const titles = await texts("product-title")
ok("the eligible set only: no unknown, no part the catalogue lacks", titles.length === 4 && !titles.some((t) => /Wheel Spacer 3/.test(t)))
ok("a part that fits in none of its options is not offered", !titles.includes("Wheel Spacer 9"))
const labels = await texts("fit-label")
ok("a conditional fit is said as such, with its conditions", labels.includes("Fits with conditions") && (await texts("fit-conditions")).some((t) => /03\/2021/.test(t)))
const options = await texts("fit-options")
ok("a fit that leaves an option out names it", options.includes("Not confirmed to fit: Left-hand drive"))
const card = (title) => p.locator('[data-testid="products-list"]:visible li').filter({ has: p.getByText(title, { exact: true }) }).first()
ok("a variant-only fit names the options it covers", /Fits: One Size/.test(await card("Coilover Kit 4").innerText()))
const seven = await card("Brake Pad Set 7").innerText()
ok("a product verdict no option takes is not the headline", /Fits with conditions/.test(seven) && !/Verified fit/.test(seven) && /Fits: One Size/.test(seven))
ok("a fitted part the catalogue lacks is counted, not hidden", /1 part with a fitment record is not in this catalogue/.test(await seen("vehicle-unmatched").first().innerText()))
await seen("vehicle-scope-unconfirmed").first().click()
await p.waitForURL(/unconfirmed=1/)
await seen("fit-label").filter({ hasText: "Fit not confirmed" }).first().waitFor()
ok("unconfirmed parts can be shown, labelled", (await texts("fit-label")).includes("Fit not confirmed") && (await texts("product-title")).length === 5)
await seen("vehicle-scope-clear").first().click()
await p.waitForURL((u) => !u.searchParams.has("vehicle"))
await seen("products-list").first().waitFor()
await p.waitForFunction(() => !document.querySelector('[data-testid="vehicle-scope"]'))
ok("the scope can be left", (await seen("product-title").count()) === 12)

await go("/us/store?vehicle=examplar.series-3.f30")
ok("a vehicle with no fits says so", (await seen("vehicle-no-parts").count()) === 1)
await go("/us/store?vehicle=examplar.nope.x1")
ok("an unknown vehicle says so", /not in the catalogue/.test(await seen("vehicle-unavailable").first().innerText()))
await go("/us/store?q=g80%20sport%20exhaust")
await seen("vehicle-suggestions").first().waitFor()
ok("version words rank but drop no vehicle", (await texts("vehicle-suggestion")).length === 2)
ok("and stay in the search", new URL(await seen("vehicle-suggestion").first().getAttribute("href"), BASE).searchParams.get("q") === "sport exhaust")
await go("/us/store?q=carbon%20mirror")
ok("a search naming no vehicle offers none", (await seen("vehicle-suggestions").count()) === 0)

// A catalogue that does not answer is an error the shopper can retry, never an
// empty list: the plain list, and a vehicle's parts.
const failing = (re) => p.route(re, (r) => r.fulfill({ status: 500, body: "{}" }))
await failing(/\/store\/products/)
await go("/us/store")
await seen("products-error").first().waitFor()
ok("a plain list that fails is an error, not an empty catalogue", (await seen("no-results").count()) === 0 && /not an empty catalogue/.test(await seen("products-error").first().innerText()))
await go(`/us/store?vehicle=${SPORT}`)
await seen("vehicle-unavailable").first().waitFor()
ok("a vehicle's parts that fail to load say so", (await seen("no-results").count()) === 0 && /could not be loaded/.test(await seen("vehicle-unavailable").first().innerText()))
await p.unroute(/\/store\/products/)
await seen("vehicle-scope-clear").first().click()
await seen("products-list").first().waitFor()
ok("and the list returns once the catalogue answers", (await seen("product-title").count()) === 12)

if (process.env.SHOTS) {
  const shot = async (name, path, ready, fail) => {
    for (const w of [1280, 375]) {
      await p.setViewportSize({ width: w, height: 900 })
      if (fail) await failing(/\/store\/products/)
      await go(path)
      await seen(ready).first().waitFor()
      await p.screenshot({ path: `${process.env.SHOTS}/${w}-${name}.png`, fullPage: true })
      if (fail) await p.unroute(/\/store\/products/)
    }
  }
  await shot("catalogue-no-vehicle", "/us/store", "products-list")
  await shot("catalogue-vehicle-eligible-first", `/us/store?vehicle=${SPORT}`, "fit-label")
  await shot("api-failure", "/us/store", "products-error", true)
}

console.log(out.join("\n"))
} finally {
  await br.close()
}
