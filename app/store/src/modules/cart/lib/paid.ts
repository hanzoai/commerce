/**
 * A basket that says it is completed has been paid, perhaps on a hosted checkout
 * the buyer never came back from. It is done with: this is where its order is
 * shown, or null when an order page is already open.
 */
export function paidOrderRoute(cartId: string, pathname: string): string | null {
  const [country] = pathname.split("/").filter(Boolean)
  if (pathname.includes("/order/")) return null
  const region = /^[a-z]{2}$/i.test(country ?? "") ? `/${country}` : ""
  return `${region}/order/${cartId}/confirmed`
}
