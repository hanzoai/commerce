import { resolveCommerceApiUrl, resolveDefaultRegion } from "@lib/config-url"
import { regionOf } from "@lib/util/catalogue"
import { storefrontHeaders } from "@modules/garage/token"
import { v1Path } from "@hanzo/commerce-sdk/v1-path"
import { HttpTypes } from "@hanzo/commerce-types"
import { NextRequest, NextResponse } from "next/server"

const regionMapCache = {
  regionMap: new Map<string, HttpTypes.StoreRegion>(),
  regionMapUpdated: Date.now(),
}

/**
 * Country code -> region, from the org's store (`GET /store/current`, read with
 * the storefront token): the countries it sells to, in its currency. Edge code,
 * so a plain fetch rather than the SDK client.
 */
async function getRegionMap(cacheId: string) {
  const { regionMap, regionMapUpdated } = regionMapCache
  const backendUrl = resolveCommerceApiUrl()

  if (
    !regionMap.keys().next().value ||
    regionMapUpdated < Date.now() - 3600 * 1000
  ) {
    const headers = storefrontHeaders(process.env)
    if (!headers) {
      throw new Error(
        "Middleware.ts: HANZO_COMMERCE_STOREFRONT_TOKEN is not set, so the store's countries cannot be read."
      )
    }
    const { store } = await fetch(
      `${backendUrl}${v1Path(backendUrl, "/store/current")}`,
      {
        headers,
        next: {
          revalidate: 3600,
          tags: [`regions-${cacheId}`],
        },
        cache: "force-cache",
      }
    ).then(async (response) => {
      const json = await response.json()

      if (!response.ok) {
        throw new Error(json.message || json.error || response.statusText)
      }

      return json as { store: HttpTypes.StoreCatalogueStore }
    })

    const region = regionOf(store)
    if (!region.countries?.length) {
      throw new Error(
        "Middleware.ts: the store names no countries it sells to. Set them on the store (PATCH /store/:id {\"countries\": [...]})."
      )
    }

    regionMapCache.regionMap = new Map()
    region.countries.forEach((c) => {
      regionMapCache.regionMap.set(c.iso_2 ?? "", region)
    })

    regionMapCache.regionMapUpdated = Date.now()
  }

  return regionMapCache.regionMap
}

/**
 * Fetches regions from the commerce backend and sets the region cookie.
 * @param request
 * @param response
 */
async function getCountryCode(
  request: NextRequest,
  regionMap: Map<string, HttpTypes.StoreRegion | number>
) {
  try {
    let countryCode

    const vercelCountryCode = request.headers
      .get("x-vercel-ip-country")
      ?.toLowerCase()

    const urlCountryCode = request.nextUrl.pathname.split("/")[1]?.toLowerCase()

    const defaultRegion = resolveDefaultRegion()
    if (urlCountryCode && regionMap.has(urlCountryCode)) {
      countryCode = urlCountryCode
    } else if (vercelCountryCode && regionMap.has(vercelCountryCode)) {
      countryCode = vercelCountryCode
    } else if (regionMap.has(defaultRegion)) {
      countryCode = defaultRegion
    } else if (regionMap.keys().next().value) {
      countryCode = regionMap.keys().next().value
    }

    return countryCode
  } catch (error) {
    if (process.env.NODE_ENV === "development") {
      console.error(
        "Middleware.ts: Error getting the country code. Did you set up regions in your admin and define a HANZO_COMMERCE_API_URL environment variable?"
      )
    }
  }
}

/**
 * Middleware to handle region selection and onboarding status.
 */
export async function middleware(request: NextRequest) {
  let redirectUrl = request.nextUrl.href

  let response = NextResponse.redirect(redirectUrl, 307)

  let cacheIdCookie = request.cookies.get("_hanzo_cache_id")

  let cacheId = cacheIdCookie?.value || crypto.randomUUID()

  const regionMap = await getRegionMap(cacheId)

  const countryCode = regionMap && (await getCountryCode(request, regionMap))

  const urlHasCountryCode =
    countryCode && request.nextUrl.pathname.split("/")[1].includes(countryCode)

  // if one of the country codes is in the url and the cache id is set, return next
  if (urlHasCountryCode && cacheIdCookie) {
    return NextResponse.next()
  }

  // if one of the country codes is in the url and the cache id is not set, set the cache id and redirect
  if (urlHasCountryCode && !cacheIdCookie) {
    response.cookies.set("_hanzo_cache_id", cacheId, {
      maxAge: 60 * 60 * 24,
    })

    return response
  }

  // check if the url is a static asset
  if (request.nextUrl.pathname.includes(".")) {
    return NextResponse.next()
  }

  const redirectPath =
    request.nextUrl.pathname === "/" ? "" : request.nextUrl.pathname

  const queryString = request.nextUrl.search ? request.nextUrl.search : ""

  // If no country code is set, we redirect to the relevant region.
  if (!urlHasCountryCode && countryCode) {
    redirectUrl = `${request.nextUrl.origin}/${countryCode}${redirectPath}${queryString}`
    response = NextResponse.redirect(`${redirectUrl}`, 307)
  } else if (!urlHasCountryCode && !countryCode) {
    // The store sells to no country this request can be served in.
    return new NextResponse(
      "This store names no countries it sells to.",
      { status: 500 }
    )
  }

  return response
}

export const config = {
  matcher: [
    "/((?!api|_next/static|_next/image|favicon.ico|images|assets|png|svg|jpg|jpeg|gif|webp).*)",
  ],
}
