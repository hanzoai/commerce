import { resolveConfiguredBaseUrl } from "@lib/config-url"

export const getBaseURL = () => {
  return (
    resolveConfiguredBaseUrl() ||
    (typeof window !== "undefined" ? window.location.origin : "https://localhost:3410")
  )
}
