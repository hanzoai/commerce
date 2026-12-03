import { test } from "node:test"
import assert from "node:assert/strict"
import { readFileSync, readdirSync, statSync } from "node:fs"
import { createRequire } from "node:module"
import path from "node:path"

/**
 * Next 16's image optimizer answers 400 for any `quality` not listed in
 * `images.qualities` (default [75]). A component asking for another quality
 * loses every image it draws, and the build does not say so: a product
 * thumbnail asking for quality 50 rendered as a broken image on every page.
 */

const root = path.resolve(import.meta.dirname, "../..")
process.env.SKIP_ENV_VALIDATION = "1"
const config = createRequire(import.meta.url)(path.join(root, "next.config.js"))
const allowed: number[] = config.images?.qualities ?? [75]

const files = (dir: string): string[] =>
  readdirSync(dir).flatMap((n) => {
    const p = path.join(dir, n)
    return statSync(p).isDirectory() ? files(p) : /\.tsx?$/.test(n) && !n.endsWith(".test.ts") ? [p] : []
  })

test("every image quality the storefront asks for is one the optimizer serves", () => {
  const asked: string[] = []
  for (const f of files(path.join(root, "src")))
    for (const m of readFileSync(f, "utf8").matchAll(/quality=\{(\d+)\}/g))
      if (!allowed.includes(Number(m[1]))) asked.push(`${path.relative(root, f)}: ${m[1]}`)
  assert.deepEqual(asked, [], `qualities the optimizer refuses (allowed: ${allowed})`)
})
