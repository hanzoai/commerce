import { signout } from "@lib/data/customer"
import { convertToLocale } from "@lib/util/money"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { isTestOrder } from "@modules/order/lib/shown"
import { HttpTypes } from "@hanzo/commerce-types"

const Overview = ({
  customer,
  orders,
}: {
  customer: HttpTypes.StoreCustomer
  orders: HttpTypes.StoreOrder[] | null
}) => (
  <div data-testid="overview-page-wrapper">
    <div className="text-xl-semi mb-4">
      <span data-testid="welcome-message" data-value={customer.first_name}>
        Hello {customer.first_name}
      </span>
    </div>
    <div className="flex flex-col items-start gap-y-4 py-8 border-t border-gray-200">
      <span className="text-small-regular text-ui-fg-base">
        Signed in as:{" "}
        <span
          className="font-semibold"
          data-testid="customer-email"
          data-value={customer.email}
        >
          {customer.email}
        </span>
      </span>
      <button
        type="button"
        className="underline text-base-regular"
        onClick={() => signout()}
        data-testid="logout-button"
      >
        Log out
      </button>
    </div>
    {orders && (
      <div className="flex flex-col gap-y-2 py-8 border-t border-gray-200">
        <h2 className="text-large-semi">Your orders</h2>
        {orders.length === 0 && (
          <span className="text-small-regular">No orders yet.</span>
        )}
        {orders.map((order) => (
          <LocalizedClientLink
            key={order.id}
            href={`/order/${order.id}/confirmed`}
            className="text-base-regular underline"
            data-testid="order-row"
          >
            {isTestOrder(order) && "Test order · "}
            {new Date(order.created_at).toLocaleDateString()} ·{" "}
            {order.items?.map((i) => i.product_title).join(", ")} ·{" "}
            {convertToLocale({
              amount: order.total,
              currency_code: order.currency_code,
            })}
          </LocalizedClientLink>
        ))}
      </div>
    )}
  </div>
)

export default Overview
