import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"

import { isLive, pageHandle } from "./content-page.ts"

test("policy and contact addresses name a page record; nothing else does", () => {
  assert.equal(pageHandle("/policies/refund-policy"), "refund-policy")
  assert.equal(pageHandle("/contact"), "contact")
  assert.equal(pageHandle("/customer-service"), "customer-service")
  for (const href of ["/store", "/policies", "/policies/a/b", "https://x.example/contact"]) {
    assert.equal(pageHandle(href), null, href)
  }
})

test("a link to an unwritten page is not offered", () => {
  const published = new Set(["contact"])
  assert.equal(isLive("/contact", published), true)
  assert.equal(isLive("/policies/refund-policy", published), false)
  assert.equal(isLive("/store", published), true)
})

test("the storefront routes every address a page record can have", () => {
  const app = readFileSync(new URL("../../spa/App.tsx", import.meta.url), "utf8")
  for (const part of ['"policies"', '"contact"', '"customer-service"']) {
    assert.ok(app.includes(part), part)
  }
})
