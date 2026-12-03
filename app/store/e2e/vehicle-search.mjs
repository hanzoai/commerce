#!/usr/bin/env node
/**
 * Vehicle-aware search against a RUNNING store (BASE=http://127.0.0.1:8011,
 * backed by e2e/stub.mjs with HANZO_COMMERCE_STOREFRONT_TOKEN=stub-token):
 * a chassis code in the search offers the real vehicles it names and never
 * applies one on its own; choosing one (by keyboard) scopes the list to the
 * eligible parts with the rest of the search kept; every card carries its
 * verdict; a vehicle with no fits and an unknown vehicle say so. Exits 1 on
 * any failure.
 */
import { chromium } from "@playwright/test"

const BASE = process.env.BASE || "http://127.0.0.1:8011"
const SPORT = "examplar.series-3.g80.saloon.sport.sport-bumper"
const br = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
const p = await br.newPage({ viewport: { width: 1280, height: 900 } })
const out = []
const ok = (n, c) => {
  out.push((c ? "PASS " : "FAIL ") + n)
  if (!c) process.exitCode = 1
}
const go = (path) => p.goto(`${BASE}${path}`, { waitUntil: "load" })
const texts = (id) => p.getByTestId(id).allInnerTexts()

await go("/us/store?q=G80%20brake")
await p.getByTestId("no-results").waitFor()
const offered = await texts("vehicle-suggestion")
ok("a chassis code offers every vehicle of that chassis", offered.length === 2 && offered.every((t) => /G80/.test(t)))
ok("nothing is applied on its own", (await p.getByTestId("vehicle-scope").count()) === 0)
ok("the product-name search still ran on the whole query", /match "G80 brake"/.test(await p.getByTestId("no-results").innerText()))

const sport = p.getByTestId("vehicle-suggestion").filter({ hasText: "Sport" })
await sport.focus()
await p.keyboard.press("Enter")
await p.waitForURL(/vehicle=/)
const url = new URL(p.url())
ok("Enter on a vehicle scopes the list to it", url.searchParams.get("vehicle") === SPORT)
ok("the rest of the search is kept", url.searchParams.get("q") === "brake")
await p.getByTestId("vehicle-scope").waitFor()
ok("the scope names the vehicle", /Examplar Series 3 G80 Saloon Sport/.test(await p.getByTestId("vehicle-scope").innerText()))
ok("only eligible parts that match are listed", (await texts("product-title")).sort().join("|") === "Brake Pad Set 1|Brake Pad Set 7")
ok("each card says its verdict", (await texts("fit-label")).join("|") === "Verified fit|Verified fit")

await go(`/us/store?vehicle=${SPORT}`)
await p.getByTestId("products-list").waitFor()
const titles = await texts("product-title")
ok("the eligible set only: no unknown, no part the catalogue lacks", titles.length === 4 && !titles.some((t) => /Wheel Spacer 3/.test(t)))
const labels = await texts("fit-label")
ok("a conditional fit is said as such, with its conditions", labels.includes("Fits with conditions") && (await texts("fit-conditions")).some((t) => /03\/2021/.test(t)))
const options = await texts("fit-options")
ok("a fit that leaves an option out names it", options.includes("Does not fit: Left-hand drive"))
ok("a variant-only fit names the options it covers", options.includes("Fits: One Size"))
ok("an option whose own verdict is weaker is named with it", options.includes("One Size: fits with conditions (Needs the extended clip kit.)"))
ok("a fitted part the catalogue lacks is counted, not hidden", /1 part with a fitment record is not in this catalogue/.test(await p.getByTestId("vehicle-unmatched").innerText()))
await p.getByTestId("vehicle-scope-unconfirmed").click()
await p.waitForURL(/unconfirmed=1/)
await p.getByTestId("vehicle-scope").waitFor()
ok("unconfirmed parts can be shown, labelled", (await texts("fit-label")).includes("Fit not confirmed") && (await texts("product-title")).length === 5)
await p.getByTestId("vehicle-scope-clear").click()
await p.waitForURL((u) => !u.searchParams.has("vehicle"))
ok("the scope can be left", (await p.getByTestId("product-title").count()) === 12)

await go("/us/store?vehicle=examplar.series-3.f30")
ok("a vehicle with no fits says so", (await p.getByTestId("vehicle-no-parts").count()) === 1)
await go("/us/store?vehicle=examplar.nope.x1")
ok("an unknown vehicle says so", /not in the catalogue/.test(await p.getByTestId("vehicle-unavailable").innerText()))
await go("/us/store?q=g80%20sport%20exhaust")
await p.getByTestId("vehicle-suggestions").waitFor()
ok("version words rank but drop no vehicle", (await texts("vehicle-suggestion")).length === 2)
ok("and stay in the search", new URL(await p.getByTestId("vehicle-suggestion").first().getAttribute("href"), BASE).searchParams.get("q") === "sport exhaust")
await go("/us/store?q=carbon%20mirror")
ok("a search naming no vehicle offers none", (await p.getByTestId("vehicle-suggestions").count()) === 0)

console.log(out.join("\n"))
await br.close()
