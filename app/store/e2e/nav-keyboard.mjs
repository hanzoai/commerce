#!/usr/bin/env node
/**
 * Keyboard check of the header collections menu against a RUNNING store
 * (BASE=http://127.0.0.1:8000, backed by e2e/stub.mjs): skip link first, the
 * menu button opens on Enter/ArrowDown, arrows move and wrap, Escape closes and
 * returns focus to the button. Exits 1 on any failure.
 */
import { chromium } from "@playwright/test"
const br = await chromium.launch()
const p = await br.newPage({ viewport: { width: 1440, height: 900 } })
await p.goto(`${process.env.BASE || "http://127.0.0.1:8000"}/us`, { waitUntil: "networkidle" })
const out = []
const ok = (n, c) => { out.push((c ? "PASS " : "FAIL ") + n); if (!c) process.exitCode = 1 }
const btn = p.getByTestId("mega-menu-button")
const exp = () => btn.getAttribute("aria-expanded")
// skip link is the first Tab stop
await p.keyboard.press("Tab")
ok("first Tab focuses the skip link", (await p.evaluate(() => document.activeElement?.textContent)) === "Skip to content")
await p.keyboard.press("Tab")
ok("second Tab focuses the mega menu button", await btn.evaluate((e) => e === document.activeElement))
ok("closed by default (aria-expanded=false)", (await exp()) === "false")
await p.keyboard.press("Enter")
ok("Enter opens (aria-expanded=true)", (await exp()) === "true")
await p.keyboard.press("Escape")
ok("Escape closes", (await exp()) === "false")
ok("Escape returns focus to the button", await btn.evaluate((e) => e === document.activeElement))
await p.keyboard.press("ArrowDown")
ok("ArrowDown on closed menu opens it", (await exp()) === "true")
await p.waitForTimeout(200)
const first = await p.evaluate(() => document.activeElement?.textContent)
ok("ArrowDown focuses the first collection (" + first + ")", first === "Featured")
await p.keyboard.press("ArrowDown")
const second = await p.evaluate(() => document.activeElement?.textContent)
ok("ArrowDown moves to the next link (" + second + ")", second === "Shop all")
await p.keyboard.press("ArrowDown")
ok("ArrowDown wraps to the first", (await p.evaluate(() => document.activeElement?.textContent)) === "Featured")
await p.keyboard.press("ArrowUp")
ok("ArrowUp wraps to the last", (await p.evaluate(() => document.activeElement?.textContent)) === "Shop all")
await p.keyboard.press("Escape")
ok("Escape from inside the panel closes", (await exp()) === "false")
ok("and returns focus to the button", await btn.evaluate((e) => e === document.activeElement))
console.log(out.join("\n"))
await br.close()
