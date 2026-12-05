import { StrictMode } from "react"
import { createRoot } from "react-dom/client"

import "@/app/globals.css"
import Providers from "@/providers"
import { App } from "./App"

const root = document.getElementById("root")
if (!root) {
  throw new Error("Missing #root mount element")
}

createRoot(root).render(
  <StrictMode>
    <Providers>
      <App />
    </Providers>
  </StrictMode>,
)
