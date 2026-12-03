import { listCartShippingMethods } from "@lib/data/fulfillment"
import { listCartPaymentMethods } from "@lib/data/payment"
import { useStoreData } from "@lib/hooks/use-store-data"
import { HttpTypes } from "@hanzo/commerce-types"
import Addresses from "@modules/checkout/components/addresses"
import Payment from "@modules/checkout/components/payment"
import Review from "@modules/checkout/components/review"
import Shipping from "@modules/checkout/components/shipping"

export default function CheckoutForm({
  cart,
  customer,
}: {
  cart: HttpTypes.StoreCart | null
  customer: HttpTypes.StoreCustomer | null
}) {
  const cartId = cart?.id
  const regionId = cart?.region?.id ?? ""

  const { data } = useStoreData(
    async () => {
      if (!cartId) return null
      const [shippingMethods, paymentMethods] = await Promise.all([
        listCartShippingMethods(cartId),
        listCartPaymentMethods(regionId),
      ])
      return { shippingMethods, paymentMethods }
    },
    [cartId, regionId],
    ["fulfillment", "carts"]
  )

  if (!cart || !data?.shippingMethods || !data?.paymentMethods) {
    return null
  }

  return (
    <div className="w-full grid grid-cols-1 gap-y-8">
      <Addresses cart={cart} customer={customer} />
      <Shipping cart={cart} availableShippingMethods={data.shippingMethods} />
      <Payment cart={cart} availablePaymentMethods={data.paymentMethods} />
      <Review cart={cart} />
    </div>
  )
}
