#!/usr/bin/env node
/**
 * Local dev runner: esbuild watch + `hanzo serve` mounted at /admin with `/v1` API proxy.
 */
import * as esbuild from "esbuild"
import { spawn } from "node:child_process"
import { cpSync, existsSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { join, resolve } from "node:path"

import { BASE_PATH } from "../src/lib/basepath.ts"
import { getEsbuildOptions, renderHtmlShell, writeRouteShells } from "./build.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const DEV_SRV = join(ROOT, ".dev-srv")
const PORT = process.env.PORT || "3411"
const API = process.env.HANZO_DEV_API_ORIGIN || "http://127.0.0.1:8000"

async function main() {
  rmSync(OUT, { recursive: true, force: true })
  mkdirSync(ASSETS, { recursive: true })
  if (existsSync(join(ROOT, "public"))) {
    cpSync(join(ROOT, "public"), OUT, { recursive: true })
  }

  const html = renderHtmlShell({
    jsEntry: `${BASE_PATH}/assets/app.js`,
    cssEntries: [`${BASE_PATH}/assets/app.css`],
    preloadChunks: [],
  })
  writeRouteShells(html)

  rmSync(DEV_SRV, { recursive: true, force: true })
  mkdirSync(DEV_SRV, { recursive: true })
  symlinkSync(OUT, join(DEV_SRV, BASE_PATH.replace(/^\/+/, "")))
  writeFileSync(
    join(DEV_SRV, "index.html"),
    `<!doctype html><meta http-equiv="refresh" content="0;url=${BASE_PATH}/" />`,
  )

  const ctx = await esbuild.context(getEsbuildOptions(true))
  await ctx.watch()

  const server = spawn("hanzo", ["serve", DEV_SRV, "-p", PORT, "--api", API], {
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
