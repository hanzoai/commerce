/**
 * Fitment is a shop's declaration: with a car book every way in is there, with
 * none there is no trace of it. Real Chrome, the built app, both viewports.
 *
 *   pnpm build && SPA=<hanzoai/spa> node e2e/capability.mjs
 */
import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { fileURLToPath } from "node:url"
import { launch, until } from "./browser.mjs"

const dist = fileURLToPath(new URL("../dist", import.meta.url))
const stubFile = fileURLToPath(new URL("stub.mjs", import.meta.url))
const [STUB, SHOP] = [9841, 9842]
const BASE = `http://127.0.0.1:${SHOP}`
const api = `http://127.0.0.1:${STUB}`

const children = [
  spawn(process.execPath, [stubFile], { env: { ...process.env, STUB_PORT: String(STUB) }, stdio: "ignore" }),
  spawn(process.env.SPA || "spa", [], {
    env: {
      PATH: process.env.PATH,
      HOST: "127.0.0.1",
      PORT: String(SHOP),
      ROOT: dist,
      SPA_HANZO_COMMERCE_API_URL: api,
      SPA_HANZO_COMMERCE_STOREFRONT_TOKEN: "stub-token",
      SPA_STORE_DEFAULT_REGION: "us",
    },
    stdio: "ignore",
  }),
]
process.on("exit", () => children.forEach((c) => c.kill()))

const up = (url) => until(async () => (await fetch(url)).status < 500, url, { timeout: 15_000 })
await up(`${api}/store/regions`)
await up(`${BASE}/config.json`)

const browser = await launch()
const count = (page, id) => page.evaluate(`document.querySelectorAll('[data-testid="${id}"]').length`)
const text = (page) => page.evaluate("document.body.innerText")
let failed = 0

try {
  const sizes = { desktop: { width: 1440, height: 900 }, mobile: { width: 390, height: 844 } }
  // The fitment API down: a shop's parts for a car are never answered with
  // every part, and no page of it is "not found".
  for (const [viewport, size] of Object.entries(sizes)) {
    await fetch(`${api}/__stub/vehicles?on=fail`)
    const visitor = await browser.visitor(size)
    const { page } = visitor
    const seen = async (path, id) => {
      await page.goto(`${BASE}/us${path}`)
      await until(async () => (await count(page, id)) > 0, `${id} on ${path}`, { timeout: 20_000 })
    }
    try {
      await seen("/store?vehicle=examplar.series-3.g80.saloon.sport.sport-bumper", "vehicle-unavailable")
      assert.equal(await count(page, "product-wrapper"), 0, "parts listed as if they fitted")
      await seen("/garage", "garage-unavailable")
      assert.ok(!(await text(page)).includes("Page not found"), "garage not found")
      assert.equal(await count(page, "nav-garage-link"), 0, "header invites where nothing answers")
      console.log(`PASS ${viewport} fitment could not be asked`)
    } catch (e) {
      failed++
      console.log(`FAIL ${viewport} fitment could not be asked: ${e.message.split("\n")[0]}`)
    }
    await visitor.close()
  }
  for (const [viewport, size] of Object.entries(sizes)) {
    for (const declared of [true, false]) {
      await fetch(`${api}/__stub/vehicles?on=${declared ? 1 : 0}`)
      const visitor = await browser.visitor(size)
      const { page } = visitor
      // Open a page and wait until `ready` is on it, so absence means absent.
      const open = async (path, ready) => {
        await page.goto(`${BASE}/us${path}`)
        await until(async () => (await count(page, ready)) > 0 || (await text(page)).includes(ready), `${ready} on ${path}`, { timeout: 20_000 })
        await new Promise((r) => setTimeout(r, 700))
      }
      const there = async (id, what) => assert.equal((await count(page, id)) > 0, declared, what)
      try {
        await open("", "nav-store-link")
        await there("nav-garage-link", "header")
        assert.equal(/vehicle|garage|fitment/i.test(await text(page)), declared, "home page words")

        await open("/store", "product-wrapper")
        await there("facet-vehicle", "search filter")

        await open("/products/sample-1", "add-product-button")
        await there("product-fitment", "product page")
        assert.equal(/vehicle|garage|fitment/i.test(await text(page)), declared, "product page words")

        await open("/garage", declared ? "garage-panel" : "Page not found")
        await there("garage-panel", "garage route")
        await open("/garage/build", declared ? "build-page" : "Page not found")
        await there("build-page", "build route")

        // A vehicle left in the address narrows nothing where there is none.
        await open("/store?vehicle=examplar.series-3.g80.saloon.sport.sport-bumper", "product-wrapper")
        await there("vehicle-scope", "vehicle in the address")
        console.log(`PASS ${viewport} fitment ${declared ? "declared" : "not declared"}`)
      } catch (e) {
        failed++
        console.log(`FAIL ${viewport} fitment ${declared ? "declared" : "not declared"}: ${e.message.split("\n")[0]}`)
      }
      await visitor.close()
    }
  }
} finally {
  await browser.close()
  children.forEach((c) => c.kill())
}
process.exit(failed ? 1 : 0)
