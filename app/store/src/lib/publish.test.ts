// The built page, in both states, as the build's last step leaves it.
import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { copyFileSync, existsSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { test } from "node:test"
import { fileURLToPath } from "node:url"
import { gunzipSync, gzipSync } from "node:zlib"

const root = fileURLToPath(new URL("../..", import.meta.url))

/** What a build has before its search step: the page and the public files. */
function built() {
  const dist = mkdtempSync(join(tmpdir(), "dist-"))
  copyFileSync(join(root, "index.html"), join(dist, "index.html"))
  copyFileSync(join(root, "public/robots.txt"), join(dist, "robots.txt"))
  writeFileSync(join(dist, "index.html.gz"), gzipSync(readFileSync(join(dist, "index.html"))))
  return dist
}

// Not spawnSync: the catalogue below is served by this process.
const publish = (dist: string, env: Record<string, string>) =>
  new Promise<number | null>((done) => {
    spawn(process.execPath, ["scripts/seo.mjs", dist], { cwd: root, env: { PATH: process.env.PATH ?? "", ...env } }).on("exit", done)
  })

const read = (dist: string, file: string) => readFileSync(join(dist, file), "utf8")

test("closed: the built page asks not to be indexed, robots is closed, no sitemap", async () => {
  for (const env of [{}, { STORE_INDEXABLE: "false" }, { STORE_INDEXABLE: "yes", STORE_SITE_URL: "https://shop.example" }]) {
    const dist = built()
    assert.equal(await publish(dist, env), 0)
    assert.match(read(dist, "index.html"), /<meta name="robots" content="noindex, follow" \/>/)
    assert.equal(read(dist, "robots.txt"), "User-agent: *\nDisallow: /\n")
    assert.equal(existsSync(join(dist, "sitemap.xml")), false)
  }
})

test("live: no noindex anywhere in the served page, robots open, sitemap written", async (t) => {
  const catalogue = createServer((req, res) => {
    const products = req.url?.includes("/store/products")
    res.end(JSON.stringify(products ? { products: [{ handle: "bonnet" }], count: 1 } : { collections: [], count: 0 }))
  })
  await new Promise<void>((up) => catalogue.listen(0, "127.0.0.1", up))
  t.after(() => catalogue.close())
  const dist = built()
  const code = await publish(dist, {
    STORE_INDEXABLE: "true",
    STORE_SITE_URL: "https://shop.example",
    HANZO_COMMERCE_API_URL: `http://127.0.0.1:${(catalogue.address() as { port: number }).port}`,
  })
  assert.equal(code, 0)
  for (const html of [read(dist, "index.html"), gunzipSync(readFileSync(join(dist, "index.html.gz"))).toString()]) {
    assert.doesNotMatch(html, /noindex/)
  }
  assert.match(read(dist, "robots.txt"), /^User-agent: \*\nAllow: \/\n/)
  assert.match(read(dist, "sitemap.xml"), /shop\.example\/us\/products\/bonnet/)
})

test("live with no address is refused rather than shipped half open", async () => {
  assert.notEqual(await publish(built(), { STORE_INDEXABLE: "true" }), 0)
})
