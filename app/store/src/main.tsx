import React from "react"
import { createRoot } from "react-dom/client"
import { setRuntimeConfig, type RuntimeEnv } from "@lib/runtime-env"
import App from "./spa/App"

async function boot() {
  // Optional runtime override via /config.json when deployed as a generic white-label build.
  if (typeof window !== "undefined" && !window.__STORE_CONFIG__) {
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
