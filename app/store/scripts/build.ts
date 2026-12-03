#!/usr/bin/env node
/**
 * Pure Go esbuild + Tailwind v4 static SPA builder for Hanzo Commerce Storefront
 * (replaces Next.js completely).
 *
 * 1. Compiles src/styles/globals.css through PostCSS + @tailwindcss/postcss,
 *    bundles Zen fonts into out/assets/, and emits a hashed minified CSS bundle.
 * 2. Bundles src/main.tsx with esbuild (ESM + code splitting + React/GUI singletons)
 *    into out/assets/app-[hash].js.
 * 3. Emits out/index.html (with brand CSS custom properties and runtime config),
 *    out/config.json, out/robots.txt, copies public/*, and precompresses assets
 *    (.br / .gz) for Go hanzo-ingress staticFiles / hanzoai/static.
 */
import * as esbuild from "esbuild"
import { createHash } from "node:crypto"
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
import postcss from "postcss"
import tailwindcss from "@tailwindcss/postcss"
import { getBrand } from "../src/lib/brand.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const require = createRequire(import.meta.url)

const CONFIG_PREFIXES = ["STORE_", "HANZO_COMMERCE_", "NEXT_PUBLIC_"]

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

function collectStoreConfig(): Record<string, string> {
  const cfg: Record<string, string> = {}
  for (const [k, v] of Object.entries(process.env)) {
    if (v === undefined) continue
    if (CONFIG_PREFIXES.some((p) => k.startsWith(p))) {
      cfg[k] = v
    }
  }
  return cfg
}

function escapeHtml(s: string): string {
  return s
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
}

function escapeInlineJson(obj: unknown): string {
  return JSON.stringify(obj)
    .replaceAll("<", "\\u003c")
    .replaceAll(">", "\\u003e")
    .replaceAll("&", "\\u0026")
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
  }

  return {
    name: "store-resolve",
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

      // @hanzo/ui's JS entry imports ./styles.css unlayered; globals.css already
      // imports @hanzo/ui/styles.css inside `@layer hanzo` in the exact cascade order.
      build.onResolve({ filter: /^\.\/styles\.css$/ }, (args) => {
        if (
          args.resolveDir.includes("@hanzo/ui/dist") ||
          args.resolveDir.includes("@hanzo+ui")
        ) {
          return { path: "hanzo-ui-styles-ignored", namespace: "ignored-css" }
        }
        return null
      })
      build.onLoad({ filter: /.*/, namespace: "ignored-css" }, () => ({
        contents: "",
        loader: "js",
      }))

      build.onResolve({ filter: /^(node:)?crypto$/ }, (args) => ({
        path: args.path,
        namespace: "node-crypto-shim",
      }))
      build.onLoad({ filter: /.*/, namespace: "node-crypto-shim" }, () => ({
        contents: `
          export function randomBytes(n) {
            const buf = new Uint8Array(n);
            globalThis.crypto.getRandomValues(buf);
            return buf;
          }
          export default { randomBytes };
        `,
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

      build.onResolve({ filter: /\.(woff2|woff|ttf|otf)$/ }, (args) => {
        if (args.path.startsWith(".")) {
          const abs = resolve(args.resolveDir, args.path)
          if (!existsSync(abs)) {
            return { path: args.path, external: true }
          }
        }
        return null
      })
    },
  }
}

export async function buildCss(dev = false): Promise<string> {
  const cssPath = join(ROOT, "src/styles/globals.css")
  const rawCss = readFileSync(cssPath, "utf8")

  const processed = await postcss([tailwindcss()]).process(rawCss, {
    from: cssPath,
    to: join(ASSETS, "app.css"),
  })

  // Copy @hanzo/font assets referenced in CSS into out/assets/ and rewrite URLs.
  let css = processed.css
  const fontPkgDir = join(ROOT, "node_modules/@hanzo/font")
  css = css.replace(
    /url\((["']?)@hanzo\/font\/([^)"']+)\1\)/g,
    (_m, _q, relPath: string) => {
      const src = join(fontPkgDir, relPath)
      const base = relPath.split("/").pop() ?? "font.woff2"
      if (existsSync(src)) {
        cpSync(src, join(ASSETS, base))
      }
      return `url("/assets/${base}")`
    }
  )

  const transformed = await esbuild.transform(css, {
    loader: "css",
    minify: !dev,
    target: ["es2022"],
  })

  const hash = createHash("sha256").update(transformed.code).digest("hex").slice(0, 8)
  const fileName = `app-${hash}.css`
  writeFileSync(join(ASSETS, fileName), transformed.code)
  return `/assets/${fileName}`
}

export function writeHtmlShell({
  jsEntry,
  cssEntries,
  preloadChunks,
  storeConfig,
}: {
  jsEntry: string
  cssEntries: string[]
  preloadChunks: string[]
  storeConfig: Record<string, string>
}): void {
  const brand = getBrand(storeConfig)
  const inlineBrandStyle = `--brand-accent:${brand.colors.accent};--brand-on-accent:${brand.colors.onAccent};--brand-bg:${brand.colors.bg};--brand-fg:${brand.colors.fg}`
  const hasConfig = Object.keys(storeConfig).length > 0

  const html = `<!doctype html>
<html lang="en" data-mode="light" class="light" style="${escapeHtml(inlineBrandStyle)}">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>${escapeHtml(brand.name)}</title>
    <meta name="description" content="${escapeHtml(brand.description)}" />
    <link rel="icon" href="/favicon.ico" />
    ${cssEntries.map((href) => `<link rel="stylesheet" href="${href}" />`).join("\n    ")}
    ${preloadChunks.map((href) => `<link rel="modulepreload" href="${href}" />`).join("\n    ")}
    ${hasConfig ? `<script>window.__STORE_CONFIG__=${escapeInlineJson(storeConfig)};</script>` : ""}
  </head>
  <body>
    <div id="root"></div>
    <script type="module" src="${jsEntry}"></script>
  </body>
</html>
`

  writeFileSync(join(OUT, "index.html"), html)
  writeFileSync(join(OUT, "config.json"), JSON.stringify(storeConfig, null, 2) + "\n")
  writeFileSync(
    join(OUT, "robots.txt"),
    "User-agent: *\nAllow: /\nDisallow: /checkout\nDisallow: /account\n"
  )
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
          })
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
  const storeConfig = collectStoreConfig()
  const publicEnv: Record<string, string> = {
    NODE_ENV: dev ? "development" : "production",
    ...storeConfig,
  }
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
    publicPath: "/assets/",
    preserveSymlinks: false,
    resolveExtensions: RESOLVE_EXTS,
    loader: LOADERS,
    alias: {
      "@lib": join(ROOT, "src/lib"),
      "@modules": join(ROOT, "src/modules"),
      types: join(ROOT, "src/types"),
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
  const storeConfig = collectStoreConfig()

  rmSync(OUT, { recursive: true, force: true })
  mkdirSync(ASSETS, { recursive: true })

  if (existsSync(join(ROOT, "public"))) {
    cpSync(join(ROOT, "public"), OUT, { recursive: true })
  }

  const [cssEntry, result] = await Promise.all([
    buildCss(false),
    esbuild.build(getEsbuildOptions(false)),
  ])

  const outputMap = result.metafile?.outputs ?? {}
  const outputs = Object.entries(outputMap)
  const entryOut = outputs.find(([, meta]) =>
    meta.entryPoint?.replace(/\\/g, "/").endsWith("src/main.tsx")
  )
  if (!entryOut) {
    throw new Error("Could not find src/main.tsx entry in esbuild metafile outputs")
  }
  const [entryPath, entryMeta] = entryOut
  const jsEntry = `/${entryPath.slice(entryPath.indexOf("assets/"))}`

  const cssEntries = [cssEntry]
  if (entryMeta.cssBundle) {
    cssEntries.push(`/${entryMeta.cssBundle.slice(entryMeta.cssBundle.indexOf("assets/"))}`)
  }

  const preloadChunks = entryMeta.imports
    .filter((imp) => imp.kind === "import-statement" && imp.path.endsWith(".js"))
    .map((imp) => ({
      rel: `/${imp.path.slice(imp.path.indexOf("assets/"))}`,
      bytes: outputMap[imp.path]?.bytes ?? 0,
    }))
    .filter((item) => item.bytes >= 40 * 1024)
    .sort((a, b) => b.bytes - a.bytes)
    .map((item) => item.rel)

  writeHtmlShell({ jsEntry, cssEntries, preloadChunks, storeConfig })
  const compressed = precompress(OUT)
  const elapsed = ((performance.now() - t0) / 1000).toFixed(2)
  console.log(
    `hanzo-commerce-storefront esbuild complete in ${elapsed}s -> ${OUT} (entry=${jsEntry}, css=${cssEntries.join(",")}, preloads=${preloadChunks.length}, precompressed=${compressed})`
  )
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  runProductionBuild().catch((err) => {
    console.error(err)
    process.exit(1)
  })
}
