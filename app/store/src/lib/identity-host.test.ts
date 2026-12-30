import { test } from "node:test"
import assert from "node:assert/strict"
import { readdirSync, readFileSync, statSync } from "node:fs"
import { fileURLToPath } from "node:url"

import { DEFAULT_IAM_URL } from "./config-url.ts"

// Identity is served at hanzo.ai. The former host must not come back into
// anything this storefront builds or ships.
test("nothing in the storefront names the former identity host", () => {
  const former = ["hanzo", "id"].join(".")
  const app = fileURLToPath(new URL("../..", import.meta.url))
  const walk = (path: string): string[] =>
    statSync(path).isDirectory()
      ? readdirSync(path).flatMap((name) => walk(`${path}/${name}`))
      : [path]
  const files = ["src", "public", "scripts", "index.html", "README.md"].flatMap((p) =>
    walk(`${app}/${p}`)
  )
  assert.ok(files.length > 100, "the walk found the source")
  const named = files.filter((f) => readFileSync(f, "utf8").includes(former))
  assert.deepEqual(named, [])
  assert.equal(DEFAULT_IAM_URL, "https://hanzo.ai")
})
