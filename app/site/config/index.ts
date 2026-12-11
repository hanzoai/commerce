declare global {
  interface Window {
    __HANZO_SPA_CONFIG__?: Record<string, string>
  }
}

function readPublicEnv(spaKey: string, nextKey: string): string {
  if (typeof window !== "undefined") {
    const val = window.__HANZO_SPA_CONFIG__?.[spaKey]
    if (val) return val
  }
  if (typeof process !== "undefined" && process.env) {
    return process.env[spaKey] || process.env[nextKey] || ""
  }
  return ""
}

const baseUrl = (
  readPublicEnv("SPA_BASE_URL", "NEXT_PUBLIC_BASE_URL") || "https://commerce.hanzo.ai"
).replace(/\/+$/, "")

export const config = {
  titleSuffix: "Hanzo Commerce Documentation",
  description:
    "Explore and learn how to use Hanzo Commerce. AI-powered commerce infrastructure for modern businesses.",
  baseUrl,
  basePath: readPublicEnv("SPA_BASE_PATH", "NEXT_PUBLIC_BASE_PATH") || undefined,
  project: {
    title: "Documentation",
    key: "book",
  },
  logo: `/images/logo.png`,
  breadcrumbOptions: {
    startItems: [
      {
        title: "Documentation",
        link: "/",
      },
    ],
  },
}
