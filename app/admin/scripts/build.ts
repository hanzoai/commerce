#!/usr/bin/env node
/**
 * Pure Go esbuild static SPA builder for Hanzo Commerce Admin
 * (@hanzo/commerce-dashboard, replaces Next.js completely).
 *
 * 1. Bundles src/main.tsx (including globals.css + @hanzo/font woff2 assets)
 *    with esbuild (ESM + code splitting + React/GUI singletons) into
 *    out/assets/app-[hash].{js,css} using publicPath /admin/assets/.
 * 2. Emits out/index.html, out/404.html, out/404/index.html, and per-route
 *    directory-index HTML shells (login, callback, overview, investor, settings,
 *    and every slug in RESOURCES) so static servers with trailingSlash/directory
 *    index routing resolve every route cleanly under /admin/*.
 * 3. Copies public/* and precompresses assets (.br / .gz) for Go hanzo-ingress
 *    and ghcr.io/hanzoai/static.
 */
import * as esbuild from "esbuild"
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { createRequire } from "node:module"
import { dirname, extname, join, resolve } from "node:path"
import { pathToFileURL } from "node:url"
import { brotliCompressSync, constants as zlibConstants, gzipSync } from "node:zlib"

import { BASE_PATH } from "../src/lib/basepath.ts"
import { RESOURCES } from "../src/lib/resources.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const require = createRequire(import.meta.url)

const STATIC_ROUTES = [
  "login",
  "callback",
  "overview",
  "investor",
  "settings",
  ...RESOURCES.map((r) => r.slug),
]

const RESOLVE_EXTS = [
  ".web.tsx",
  ".web.ts",
  ".web.jsx",
  ".web.js",
  ".tsx",
  ".ts",
  ".jsx",
  ".js",
  ".mjs",
  ".json",
]

const LOADERS: Record<string, esbuild.Loader> = {
  ".woff2": "file",
  ".woff": "file",
  ".ttf": "file",
  ".otf": "file",
  ".svg": "file",
  ".png": "file",
  ".jpg": "file",
  ".webp": "file",
  ".ico": "file",
}

function packageEntry(pkg: string, subpath: string): string {
  const manifestPath = require.resolve(`${pkg}/package.json`)
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
    exports?: Record<string, { import?: string; default?: string } | string>
  }
  const target = manifest.exports?.[subpath]
  const rel = typeof target === "string" ? target : target?.import ?? target?.default
  if (!rel) throw new Error(`Cannot resolve ${pkg}/${subpath} from package exports`)
  return join(dirname(manifestPath), rel)
}

function collectPublicEnv(dev: boolean): Record<string, string> {
  const env: Record<string, string> = {
    NODE_ENV: dev ? "development" : "production",
  }
  for (const [k, v] of Object.entries(process.env)) {
    if (v !== undefined && k.startsWith("NEXT_PUBLIC_")) {
      env[k] = v
    }
  }
  return env
}

export function createResolvePlugin(): esbuild.Plugin {
  const reactEntry = require.resolve("react")
  const reactJsxEntry = require.resolve("react/jsx-runtime")
  const reactJsxDevEntry = require.resolve("react/jsx-dev-runtime")
  const reactDomEntry = require.resolve("react-dom")
  const reactDomClientEntry = require.resolve("react-dom/client")
  const rnwEntry = require.resolve("react-native-web")
  const rnSvgEntry = require.resolve("@hanzogui/react-native-svg")
  const guiConfigV5 = packageEntry("@hanzogui/config", "./v5")

  // Deduplicate stateful GUI packages so ThemeStateContext is a single instance.
  const singletons: Record<string, string> = {
    "@hanzo/gui": require.resolve("@hanzo/gui"),
    "@hanzogui/core": require.resolve("@hanzogui/core"),
    "@hanzogui/web": require.resolve("@hanzogui/web"),
    "@hanzogui/lucide-icons-2": require.resolve("@hanzogui/lucide-icons-2"),
    "@hanzogui/next-theme": require.resolve("@hanzogui/next-theme"),
  }

  return {
    name: "admin-resolve",
    setup(build) {
      build.onResolve({ filter: /^react$/ }, () => ({ path: reactEntry }))
      build.onResolve({ filter: /^react\/jsx-runtime$/ }, () => ({ path: reactJsxEntry }))
      build.onResolve({ filter: /^react\/jsx-dev-runtime$/ }, () => ({ path: reactJsxDevEntry }))
      build.onResolve({ filter: /^react-dom$/ }, () => ({ path: reactDomEntry }))
      build.onResolve({ filter: /^react-dom\/client$/ }, () => ({ path: reactDomClientEntry }))
      build.onResolve({ filter: /^react-native$/ }, () => ({ path: rnwEntry }))
      build.onResolve({ filter: /^react-native-svg$/ }, () => ({ path: rnSvgEntry }))
      build.onResolve({ filter: /^@hanzogui\/config\/v5$/ }, () => ({ path: guiConfigV5 }))

      for (const [pkg, resolved] of Object.entries(singletons)) {
        const escaped = pkg.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
        build.onResolve({ filter: new RegExp(`^${escaped}$`) }, () => ({ path: resolved }))
      }

      // react-hook-form is an optional peer of @hanzo/ui unused by the admin
      build.onResolve({ filter: /^react-hook-form$/ }, (args) => ({
        path: args.path,
        namespace: "empty-shim",
      }))
      build.onLoad({ filter: /.*/, namespace: "empty-shim" }, () => ({
        contents: "export const Controller = () => null; export const FormProvider = ({ children }) => children; export const useFormContext = () => ({}); export const useFormState = () => ({}); export const useForm = () => ({}); export default {};",
        loader: "js",
      }))

      build.onResolve({ filter: /^@react-native\/assets-registry\/registry$/ }, (args) => ({
        path: args.path,
        namespace: "rn-shim",
      }))
      build.onLoad({ filter: /.*/, namespace: "rn-shim" }, () => ({
        contents:
          "export function getAssetByID() { return null; } export function registerAsset() { return 1; }",
        loader: "js",
      }))

      // @hanzo/appearance optional composing.js guard
      build.onResolve({ filter: /^\.\/composing\.js$/ }, (args) => {
        if (
          args.resolveDir.includes("@hanzo/appearance") ||
          args.resolveDir.includes("@hanzo+appearance")
        ) {
          return { path: "composing.js", namespace: "appearance-composing" }
        }
        return null
      })
      build.onLoad({ filter: /.*/, namespace: "appearance-composing" }, () => ({
        contents: "export function isComposing() { return false; } export default { isComposing };",
        loader: "js",
      }))

      // Resolve @hanzo/font/css and @hanzo/ui/styles/motion.css cleanly for CSS @import
      build.onResolve({ filter: /^@hanzo\/font\/css$/ }, () => ({
        path: require.resolve("@hanzo/font/css"),
      }))
      build.onResolve({ filter: /^@hanzo\/ui\/styles\/motion\.css$/ }, () => ({
        path: require.resolve("@hanzo/ui/styles/motion.css"),
      }))

      // Keep @hanzo/ui JS entry clean when it imports ./styles.css if absent
      build.onResolve({ filter: /^\.\/styles\.css$/ }, (args) => {
        if (args.resolveDir.includes("@hanzo/ui") || args.resolveDir.includes("@hanzo+ui")) {
          const abs = resolve(args.resolveDir, args.path)
          if (!existsSync(abs)) {
            return { path: "hanzo-ui-empty.css", namespace: "empty-css" }
          }
        }
        return null
      })
      build.onLoad({ filter: /.*/, namespace: "empty-css" }, () => ({
        contents: "",
        loader: "css",
      }))
    },
  }
}

export function renderHtmlShell({
  jsEntry,
  cssEntries,
  preloadChunks,
}: {
  jsEntry: string
  cssEntries: string[]
  preloadChunks: string[]
}): string {
  return `<!doctype html>
<html lang="en" class="t_dark">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>Hanzo Commerce</title>
    <meta name="description" content="Build and run your store with Hanzo Commerce" />
    <link rel="icon" href="${BASE_PATH}/vite.svg" />
    ${cssEntries.map((href) => `<link rel="stylesheet" href="${href}" />`).join("\n    ")}
    ${preloadChunks.map((href) => `<link rel="modulepreload" href="${href}" />`).join("\n    ")}
  </head>
  <body>
    <div id="root"></div>
    <script type="module" src="${jsEntry}"></script>
  </body>
</html>
`
}

export function writeRouteShells(html: string): void {
  writeFileSync(join(OUT, "index.html"), html)
  writeFileSync(join(OUT, "404.html"), html)
  mkdirSync(join(OUT, "404"), { recursive: true })
  writeFileSync(join(OUT, "404", "index.html"), html)

  for (const route of STATIC_ROUTES) {
    const dir = join(OUT, route)
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, "index.html"), html)
  }
}

function precompress(dir: string): number {
  const compressible = new Set([".js", ".css", ".html", ".svg", ".json", ".txt"])
  let count = 0
  const walk = (cur: string) => {
    for (const ent of readdirSync(cur, { withFileTypes: true })) {
      const full = join(cur, ent.name)
      if (ent.isDirectory()) {
        walk(full)
      } else if (compressible.has(extname(ent.name))) {
        const size = statSync(full).size
        if (size < 512) continue
        const buf = readFileSync(full)
        writeFileSync(
          `${full}.br`,
          brotliCompressSync(buf, {
            params: { [zlibConstants.BROTLI_PARAM_QUALITY]: 6 },
          }),
        )
        writeFileSync(`${full}.gz`, gzipSync(buf, { level: 6 }))
        count += 1
      }
    }
  }
  walk(dir)
  return count
}

export function getEsbuildOptions(dev = false): esbuild.BuildOptions {
  const publicEnv = collectPublicEnv(dev)
  const define: Record<string, string> = {
    __DEV__: dev ? "true" : "false",
    "process.env.NODE_ENV": JSON.stringify(dev ? "development" : "production"),
  }
  for (const [k, v] of Object.entries(publicEnv)) {
    define[`process.env.${k}`] = JSON.stringify(v)
  }

  return {
    entryPoints: [join(ROOT, "src/main.tsx")],
    bundle: true,
    minify: !dev,
    sourcemap: "external",
    metafile: true,
    format: "esm",
    target: ["es2022"],
    outdir: ASSETS,
    entryNames: dev ? "app" : "app-[hash]",
    splitting: true,
    chunkNames: dev ? "chunk-[name]" : "chunk-[hash]",
    assetNames: "[name]-[hash]",
    publicPath: `${BASE_PATH}/assets/`,
    preserveSymlinks: false,
    resolveExtensions: RESOLVE_EXTS,
    loader: LOADERS,
    alias: {
      "@": join(ROOT, "src"),
    },
    define,
    banner: {
      js: `globalThis.process ??= { env: ${JSON.stringify(publicEnv)} };`,
    },
    plugins: [createResolvePlugin()],
  }
}

export async function runProductionBuild(): Promise<void> {
  const t0 = performance.now()

  rmSync(OUT, { recursive: true, force: true })
  mkdirSync(ASSETS, { recursive: true })

  if (existsSync(join(ROOT, "public"))) {
    cpSync(join(ROOT, "public"), OUT, { recursive: true })
  }

  const result = await esbuild.build(getEsbuildOptions(false))
  const outputMap = result.metafile?.outputs ?? {}
  const outputs = Object.entries(outputMap)
  const entryOut = outputs.find(([, meta]) =>
    meta.entryPoint?.replace(/\\/g, "/").endsWith("src/main.tsx"),
  )
  if (!entryOut) {
    throw new Error("Could not find src/main.tsx entry in esbuild metafile outputs")
  }
  const [entryPath, entryMeta] = entryOut
  const jsEntry = `${BASE_PATH}/${entryPath.slice(entryPath.indexOf("assets/"))}`

  const cssEntries: string[] = []
  if (entryMeta.cssBundle) {
    cssEntries.push(`${BASE_PATH}/${entryMeta.cssBundle.slice(entryMeta.cssBundle.indexOf("assets/"))}`)
  }

  const preloadChunks = entryMeta.imports
    .filter((imp) => imp.kind === "import-statement" && imp.path.endsWith(".js"))
    .map((imp) => ({
      rel: `${BASE_PATH}/${imp.path.slice(imp.path.indexOf("assets/"))}`,
      bytes: outputMap[imp.path]?.bytes ?? 0,
    }))
    .filter((item) => item.bytes >= 40 * 1024)
    .sort((a, b) => b.bytes - a.bytes)
    .map((item) => item.rel)

  const html = renderHtmlShell({ jsEntry, cssEntries, preloadChunks })
  writeRouteShells(html)
  const compressed = precompress(OUT)
  const elapsed = ((performance.now() - t0) / 1000).toFixed(2)
  console.log(
    `@hanzo/commerce-dashboard esbuild complete in ${elapsed}s -> ${OUT} (entry=${jsEntry}, css=${cssEntries.join(",")}, routes=${STATIC_ROUTES.length}, preloads=${preloadChunks.length}, precompressed=${compressed})`,
  )
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  runProductionBuild().catch((err) => {
    console.error(err)
    process.exit(1)
  })
}
