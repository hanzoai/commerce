import { Metadata } from "next"

import { parseCatalogState } from "@lib/util/catalog-url"
import StoreTemplate from "@modules/store/templates"

export const metadata: Metadata = {
  title: "Store",
  description: "Explore all of our products.",
}

type Params = {
  searchParams: Promise<Record<string, string | string[] | undefined>>
  params: Promise<{
    countryCode: string
  }>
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
