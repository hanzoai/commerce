import { test } from "node:test"
import assert from "node:assert/strict"
import { offersLanguages } from "./languages.ts"

const locales = (...codes: string[]) => codes.map((code) => ({ code }))

test("variants of one language are not a choice of language", () => {
  assert.equal(offersLanguages(locales("en-IE", "en-GB", "en-US")), false)
  assert.equal(offersLanguages(locales("fr")), false)
  assert.equal(offersLanguages([]), false)
  assert.equal(offersLanguages(null), false)
})

test("two languages are", () => {
  assert.equal(offersLanguages(locales("en-IE", "de-DE")), true)
})
