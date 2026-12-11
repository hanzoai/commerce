import React from "react"
import { createRoot } from "react-dom/client"
import { setRuntimeConfig, type RuntimeEnv } from "@lib/runtime-env"
import App from "./spa/App"
import "./styles/globals.css"

async function boot() {
  // Fallback runtime config fetch if not already bootstrapped by the `spa` HTML shell.
  if (
    typeof window !== "undefined" &&
    !window.__STORE_CONFIG__ &&
    !window.__HANZO_SPA_CONFIG__
  ) {
    try {
      const res = await fetch("/config.json", { cache: "no-store" })
      if (res.ok) {
        const cfg = (await res.json()) as RuntimeEnv
        if (cfg && typeof cfg === "object") {
          setRuntimeConfig(cfg)
        }
      }
    } catch {}
  }

  const el = document.getElementById("root")
  if (el) {
    createRoot(el).render(<App />)
  }
}

boot()
