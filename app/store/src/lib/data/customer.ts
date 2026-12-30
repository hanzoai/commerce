import { sdk } from "@lib/config"
import { HttpTypes } from "@hanzo/commerce-types"
import { endSession } from "@lib/iam"
import { getAuthHeaders, removeCartId, revalidateCacheTag } from "./cookies"

export const retrieveCustomer =
  async (): Promise<HttpTypes.StoreCustomer | null> => {
    const headers = await getAuthHeaders()

    if (!headers) return null

    return await sdk.client
      .fetch<{ customer: HttpTypes.StoreCustomer }>(`/store/customers/me`, {
        method: "GET",
        headers,
      })
      .then(({ customer }) => customer)
      .catch(() => null)
  }

export async function signout() {
  await removeCartId()
  await revalidateCacheTag("carts")
  await endSession()
}
