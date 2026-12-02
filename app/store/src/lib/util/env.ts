import { resolveConfiguredBaseUrl } from "@lib/config-url"

export const getBaseURL = () => {
  return resolveConfiguredBaseUrl() || "https://localhost:8000"
}
