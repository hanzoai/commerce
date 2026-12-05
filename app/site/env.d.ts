declare module "virtual:mdx-routes" {
  import type { ComponentType } from "react"
  export type MdxPageModule = {
    default: ComponentType<{ components?: Record<string, ComponentType<any>> }>
    metadata?: { title?: string; description?: string }
  }
  export const mdxRoutes: Record<string, () => Promise<MdxPageModule>>
  export const mdxRouteList: string[]
}
