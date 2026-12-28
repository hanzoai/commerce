import { getRuntimeEnv, type RuntimeEnv } from "./runtime-env.ts"

/**
 * The ONE brand seam. A storefront is white-labelled by configuration, never by
 * a fork: every value here is read from the environment at runtime and falls
 * back to the neutral Hanzo Commerce brand. Nothing merchant-specific lives in
 * the source tree.
 *
 *   STORE_BRAND_NAME          display name (header, footer, document title)
 *   STORE_BRAND_LOGO_URL      absolute or root-relative image URL; text name when unset
 *   STORE_BRAND_ACCENT        CSS colour for the accent (links on hover, hero button)
 *   STORE_BRAND_ON_ACCENT     CSS colour of text on an accent-filled button (default white)
 *   STORE_BRAND_BG            CSS colour for the header/footer surface
 *   STORE_BRAND_FG            CSS colour for text on that surface
 *   STORE_BRAND_NAV           JSON [{"label":"Shop","href":"/store"}] primary links
 *   STORE_BRAND_FOOTER_LINKS  JSON [{"label":"Docs","href":"https://…"}]
 *   STORE_BRAND_PAGES         JSON {"support","privacy","terms"} hrefs of the pages the account
 *                             screens link to; a link with no href is not rendered
 *   STORE_BRAND_HERO          JSON {"title","subtitle","imageUrl","cta":{"label","href"},"promise"}
 *                             promise: one short line under the button; nothing is shown when unset
 *   STORE_BRAND_DESCRIPTION   meta description
 *   STORE_BRAND_SEARCH_PATH   path (after the country code) of the search page; no search
 *                             entry is rendered when unset, because none is promised
 *   STORE_BRAND_MENU_LABEL    heading of the collections mega menu
 *
 * A malformed JSON value is ignored, not guessed at: the default stands.
 */

export type BrandLink = { label: string; href: string }

export type Brand = {
  name: string
  logoUrl: string | null
  description: string
  colors: { accent: string; onAccent: string; bg: string; fg: string }
  nav: BrandLink[]
  footerLinks: BrandLink[]
  pages: Pages
  menuLabel: string
  searchPath: string | null
  hero: {
    title: string
    subtitle: string
    imageUrl: string | null
    cta: BrandLink | null
    promise: string | null
  }
}

const json = <T>(raw: string | undefined, ok: (v: unknown) => v is T): T | null => {
  if (!raw) return null
  try {
    const v: unknown = JSON.parse(raw)
    return ok(v) ? v : null
  } catch {
    return null
  }
}

const isLink = (v: unknown): v is BrandLink =>
  !!v &&
  typeof (v as BrandLink).label === "string" &&
  typeof (v as BrandLink).href === "string"

const isLinks = (v: unknown): v is BrandLink[] => Array.isArray(v) && v.every(isLink)

type Pages = { support?: string; privacy?: string; terms?: string }

type HeroConfig = {
  title?: string
  subtitle?: string
  imageUrl?: string
  cta?: BrandLink
  promise?: string
}
const optText = (v: unknown) => v === undefined || typeof v === "string"
const isHero = (v: unknown): v is HeroConfig => {
  if (!v || typeof v !== "object" || Array.isArray(v)) return false
  const h = v as Record<string, unknown>
  return (
    optText(h.title) &&
    optText(h.subtitle) &&
    optText(h.imageUrl) &&
    optText(h.promise) &&
    (h.cta === undefined || isLink(h.cta))
  )
}

const isPages = (v: unknown): v is Pages => {
  if (!v || typeof v !== "object" || Array.isArray(v)) return false
  const p = v as Record<string, unknown>
  return optText(p.support) && optText(p.privacy) && optText(p.terms)
}

const DEFAULT_NAV: BrandLink[] = [{ label: "Store", href: "/store" }]

const DEFAULT_FOOTER: BrandLink[] = [
  { label: "GitHub", href: "https://github.com/hanzoai" },
  { label: "Documentation", href: "https://docs.hanzo.ai" },
  { label: "Source code", href: "https://github.com/hanzoai/commerce" },
]

export const getBrand = (env: RuntimeEnv = getRuntimeEnv()): Brand => {
  const name = env.STORE_BRAND_NAME || "Hanzo Commerce"
  const hero = json(env.STORE_BRAND_HERO, isHero)
  return {
    name,
    logoUrl: env.STORE_BRAND_LOGO_URL || null,
    description:
      env.STORE_BRAND_DESCRIPTION || "AI-powered commerce platform by Hanzo AI.",
    colors: {
      accent: env.STORE_BRAND_ACCENT || "#111827",
      onAccent: env.STORE_BRAND_ON_ACCENT || "#ffffff",
      bg: env.STORE_BRAND_BG || "#ffffff",
      fg: env.STORE_BRAND_FG || "#111827",
    },
    nav: json(env.STORE_BRAND_NAV, isLinks) ?? DEFAULT_NAV,
    footerLinks: json(env.STORE_BRAND_FOOTER_LINKS, isLinks) ?? DEFAULT_FOOTER,
    pages: json(env.STORE_BRAND_PAGES, isPages) ?? {},
    menuLabel: env.STORE_BRAND_MENU_LABEL || "Collections",
    searchPath: env.STORE_BRAND_SEARCH_PATH || null,
    hero: {
      title: hero?.title || "AI-Powered Commerce Platform",
      subtitle: hero?.subtitle || "Powered by Hanzo AI",
      imageUrl: hero?.imageUrl || null,
      promise: hero?.promise || null,
      cta:
        hero?.cta && isLink(hero.cta)
          ? hero.cta
          : hero
            ? null
            : { label: "View on GitHub", href: "https://github.com/hanzoai/commerce" },
    },
  }
}

/** An external link opens as itself; an internal one keeps the country prefix. */
export const isExternal = (href: string) => /^https?:\/\//.test(href)
