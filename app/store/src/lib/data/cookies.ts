const JWT_KEY = "_hanzo_jwt"
const CART_KEY = "_hanzo_cart_id"
const CACHE_ID_KEY = "_hanzo_cache_id"

type TagListener = (tag: string) => void
const tagListeners = new Set<TagListener>()

export function subscribeCacheTag(
  tags: string[],
  listener: () => void
): () => void {
  const allowed = new Set(tags)
  const handler: TagListener = (tag) => {
    if (allowed.has("*") || allowed.has(tag)) {
      listener()
    }
  }
  tagListeners.add(handler)
  return () => {
    tagListeners.delete(handler)
  }
}

export function readBrowserCookie(name: string): string | undefined {
  if (typeof document === "undefined") return undefined
  const prefix = `${encodeURIComponent(name)}=`
  const parts = document.cookie ? document.cookie.split("; ") : []
  for (const part of parts) {
    if (part.startsWith(prefix)) {
      try {
        return decodeURIComponent(part.slice(prefix.length))
      } catch {
        return part.slice(prefix.length)
      }
    }
  }
  return undefined
}

export function writeBrowserCookie(
  name: string,
  value: string,
  maxAgeSeconds: number
): void {
  if (typeof document === "undefined") return
  const secure =
    typeof window !== "undefined" && window.location.protocol === "https:"
      ? "; Secure"
      : ""
  document.cookie = `${encodeURIComponent(name)}=${encodeURIComponent(
    value
  )}; Max-Age=${maxAgeSeconds}; Path=/; SameSite=Lax${secure}`
}

export function removeBrowserCookie(name: string): void {
  if (typeof document === "undefined") return
  document.cookie = `${encodeURIComponent(name)}=; Max-Age=0; Path=/; SameSite=Lax`
}

function readStorage(key: string): string | undefined {
  try {
    if (typeof window !== "undefined" && window.localStorage) {
      return window.localStorage.getItem(key) ?? undefined
    }
  } catch {}
  return undefined
}

function writeStorage(key: string, value: string): void {
  try {
    if (typeof window !== "undefined" && window.localStorage) {
      window.localStorage.setItem(key, value)
    }
  } catch {}
}

function removeStorage(key: string): void {
  try {
    if (typeof window !== "undefined" && window.localStorage) {
      window.localStorage.removeItem(key)
    }
  } catch {}
}

/** The signed-in shopper's header, or null for a guest. */
export const getAuthHeaders = async (): Promise<{
  authorization: string
} | null> => {
  const token = readBrowserCookie(JWT_KEY) ?? readStorage(JWT_KEY)
  if (!token) {
    return null
  }
  return { authorization: `Bearer ${token}` }
}

export const getCacheTag = async (tag: string): Promise<string> => {
  let cacheId = readBrowserCookie(CACHE_ID_KEY) ?? readStorage(CACHE_ID_KEY)
  if (!cacheId && typeof crypto !== "undefined" && "randomUUID" in crypto) {
    cacheId = crypto.randomUUID()
    writeBrowserCookie(CACHE_ID_KEY, cacheId, 60 * 60 * 24)
    writeStorage(CACHE_ID_KEY, cacheId)
  }
  return cacheId ? `${tag}-${cacheId}` : tag
}

export const getCacheOptions = async (
  _tag: string
): Promise<Record<string, never>> => {
  return {}
}

export const revalidateCacheTag = async (tag: string): Promise<void> => {
  for (const listener of tagListeners) {
    listener(tag)
  }
}

export const setAuthToken = async (token: string) => {
  writeBrowserCookie(JWT_KEY, token, 60 * 60 * 24 * 7)
  writeStorage(JWT_KEY, token)
}

export const removeAuthToken = async () => {
  removeBrowserCookie(JWT_KEY)
  removeStorage(JWT_KEY)
}

export const getCartId = async (): Promise<string | undefined> => {
  return readBrowserCookie(CART_KEY) ?? readStorage(CART_KEY)
}

export const setCartId = async (cartId: string) => {
  writeBrowserCookie(CART_KEY, cartId, 60 * 60 * 24 * 7)
  writeStorage(CART_KEY, cartId)
}

export const removeCartId = async () => {
  removeBrowserCookie(CART_KEY)
  removeStorage(CART_KEY)
}
