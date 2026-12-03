import type { ReactNode } from "react"
import { GuiProvider } from "@hanzo/gui"
import config from "@hanzo/ui/gui-config"

const Providers = ({ children }: { children?: ReactNode }) => (
  <GuiProvider config={config} defaultTheme="light">
    {children}
  </GuiProvider>
)

export default Providers
