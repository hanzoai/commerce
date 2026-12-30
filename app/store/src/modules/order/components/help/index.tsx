import { listPageHandles } from "@lib/data/pages"
import { useStoreData } from "@lib/hooks/use-store-data"
import { Heading } from "@hanzo/commerce-ui"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import React from "react"

const Help = () => {
  const { data: pages } = useStoreData(listPageHandles, [], ["pages"])
  if (!pages?.has("contact")) return null

  return (
    <div className="mt-6">
      <Heading className="text-base-semi">Need help?</Heading>
      <div className="text-base-regular my-2">
        <ul className="gap-y-2 flex flex-col">
          <li>
            <LocalizedClientLink href="/contact">Contact</LocalizedClientLink>
          </li>
          <li>
            <LocalizedClientLink href="/contact">
              Returns & Exchanges
            </LocalizedClientLink>
          </li>
        </ul>
      </div>
    </div>
  )
}

export default Help
