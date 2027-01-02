#!/usr/bin/env bun
/**
 * Product-page fitment against a RUNNING store (BASE=http://127.0.0.1:8011,
 * backed by e2e/stub.mjs with HANZO_COMMERCE_STOREFRONT_TOKEN=stub-token): the
 * verdict for the car in the garage (per option chosen), how it is known, the
 * cars it fits and is excluded from, and the comparison with other parts that
 * fit the same car. The merchant's sources, notes and staff never reach the
 * page. Exits 1 on any failure.
 */
import { chromium } from "./browser-harness.ts"

const BASE = process.env.BASE || "http://127.0.0.1:8011"
const SPORT = {
  id: "examplar.series-3.g80.saloon.sport.sport-bumper",
  label: "Examplar Series 3 G80 Saloon Sport Sport bumper",
  year: 2022,
}
const BASE_CAR = {
  id: "examplar.series-3.g80.saloon.base",
  label: "Examplar Series 3 G80 Saloon Base",
  year: 2021,
}
// What the stub records but a shopper must never see.
const PRIVATE = ["internal-source", "internal note text", "staff@example.test"]

const br = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
try {
const out = []
const ok = (n, c) => {
  out.push((c ? "PASS " : "FAIL ") + n)
  if (!c) process.exitCode = 1
}
let leaks = 0

/** A page as a visitor with `car` in the garage (or none) sees it. */
async function visit(path, car, width = 1280) {
  const ctx = await br.newContext({ viewport: { width, height: 900 } })
  if (car) {
    const value = encodeURIComponent(JSON.stringify({ vehicles: [car], active: car.id }))
    await ctx.addCookies([{ name: "_hanzo_garage", value, url: BASE }])
  }
  const p = await ctx.newPage()
  const res = await p.goto(`${BASE}${path}`, { waitUntil: "load" })
  const raw = (await res.text()) + (await p.content())
  leaks += PRIVATE.filter((s) => raw.includes(s)).length
  // Streamed sections can sit in the DOM twice (hidden, then swapped in): only
  // what a person can see counts.
  const seen = (id) => p.locator(`[data-testid="${id}"]:visible`)
  await seen("product-fitment").first().waitFor()
  const text = async (id) => ((await seen(id).count()) ? seen(id).first().innerText() : "")
  const verdict = async () => (await seen("fitment-yours").count()) ? seen("fitment-yours").first().getAttribute("data-verdict") : null
  return { p, ctx, seen, text, verdict }
}

{
  const v = await visit("/us/products/sample-1", null)
  ok("with no car, it asks for one", (await v.seen("fitment-add-vehicle").count()) === 1 && (await v.verdict()) === null)
  ok("it lists every car it fits", (await v.text("fitment-fits")).includes(SPORT.label))
  ok("and every car it is excluded from", (await v.text("fitment-excluded")).includes(BASE_CAR.label))
  ok("with no car there is nothing to compare", (await v.seen("fitment-compare").count()) === 0)
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-1", SPORT)
  ok("a verified fit says so for your car", (await v.verdict()) === "verified" && /Fits your Examplar Series 3 G80 Saloon Sport/.test(await v.text("fitment-yours")))
  ok("how it is known: verifying evidence only", (await v.text("fitment-evidence")) === "How we know: Test-fit photos, Manufacturer fitment specification")
  ok("a fit offers no detour", (await v.seen("fitment-parts-link").count()) === 0)
  await v.seen("fitment-compare").first().waitFor()
  const fit = await v.seen("fitment-compare-fit").allInnerTexts()
  ok("the comparison sets this part beside others that fit", fit.length >= 2 && fit[0] === "Verified fit")
  ok("each other part carries its own verdict", fit.slice(1).every((t) => /^(Verified fit|Fits with conditions)/.test(t)))
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-2", SPORT)
  ok("a conditional fit says so, with its conditions", (await v.verdict()) === "conditional" && /03\/2021/.test(await v.text("fitment-conditions")))
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-1", BASE_CAR)
  ok("an excluded car is told plainly", (await v.verdict()) === "incompatible" && /Does not fit your Examplar Series 3 G80 Saloon Base/.test(await v.text("fitment-yours")))
  ok("an exclusion claims no evidence", (await v.seen("fitment-evidence").count()) === 0)
  const href = await v.seen("fitment-parts-link").first().getAttribute("href")
  ok("and is pointed at parts that fit it", new URL(href, BASE).searchParams.get("vehicle") === BASE_CAR.id)
  await v.seen("fitment-compare").first().waitFor()
  ok("the comparison never says this part fits when it does not", /^Compare with parts that fit your/.test(await v.text("fitment-compare")) && (await v.seen("fitment-compare-fit").allInnerTexts())[0] === "Does not fit")
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-7", SPORT)
  ok("with no option chosen, options that differ are named", (await v.verdict()) === "by-option")
  ok("each with its own verdict, never the product row's", (await v.seen("fitment-yours-option").allInnerTexts()).join("|") === "One Size: fits with conditions (Needs the extended clip kit.)|Left-hand drive: does not fit")
  await v.seen("fitment-compare").first().waitFor()
  ok("the comparison says it depends on the option", /^Depends on the option/.test((await v.seen("fitment-compare-fit").allInnerTexts())[0]))
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-7?v_id=var_7_lhd", SPORT)
  ok("the chosen option's own verdict answers", (await v.verdict()) === "incompatible")
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-7?v_id=var_7", SPORT)
  ok("another option, its own conditions", (await v.verdict()) === "conditional" && (await v.text("fitment-conditions")) === "Needs the extended clip kit.")
  ok("with only that option's evidence", (await v.text("fitment-evidence")) === "How we know: Manufacturer fitment specification")
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-3", SPORT)
  ok("an unknown fit is not confirmed, never a fit", (await v.verdict()) === "unknown" && (await v.seen("fitment-evidence").count()) === 0)
  ok("a part with no fit and no exclusion says none is recorded", (await v.seen("fitment-none").count()) === 1)
  await v.ctx.close()
}
{
  const v = await visit("/us/products/sample-1", SPORT, 375)
  const scroll = v.seen("fitment-compare-scroll").first()
  await scroll.waitFor()
  const m = await scroll.evaluate((e) => ({
    wide: e.scrollWidth > e.clientWidth,
    focusable: e.tabIndex === 0,
    sticky: getComputedStyle(e.querySelector("tbody th")).position === "sticky",
    page: document.documentElement.scrollWidth <= window.innerWidth,
  }))
  ok("on a phone the comparison scrolls in place, not the page", m.wide && m.page)
  ok("by keyboard too, with the row names kept in view", m.focusable && m.sticky)
  await v.ctx.close()
}
ok("no source, note or staff name reaches the page", leaks === 0)

console.log(out.join("\n"))
} finally {
  await br.close()
}
