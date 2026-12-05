#!/usr/bin/env node
/**
 * Local dev runner: esbuild watch + Tailwind CSS rebuild + `hanzo serve out -p 3410 --api http://127.0.0.1:8000`.
 */
import * as esbuild from "esbuild"
import { spawn } from "node:child_process"
import { cpSync, existsSync, mkdirSync, rmSync, watch } from "node:fs"
import { join, resolve } from "node:path"
import { buildCss, getEsbuildOptions, writeHtmlShell } from "./build.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const PORT = process.env.PORT || "3410"
const API = process.env.HANZO_DEV_API_ORIGIN || "http://127.0.0.1:8000"

async function main() {
  rmSync(OUT, { recursive: true, force: true })
  mkdirSync(ASSETS, { recursive: true })
  if (existsSync(join(ROOT, "public"))) {
    cpSync(join(ROOT, "public"), OUT, { recursive: true })
  }

  const storeConfig: Record<string, string> = {}
  for (const [k, v] of Object.entries(process.env)) {
    if (v !== undefined && (k.startsWith("STORE_") || k.startsWith("HANZO_COMMERCE_") || k.startsWith("NEXT_PUBLIC_"))) {
      storeConfig[k] = v
    }
  }

  const rebuildShell = async () => {
    const cssEntry = await buildCss(true)
    writeHtmlShell({
      jsEntry: "/assets/app.js",
      cssEntries: [cssEntry],
      preloadChunks: [],
      storeConfig,
    })
  }

  await rebuildShell()

  const ctx = await esbuild.context(getEsbuildOptions(true))
  await ctx.watch()

  const cssWatcher = watch(join(ROOT, "src/styles"), { recursive: true }, () => {
    rebuildShell().catch((err) => console.error("[css]", err))
  })

  const server = spawn(
    "hanzo",
    ["serve", "out", "-p", PORT, "--api", API],
    { cwd: ROOT, stdio: "inherit" }
  )

  const cleanup = () => {
    cssWatcher.close()
    ctx.dispose().catch(() => {})
    server.kill("SIGTERM")
  }
  process.on("SIGINT", cleanup)
  process.on("SIGTERM", cleanup)
  server.on("exit", (code) => {
    cssWatcher.close()
    ctx.dispose().catch(() => {})
    process.exit(code ?? 0)
  })
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
