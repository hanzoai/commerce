import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"

import { getBrand } from "./brand.ts"

const env = (e: Record<string, string>) => e as unknown as NodeJS.ProcessEnv

test("no configuration is the neutral Hanzo Commerce brand", () => {
  const b = getBrand(env({}))
  assert.equal(b.name, "Hanzo Commerce")
  assert.equal(b.logoUrl, null)
  assert.equal(b.searchPath, null)
  assert.equal(b.hero.cta?.label, "View on GitHub")
  assert.deepEqual(b.nav, [{ label: "Store", href: "/store" }])
})

test("configured values replace the defaults", () => {
  const b = getBrand(
    env({
      STORE_BRAND_NAME: "Acme",
      STORE_BRAND_NAV: '[{"label":"Shop","href":"/store"}]',
      STORE_BRAND_HERO:
        '{"title":"T","subtitle":"S","imageUrl":"/h.jpg","cta":{"label":"Go","href":"/store"}}',
    })
  )
  assert.equal(b.name, "Acme")
  assert.deepEqual(b.nav, [{ label: "Shop", href: "/store" }])
  assert.equal(b.hero.title, "T")
  assert.equal(b.hero.imageUrl, "/h.jpg")
  assert.deepEqual(b.hero.cta, { label: "Go", href: "/store" })
})

test("a hero with no cta shows no button", () => {
  const b = getBrand(env({ STORE_BRAND_HERO: '{"title":"T"}' }))
  assert.equal(b.hero.cta, null)
})

const DEFAULT_HERO = getBrand(env({})).hero

for (const [why, raw] of [
  ["not JSON", "{nope"],
  ["a string", '"hi"'],
  ["an array", "[]"],
  ["a title that is not text", '{"title":{"a":1}}'],
  ["a subtitle that is a number", '{"subtitle":5}'],
  ["an image URL that is not text", '{"imageUrl":false}'],
  ["a cta that is not a link", '{"cta":{"label":3}}'],
]) {
  test(`a malformed hero (${why}) falls back to the default`, () => {
    assert.deepEqual(getBrand(env({ STORE_BRAND_HERO: raw })).hero, DEFAULT_HERO)
  })
}

test("malformed nav and footer links fall back to the defaults", () => {
  const b = getBrand(
    env({ STORE_BRAND_NAV: '[{"label":1}]', STORE_BRAND_FOOTER_LINKS: "{}" })
  )
  assert.equal(b.nav[0].label, "Store")
  assert.equal(b.footerLinks[0].label, "GitHub")
})

test("a hero promise is shown as configured and is null when absent or not text", () => {
  assert.equal(getBrand(env({ STORE_BRAND_HERO: '{"title":"T","promise":"Made to order"}' })).hero.promise, "Made to order")
  assert.equal(getBrand(env({ STORE_BRAND_HERO: '{"title":"T"}' })).hero.promise, null)
  assert.equal(getBrand(env({})).hero.promise, null)
  assert.deepEqual(getBrand(env({ STORE_BRAND_HERO: '{"promise":5}' })).hero, DEFAULT_HERO)
})

test("account pages are linked only where configured", () => {
  assert.deepEqual(getBrand(env({})).pages, {})
  assert.deepEqual(
    getBrand(env({ STORE_BRAND_PAGES: '{"support":"https://shop.example/contact"}' })).pages,
    { support: "https://shop.example/contact" }
  )
  for (const raw of ["{nope", "[]", '{"privacy":5}']) {
    assert.deepEqual(getBrand(env({ STORE_BRAND_PAGES: raw })).pages, {})
  }
})

test("no account screen links to a page the storefront does not serve", () => {
  for (const file of ["templates/account-layout.tsx", "components/register/index.tsx"]) {
    const source = readFileSync(new URL(`../modules/account/${file}`, import.meta.url), "utf8")
    assert.doesNotMatch(source, /\/customer-service|\/content\//)
  }
})
