#!/usr/bin/env node
/**
 * The image is built with NO backend reachable (Dockerfile.store runs
 * `next build` on its own) and then served with one. Catalogue pages read
 * per-request data, so they must render per request; a route prerendered from
 * the build-time snapshot answers 500 DYNAMIC_SERVER_USAGE once the backend is
 * up. This builds with the backend unreachable, serves with the test stub up
 * and asserts home, product, collection and category answer 200 and unknown
 * handles 404.
 *
 *   node e2e/no-backend-build.mjs        (from app/store; ports 9856 / 8056)
 */
import { spawn, spawnSync } from "node:child_process"
import { rmSync } from "node:fs"

const STUB = 9856
const PORT = 8056
const base = {
  ...process.env,
  SKIP_ENV_VALIDATION: "1",
  NEXT_PUBLIC_HANZO_COMMERCE_KEY: process.env.NEXT_PUBLIC_HANZO_COMMERCE_KEY || "pk_stub",
  NEXT_PUBLIC_DEFAULT_REGION: "us",
}

const CASES = [
  ["/us", 200],
  ["/us/products/sample-1", 200],
  ["/us/products/no-such-product", 404],
  ["/us/collections/featured", 200],
  ["/us/collections/no-such-collection", 404],
  ["/us/categories/wheels", 200],
  ["/us/categories/no-such-category", 404],
]

const children = []
const run = (cmd, args, env) => {
  const c = spawn(cmd, args, { env, stdio: ["ignore", "inherit", "inherit"], detached: true })
  children.push(c)
  return c
}
const stop = () => {
  for (const c of children) {
    try {
      process.kill(-c.pid, "SIGTERM")
    } catch {}
  }
}
const up = async (url, tries = 120) => {
  for (let i = 0; i < tries; i++) {
    try {
      await fetch(url, { redirect: "manual" })
      return
    } catch {
      await new Promise((r) => setTimeout(r, 500))
    }
  }
  throw new Error(`${url} never came up`)
}

let failed = 0
try {
  // Build with the backend down: port 9 (discard) refuses connections.
  rmSync(".next", { recursive: true, force: true })
  // The exact command Dockerfile.store runs (turbo builds the workspace
  // packages first), from app/.
  const built = spawnSync("pnpm", ["turbo", "run", "build", "--filter=hanzo-commerce-storefront", "--force", "--env-mode=loose"], {
    cwd: "..",
    env: { ...base, HANZO_COMMERCE_API_URL: "http://127.0.0.1:9" },
    stdio: "inherit",
  })
  if (built.status !== 0) process.exit(built.status ?? 1)

  // Serve with it up.
  const env = { ...base, HANZO_COMMERCE_API_URL: `http://127.0.0.1:${STUB}`, STUB_PORT: String(STUB) }
  run("node", ["e2e/stub.mjs"], env)
  await up(`http://127.0.0.1:${STUB}/store/regions`)
  run("pnpm", ["exec", "next", "start", "-p", String(PORT)], env)
  await up(`http://127.0.0.1:${PORT}/us`)

  for (const [path, want] of CASES) {
    const res = await fetch(`http://127.0.0.1:${PORT}${path}`, {
      redirect: "manual",
      // the middleware sets this on first sight and redirects; a browser keeps it
      headers: { cookie: "_hanzo_cache_id=e2e" },
    })
    const ok = res.status === want
    if (!ok) failed++
    console.log(`${ok ? "ok  " : "FAIL"} ${path} -> ${res.status} (want ${want})`)
  }
} finally {
  stop()
}
process.exit(failed ? 1 : 0)
