"use client"

import { HttpTypes } from "@hanzo/commerce-types"
import { specifications, type Detail } from "@modules/products/lib/details"

import Accordion from "./accordion"

type ProductTabsProps = {
  product: HttpTypes.StoreProduct
}

/**
 * What the product states about itself, from its own fields. The section exists
 * only when there are facts. Lead time, shipping and installation are not shown:
 * the storefront product type has no field for them yet (see lib/details.ts).
 */
const ProductTabs = ({ product }: ProductTabsProps) => {
  const tabs = [
    { label: "Specifications", rows: specifications(product) },
  ].filter((t) => t.rows.length > 0)

  if (tabs.length === 0) return null

  return (
    <div className="w-full" data-testid="product-details">
      <Accordion type="multiple" defaultValue={tabs.map((t) => t.label)}>
        {tabs.map((tab) => (
          <Accordion.Item key={tab.label} title={tab.label} value={tab.label}>
            <Rows rows={tab.rows} />
          </Accordion.Item>
        ))}
      </Accordion>
    </div>
  )
}

const Rows = ({ rows }: { rows: Detail[] }) => (
  <dl className="text-small-regular grid gap-y-4 py-6">
    {rows.map((r) => (
      <div key={r.key} data-testid={`detail-${r.key}`}>
        <dt className="font-semibold">{r.label}</dt>
        <dd className="whitespace-pre-line">{r.value}</dd>
      </div>
    ))}
  </dl>
)

export default ProductTabs
