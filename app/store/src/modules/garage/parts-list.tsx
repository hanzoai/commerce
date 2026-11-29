import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { HttpTypes } from "@hanzo/commerce-types"
import { verdictView, type EligibleRow } from "./verdict"

const tone = {
  fit: "border-ui-border-strong",
  conditional: "border-ui-border-base",
  unconfirmed: "border-dashed border-ui-border-base text-ui-fg-subtle",
} as const

/**
 * Eligible parts for one vehicle, each with its verdict said plainly. Only a
 * part the catalogue can name is listed; the page counts the rest.
 */
export default function PartsList({
  rows,
  products,
}: {
  rows: EligibleRow[]
  /** Products the catalogue resolved, by id. */
  products: Map<string, HttpTypes.StoreProduct>
}) {
  return (
    <ul className="grid gap-3" data-testid="parts-list">
      {rows.map((row) => {
        const view = verdictView(row)
        if (!view) return null
        const product = products.get(row.productId)
        // A part the catalogue cannot name is not offered as a fit.
        if (!product) return null
        const variant = product.variants?.find((v) => v.id === row.variantId)
        return (
          <li
            key={row.id}
            className={`border p-4 ${tone[view.tone]}`}
            data-testid="part"
            data-verdict={row.verdict}
          >
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <p className="font-semibold">
                <LocalizedClientLink href={`/products/${product.handle}`} className="hover:underline">
                    {product.title}
                  </LocalizedClientLink>
                {variant?.title && <span className="font-normal"> · {variant.title}</span>}
              </p>
              <p className="txt-small-plus" data-testid="part-verdict">
                {view.label}
              </p>
            </div>
            {view.conditions && (
              <p className="mt-2 txt-small" data-testid="part-conditions">
                Conditions: {view.conditions}
              </p>
            )}
            {row.exceptVariants && row.exceptVariants.length > 0 && (
              <p className="mt-2 txt-small text-ui-fg-subtle">
                Not every variant fits: {row.exceptVariants.join(", ")} {row.exceptVariants.length > 1 ? "are" : "is"} excluded.
              </p>
            )}
          </li>
        )
      })}
    </ul>
  )
}
