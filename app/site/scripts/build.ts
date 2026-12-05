#!/usr/bin/env node
/**
 * Pure Go esbuild + MDX static SPA builder for Hanzo Commerce Site & Docs
 * (@hanzo/commerce-site, replaces Next.js completely).
 *
 * 1. Discovers all app/learn/<slug>/page.mdx routes and exposes them as lazy
 *    dynamic imports via `virtual:mdx-routes` so esbuild code-splitting emits
 *    per-page chunks on demand.
 * 2. Compiles MDX via @mdx-js/mdx with remark-frontmatter, rehype-slug, and
 *    rehype-mdx-code-props, and bundles app/globals.css + @hanzo/font assets
 *    into out/assets/app-[hash].{js,css}.
 * 3. Emits out/index.html, out/404.html, out/auth/callback/index.html,
 *    per-route /learn/.../index.html shells, out/sitemap.xml, out/robots.txt,
 *    copies public/* + icons, and precompresses assets (.br / .gz).
 */
import * as esbuild from "esbuild"
import { compile as compileMdx } from "@mdx-js/mdx"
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
import { dirname, extname, join, relative, resolve } from "node:path"
import { pathToFileURL } from "node:url"
import { brotliCompressSync, constants as zlibConstants, gzipSync } from "node:zlib"
import rehypeMdxCodeProps from "rehype-mdx-code-props"
import rehypeSlug from "rehype-slug"
import remarkFrontmatter from "remark-frontmatter"

import { config } from "../config/index.ts"

const ROOT = resolve(import.meta.dirname, "..")
const OUT = join(ROOT, "out")
const ASSETS = join(OUT, "assets")
const require = createRequire(import.meta.url)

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

function escapeHtml(s: string): string {
  return s
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll("\"", "&quot;")
}

export interface MdxRouteEntry {
  route: string
  filePath: string
}

export function discoverMdxRoutes(): MdxRouteEntry[] {
  const appDir = join(ROOT, "app")
  const entries: MdxRouteEntry[] = []
  const walk = (dir: string) => {
    for (const ent of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, ent.name)
      if (ent.isDirectory()) {
        walk(full)
      } else if (ent.name === "page.mdx") {
        const relDir = relative(appDir, dir).replace(/\\/g, "/")
        const route = relDir ? `/${relDir}` : "/"
        entries.push({ route, filePath: full })
      }
    }
  }
  if (existsSync(appDir)) {
    walk(appDir)
  }
  entries.sort((a, b) => a.route.localeCompare(b.route))
  return entries
}

function extractMdxTitle(filePath: string): string | null {
  try {
    const head = readFileSync(filePath, "utf8").slice(0, 1500)
    const m = /export\s+const\s+metadata\s*=\s*\{[\s\S]*?title\s*:\s*["`']([^"`'\n]+)["`']/.exec(head)
    return m ? m[1].trim() : null
  } catch {
    return null
  }
}

export function createMdxPlugin(routes: MdxRouteEntry[]): esbuild.Plugin {
  return {
    name: "site-mdx",
    setup(build) {
      build.onResolve({ filter: /^virtual:mdx-routes$/ }, () => ({
        path: "virtual:mdx-routes",
        namespace: "mdx-routes",
      }))

      build.onLoad({ filter: /.*/, namespace: "mdx-routes" }, () => {
        const lines = [
          "export const mdxRoutes = {",
          ...routes.map(
            (r) =>
              `  ${JSON.stringify(r.route)}: () => import(${JSON.stringify(r.filePath)}),`,
          ),
          "};",
          `export const mdxRouteList = ${JSON.stringify(routes.map((r) => r.route))};`,
        ]
        return {
          contents: lines.join("\n"),
          loader: "ts",
          resolveDir: ROOT,
        }
      })

      build.onLoad({ filter: /\.mdx$/ }, async (args) => {
        const source = readFileSync(args.path, "utf8")
        const compiled = await compileMdx(source, {
          jsx: false,
          jsxImportSource: "react",
          providerImportSource: "@mdx-js/react",
          remarkPlugins: [[remarkFrontmatter]],
          rehypePlugins: [
            [rehypeMdxCodeProps as any, { tagName: "code" }],
            [rehypeSlug],
          ],
        })
        return {
          contents: String(compiled),
          loader: "js",
          resolveDir: dirname(args.path),
        }
      })
    },
  }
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

  // Prefer compiled @hanzo/commerce-icons dist if present, else TS source
  const iconsDist = resolve(ROOT, "../packages/icons/dist/esm/index.js")
  const iconsSrc = resolve(ROOT, "../packages/icons/src/index.ts")
  const commerceIconsEntry = existsSync(iconsDist) ? iconsDist : iconsSrc

  const singletons: Record<string, string> = {
    "@hanzo/gui": require.resolve("@hanzo/gui"),
    "@hanzogui/core": require.resolve("@hanzogui/core"),
    "@hanzogui/web": require.resolve("@hanzogui/web"),
    "@hanzogui/lucide-icons-2": require.resolve("@hanzogui/lucide-icons-2"),
    "@hanzogui/next-theme": require.resolve("@hanzogui/next-theme"),
    "@mdx-js/react": require.resolve("@mdx-js/react"),
  }

  return {
    name: "site-resolve",
    setup(build) {
      build.onResolve({ filter: /^react$/ }, () => ({ path: reactEntry }))
      build.onResolve({ filter: /^react\/jsx-runtime$/ }, () => ({ path: reactJsxEntry }))
      build.onResolve({ filter: /^react\/jsx-dev-runtime$/ }, () => ({ path: reactJsxDevEntry }))
      build.onResolve({ filter: /^react-dom$/ }, () => ({ path: reactDomEntry }))
      build.onResolve({ filter: /^react-dom\/client$/ }, () => ({ path: reactDomClientEntry }))
      build.onResolve({ filter: /^react-native$/ }, () => ({ path: rnwEntry }))
      build.onResolve({ filter: /^react-native-svg$/ }, () => ({ path: rnSvgEntry }))
      build.onResolve({ filter: /^@hanzogui\/config\/v5$/ }, () => ({ path: guiConfigV5 }))
      build.onResolve({ filter: /^@hanzo\/commerce-icons$/ }, () => ({ path: commerceIconsEntry }))

      for (const [pkg, resolved] of Object.entries(singletons)) {
        const escaped = pkg.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
        build.onResolve({ filter: new RegExp(`^${escaped}$`) }, () => ({ path: resolved }))
      }

      build.onResolve({ filter: /^react-hook-form$/ }, (args) => ({
        path: args.path,
        namespace: "rhf-shim",
      }))
      build.onLoad({ filter: /.*/, namespace: "rhf-shim" }, () => ({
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

      build.onResolve({ filter: /^@hanzo\/font\/css$/ }, () => ({
        path: require.resolve("@hanzo/font/css"),
      }))
      build.onResolve({ filter: /^@hanzo\/ui\/theme\.css$/ }, () => ({
        path: require.resolve("@hanzo/ui/theme.css"),
      }))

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
  title,
  description,
  jsEntry,
  cssEntries,
  preloadChunks,
}: {
  title: string
  description: string
  jsEntry: string
  cssEntries: string[]
  preloadChunks: string[]
}): string {
  return `<!doctype html>
<html lang="en" class="dark t_dark">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>${escapeHtml(title)}</title>
    <meta name="description" content="${escapeHtml(description)}" />
    <meta property="og:site_name" content="Hanzo Commerce" />
    <meta property="og:type" content="website" />
    <meta property="og:title" content="${escapeHtml(title)}" />
    <meta property="og:description" content="${escapeHtml(description)}" />
    <link rel="icon" href="/favicon.ico" />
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

export function writeSiteShells({
  jsEntry,
  cssEntries,
  preloadChunks,
  routes,
}: {
  jsEntry: string
  cssEntries: string[]
  preloadChunks: string[]
  routes: MdxRouteEntry[]
}): void {
  const rootHtml = renderHtmlShell({
    title: config.titleSuffix,
    description: config.description,
    jsEntry,
    cssEntries,
    preloadChunks,
  })
  writeFileSync(join(OUT, "index.html"), rootHtml)
  writeFileSync(join(OUT, "404.html"), rootHtml)

  const callbackDir = join(OUT, "auth", "callback")
  mkdirSync(callbackDir, { recursive: true })
  writeFileSync(join(callbackDir, "index.html"), rootHtml)

  for (const r of routes) {
    const pageTitle = extractMdxTitle(r.filePath)
    const fullTitle = pageTitle ? `${pageTitle} - ${config.titleSuffix}` : config.titleSuffix
    const routeHtml = renderHtmlShell({
      title: fullTitle,
      description: config.description,
      jsEntry,
      cssEntries,
      preloadChunks,
    })
    const dir = join(OUT, r.route.replace(/^\/+/, ""))
    mkdirSync(dir, { recursive: true })
    writeFileSync(join(dir, "index.html"), routeHtml)
  }

  const baseUrl = (process.env.NEXT_PUBLIC_BASE_URL || "https://commerce.hanzo.ai").replace(/\/+$/, "")
  const sitemapUrls = ["/", ...routes.map((r) => r.route)]
  const sitemapXml = `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
${sitemapUrls.map((u) => `  <url><loc>${escapeHtml(`${baseUrl}${u === "/" ? "" : u}`)}</loc></url>`).join("\n")}
</urlset>
`
  writeFileSync(join(OUT, "sitemap.xml"), sitemapXml)
  writeFileSync(
    join(OUT, "robots.txt"),
    `User-agent: *\nAllow: /\nSitemap: ${baseUrl}/sitemap.xml\n`,
  )
}

function precompress(dir: string): number {
  const compressible = new Set([".js", ".css", ".html", ".svg", ".json", ".txt", ".xml"])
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

export function getEsbuildOptions(routes: MdxRouteEntry[], dev = false): esbuild.BuildOptions {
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
    publicPath: "/assets/",
    preserveSymlinks: false,
    resolveExtensions: RESOLVE_EXTS,
    loader: LOADERS,
    alias: {
      "@": ROOT,
    },
    define,
    banner: {
      js: `globalThis.process ??= { env: ${JSON.stringify(publicEnv)} };`,
    },
    plugins: [createMdxPlugin(routes), createResolvePlugin()],
  }
}

export async function runProductionBuild(): Promise<void> {
  const t0 = performance.now()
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

  const result = await esbuild.build(getEsbuildOptions(routes, false))
  const outputMap = result.metafile?.outputs ?? {}
  const outputs = Object.entries(outputMap)
  const entryOut = outputs.find(([, meta]) =>
    meta.entryPoint?.replace(/\\/g, "/").endsWith("src/main.tsx"),
  )
  if (!entryOut) {
    throw new Error("Could not find src/main.tsx entry in esbuild metafile outputs")
  }
  const [entryPath, entryMeta] = entryOut
  const jsEntry = `/${entryPath.slice(entryPath.indexOf("assets/"))}`

  const cssEntries: string[] = []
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

  writeSiteShells({ jsEntry, cssEntries, preloadChunks, routes })
  const compressed = precompress(OUT)
  const elapsed = ((performance.now() - t0) / 1000).toFixed(2)
  console.log(
    `@hanzo/commerce-site esbuild complete in ${elapsed}s -> ${OUT} (entry=${jsEntry}, css=${cssEntries.join(",")}, mdxRoutes=${routes.length}, preloads=${preloadChunks.length}, precompressed=${compressed})`,
  )
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  runProductionBuild().catch((err) => {
    console.error(err)
    process.exit(1)
  })
}
