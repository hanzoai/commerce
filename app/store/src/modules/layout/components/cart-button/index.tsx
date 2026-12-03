import { retrieveCart } from "@lib/data/cart"
import { useStoreData } from "@lib/hooks/use-store-data"
import CartDropdown from "../cart-dropdown"

export default function CartButton() {
  const { data: cart } = useStoreData(
    () => retrieveCart().catch(() => null),
    [],
    ["carts"]
  )

  return <CartDropdown cart={cart ?? null} />
}
