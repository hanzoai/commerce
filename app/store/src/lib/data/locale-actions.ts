import { sdk } from "@lib/config"
import {
  getAuthHeaders,
  getCartId,
  readBrowserCookie,
  revalidateCacheTag,
  writeBrowserCookie,
} from "./cookies"

const LOCALE_COOKIE_NAME = "_hanzo_locale"

export const getLocale = async (): Promise<string | null> => {
  return readBrowserCookie(LOCALE_COOKIE_NAME) ?? null
}

export const setLocaleCookie = async (locale: string) => {
  writeBrowserCookie(LOCALE_COOKIE_NAME, locale, 60 * 60 * 24 * 365)
}

export const updateLocale = async (localeCode: string): Promise<string> => {
  await setLocaleCookie(localeCode)

  const cartId = await getCartId()
  if (cartId) {
    const headers = {
      ...(await getAuthHeaders()),
    }
    await sdk.store.cart
      .update(cartId, { locale: localeCode }, {}, headers)
      .catch(() => null)
    await revalidateCacheTag("carts")
  }

  await revalidateCacheTag("products")
  await revalidateCacheTag("categories")
  await revalidateCacheTag("collections")

  return localeCode
}
