import { clx } from "@hanzo/commerce-ui"

import { HttpTypes } from "@hanzo/commerce-types"
import { convertToLocale } from "@lib/util/money"
import { getPercentageDiff } from "@lib/util/get-percentage-diff"
import {
  lowestPrice,
  priceOf,
  pricesDiffer,
} from "@modules/products/lib/price"

const TAX = { included: "Includes tax", excluded: "Excludes tax" } as const

/** The market price as the API states it: amount, sale, and tax when stated. */
export default function ProductPrice({
  product,
  variant,
}: {
  product: HttpTypes.StoreProduct
  variant?: HttpTypes.StoreProductVariant
}) {
  const price = variant ? priceOf(variant) : lowestPrice(product.variants)

  if (!price) {
    return (
      <p className="text-ui-fg-subtle" data-testid="product-price-unavailable">
        Price not available in this market.
      </p>
    )
  }

  const money = (amount: number) =>
    convertToLocale({ amount, currency_code: price.currency })

  return (
    <div className="flex flex-col text-ui-fg-base">
      <span
        className={clx("text-xl-semi", {
          "text-ui-fg-interactive": price.onSale,
        })}
      >
        {!variant && pricesDiffer(product.variants) && "From "}
        <span data-testid="product-price" data-value={price.amount}>
          {money(price.amount)}
        </span>
      </span>
      {price.tax && (
        <span className="text-small-regular text-ui-fg-subtle" data-testid="product-tax">
          {TAX[price.tax]}
        </span>
      )}
      {price.onSale && price.originalAmount !== null && (
        <>
          <p>
            <span className="text-ui-fg-subtle">Original: </span>
            <span
              className="line-through"
              data-testid="original-product-price"
              data-value={price.originalAmount}
            >
              {money(price.originalAmount)}
            </span>
          </p>
          <span className="text-ui-fg-interactive">
            -{getPercentageDiff(price.originalAmount, price.amount)}%
          </span>
        </>
      )}
    </div>
  )
}
