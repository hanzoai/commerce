"use client"

import { Button } from "@hanzo/commerce-ui"
import Spinner from "@modules/common/icons/spinner"

/** A payment not yet reported: what the buyer sees while and after waiting. */
const OrderPending = ({ waiting, again }: { waiting: boolean; again: () => void }) => (
  <div
    className="flex flex-col gap-4 items-center justify-center py-24 content-container text-center"
    data-testid="order-pending"
  >
    {waiting && <Spinner size={36} />}
    <p className="text-base-regular">
      Your payment is still being confirmed. Check again in a moment and do not pay again.
    </p>
    {!waiting && (
      <Button size="large" onClick={again} data-testid="check-payment-button">
        Check payment status
      </Button>
    )}
  </div>
)

export default OrderPending
