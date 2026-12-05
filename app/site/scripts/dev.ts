#!/usr/bin/env node
/**
 * Local dev runner: esbuild watch (with MDX) + `hanzo serve out -p 3002`.
 */
import * as esbuild from "esbuild"
import { spawn } from "node:child_process"
import { cpSync, existsSync, mkdirSync, rmSync } from "node:fs"
import { join, resolve } from "node:path"

import { discoverMdxRoutes, getEsbuildOptions, writeSiteShells } from "./build.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const PORT = process.env.PORT || "3002"

async function main() {
  const routes = discoverMdxRoutes()
  rmSync(OUT, { recursive: true, force: true })
  mkdirSync(ASSETS, { recursive: true })
  if (existsSync(join(ROOT, "public"))) {
    cpSync(join(ROOT, "public"), OUT, { recursive: true })
  }
  for (const icon of ["favicon.ico", "icon.ico"]) {
    const src = join(ROOT, "app", icon)
    if (existsSync(src)) cpSync(src, join(OUT, icon))
  }

  writeSiteShells({
    jsEntry: "/assets/app.js",
    cssEntries: ["/assets/app.css"],
    preloadChunks: [],
    routes,
  })

  const ctx = await esbuild.context(getEsbuildOptions(routes, true))
  await ctx.watch()

  const server = spawn("hanzo", ["serve", "out", "-p", PORT], {
    cwd: ROOT,
    stdio: "inherit",
  })

  const cleanup = () => {
    ctx.dispose().catch(() => {})
    server.kill("SIGTERM")
  }
  process.on("SIGINT", cleanup)
  process.on("SIGTERM", cleanup)
  server.on("exit", (code) => {
    ctx.dispose().catch(() => {})
    process.exit(code ?? 0)
  })
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
