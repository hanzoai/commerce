declare module "*.mdx" {
  import type { ComponentType } from "react"
  export const metadata: { title?: string; description?: string } | undefined
  export const frontmatter: Record<string, unknown>
  const MDXContent: ComponentType<{ components?: Record<string, ComponentType<any>> }>
  export default MDXContent
}
