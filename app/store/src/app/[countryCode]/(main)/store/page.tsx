import { Metadata } from "next"

import { catalogHref, parseCatalogState } from "@lib/util/catalog-url"
import StoreTemplate from "@modules/store/templates"


type Params = {
  searchParams: Promise<Record<string, string | string[] | undefined>>
  params: Promise<{
    countryCode: string
  }>
}

/** One view, one canonical URL: `?page=1`, stray params and spacing collapse. */
export async function generateMetadata(props: Params): Promise<Metadata> {
  const { countryCode } = await props.params
  const state = parseCatalogState(await props.searchParams)
  return {
    title: "Store",
    description: "Explore all of our products.",
    alternates: {
      canonical: catalogHref(`/${countryCode}/store`, state, { page: state.page }),
    },
  }
}

export default async function StorePage(props: Params) {
  const params = await props.params
  const searchParams = await props.searchParams

  return (
    <StoreTemplate
      state={parseCatalogState(searchParams)}
      countryCode={params.countryCode}
    />
  )
}
