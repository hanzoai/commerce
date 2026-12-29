import { signout } from "@lib/data/customer"
import { HttpTypes } from "@hanzo/commerce-types"

const Overview = ({ customer }: { customer: HttpTypes.StoreCustomer }) => (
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
  </div>
)

export default Overview
