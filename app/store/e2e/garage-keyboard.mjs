#!/usr/bin/env bun
/**
 * Keyboard-only check of the garage against a RUNNING store
 * (BASE=http://127.0.0.1:8055, backed by e2e/stub.mjs): the picker is walked
 * with Tab and the arrow keys, a later step stays disabled until the one before
 * it is chosen, the add button is submitted with Enter, the header names the
 * vehicle, and its disclosure opens with Enter and closes with Escape returning
 * focus to its button. Exits 1 on any failure.
 */
import { chromium } from "./browser-harness.ts"
const br = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
try {
const p = await br.newPage({ viewport: { width: 1440, height: 900 } })
await p.goto(`${process.env.BASE || "http://127.0.0.1:8055"}/us/garage`, { waitUntil: "networkidle" })
const out = []
const ok = (n, c) => { out.push((c ? "PASS " : "FAIL ") + n); if (!c) process.exitCode = 1 }
const focused = () => p.evaluate(() => document.activeElement?.getAttribute("data-testid") || document.activeElement?.tagName)
const val = (id) => p.getByTestId(id).inputValue()
const options = (id) => p.getByTestId(id).locator("option").allTextContents()

ok("model step is disabled before a make is chosen", await p.getByTestId("picker-model").isDisabled())
ok("makes are only the ones the catalogue has", (await options("picker-make")).slice(1).join(",") === "Examplar,Sampleco")

await p.getByTestId("picker-make").focus()
await p.keyboard.press("ArrowDown")
ok("ArrowDown on make chooses the first make", (await val("picker-make")) === "Examplar")
await p.keyboard.press("Tab")
ok("Tab moves to model", (await focused()) === "picker-model")
ok("models narrowed to the chosen make", (await options("picker-model")).slice(1).join(",") === "Series 3,Series 5")
await p.keyboard.press("ArrowDown")
await p.keyboard.press("Tab")
ok("generation offered for the model", (await options("picker-generation")).slice(1).join(",") === "F30,G80")
await p.keyboard.press("ArrowDown"); await p.keyboard.press("ArrowDown")
ok("generation G80 chosen", (await val("picker-generation")) === "G80")
await p.keyboard.press("Tab")
const years = (await options("picker-year")).slice(1)
ok("years stay inside the real span (2019..current)", years.at(-1) === "2019" && !years.includes("2018"))
await p.keyboard.type("2022")
ok("typing a year chooses it", (await val("picker-year")) === "2022")
await p.keyboard.press("Tab")
ok("two vehicles cover that year, so a trim step appears", (await options("picker-variant")).length === 3)
ok("add is disabled until the vehicle is pinned down", await p.getByTestId("picker-add").isDisabled())
await p.keyboard.press("ArrowDown")
await p.keyboard.press("Tab")
ok("Tab reaches the add button", (await focused()) === "picker-add")
await p.keyboard.press("Enter")
await p.waitForSelector('[data-testid="garage-item"]', { timeout: 5000 }).catch(() => {})
ok("Enter adds the vehicle to the garage", (await p.getByTestId("garage-item").count()) === 1)
ok("the header names it", /Examplar Series 3 G80/.test(await p.getByTestId("nav-garage-button").innerText()))

const btn = p.getByTestId("nav-garage-button")
await btn.focus()
await p.keyboard.press("Enter")
ok("Enter opens the header disclosure", (await btn.getAttribute("aria-expanded")) === "true")
await p.keyboard.press("Tab")
ok("Tab moves into the panel (parts link first)", (await focused()) === "nav-garage-parts")
await p.keyboard.press("Escape")
ok("Escape closes it", (await btn.getAttribute("aria-expanded")) === "false")
ok("and returns focus to the button", await btn.evaluate((e) => e === document.activeElement))
console.log(out.join("\n"))
} finally {
  await br.close()
}
