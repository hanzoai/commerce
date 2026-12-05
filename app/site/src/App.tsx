import { useEffect, useState, type ComponentType } from "react"
import { MDXProvider } from "@mdx-js/react"
import { Text, YStack } from "@hanzo/gui"
import { mdxRoutes, type MdxPageModule } from "virtual:mdx-routes"

import AuthCallbackPage from "@/app/auth/callback/page"
import NotFoundPage from "@/app/not-found"
import * as docs from "@/components/docs"
import Homepage from "@/components/homepage"
import { SiteShell } from "@/components/shell"
import { config } from "@/config"
import { usePathname } from "@/lib/router"

const mdxComponents = docs as unknown as Record<string, ComponentType<any>>

function LearnPageView({
  pathname,
  loader,
}: {
  pathname: string
  loader: () => Promise<MdxPageModule>
}) {
  const [mod, setMod] = useState<MdxPageModule | null>(null)
  const [err, setErr] = useState<string | null>(null)

  useEffect(() => {
    let active = true
    setMod(null)
    setErr(null)
    loader()
      .then((loaded) => {
        if (!active) return
        setMod(loaded)
        const pageTitle = loaded.metadata?.title
        document.title = pageTitle
          ? `${pageTitle} - ${config.titleSuffix}`
          : config.titleSuffix
      })
      .catch((e: unknown) => {
        if (!active) return
        setErr(e instanceof Error ? e.message : "Failed to load documentation page")
      })
    return () => {
      active = false
    }
  }, [pathname, loader])

  const PageContent = mod?.default

  return (
    <SiteShell stickyNav prose>
      {err ? (
        <YStack gap="$3" py="$8">
          <Text fontSize="$6" fontWeight="500" color="$color">
            Unable to load page
          </Text>
          <Text fontSize="$3" color="$color11">
            {err}
          </Text>
        </YStack>
      ) : PageContent ? (
        <MDXProvider components={mdxComponents}>
          <PageContent components={mdxComponents} />
        </MDXProvider>
      ) : (
        <YStack py="$8">
          <Text fontSize="$3" color="$color11">
            Loading documentation…
          </Text>
        </YStack>
      )}
    </SiteShell>
  )
}

export function App() {
  const pathname = usePathname()

  useEffect(() => {
    if (pathname === "/") {
      document.title = config.titleSuffix
    }
  }, [pathname])

  if (pathname === "/") {
    return (
      <SiteShell>
        <Homepage />
      </SiteShell>
    )
  }

  if (pathname === "/auth/callback") {
    return (
      <SiteShell>
        <AuthCallbackPage />
      </SiteShell>
    )
  }

  const loader = mdxRoutes[pathname]
  if (loader) {
    return <LearnPageView pathname={pathname} loader={loader} />
  }

  return <NotFoundPage />
}
