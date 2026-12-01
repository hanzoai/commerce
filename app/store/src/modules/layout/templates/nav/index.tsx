import { Suspense } from "react"

import { getBrand } from "@lib/brand"
import { listMenuCollections } from "@lib/data/menu-collections"
import { listRegions } from "@lib/data/regions"
import { listLocales } from "@lib/data/locales"
import { getLocale } from "@lib/data/locale-actions"
import { StoreRegion } from "@hanzo/commerce-types"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import BrandLinkView from "@modules/layout/components/brand-link"
import BrandMark from "@modules/layout/components/brand-mark"
import GarageNav from "@modules/garage/garage-nav"
import CartButton from "@modules/layout/components/cart-button"
import MegaMenu from "@modules/layout/components/mega-menu"
import RegionControls from "@modules/layout/components/region-controls"
import SideMenu from "@modules/layout/components/side-menu"

export default async function Nav() {
  const brand = getBrand()
  const [regions, locales, currentLocale, collections] = await Promise.all([
    listRegions().then((regions: StoreRegion[]) => regions),
    listLocales(),
    getLocale(),
    listMenuCollections(),
  ])

  return (
    <div className="sticky top-0 inset-x-0 z-50 group">
      <header
        className="relative h-16 mx-auto border-b duration-200 border-ui-border-base"
        style={{ background: "var(--brand-bg)", color: "var(--brand-fg)" }}
      >
        <nav
          aria-label="Primary"
          className="content-container txt-xsmall-plus flex items-center justify-between w-full h-full text-small-regular"
        >
          <div className="flex-1 basis-0 h-full flex items-center gap-x-6">
            <div className="h-full small:hidden">
              <SideMenu
                regions={regions}
                locales={locales}
                currentLocale={currentLocale}
                collections={collections}
                nav={brand.nav}
                menuLabel={brand.menuLabel}
              />
            </div>
            <div className="hidden small:flex items-center gap-x-6 h-full">
              <MegaMenu label={brand.menuLabel} collections={collections} />
              {brand.nav.map((link) => (
                <BrandLinkView
                  key={link.href + link.label}
                  link={link}
                  className="hover:text-[var(--brand-accent)]"
                />
              ))}
            </div>
          </div>

          <div className="flex items-center h-full">
            <LocalizedClientLink
              href="/"
              aria-label={`${brand.name} home`}
              className="hover:text-[var(--brand-accent)]"
              data-testid="nav-store-link"
            >
              <BrandMark />
            </LocalizedClientLink>
          </div>

          <div className="flex items-center gap-x-6 h-full flex-1 basis-0 justify-end">
            <div className="hidden small:block">
              <RegionControls
                regions={regions}
                locales={locales}
                currentLocale={currentLocale}
              />
            </div>
            <GarageNav />
            {brand.searchPath && (
              <LocalizedClientLink
                className="hidden small:inline hover:text-[var(--brand-accent)]"
                href={brand.searchPath}
                data-testid="nav-search-link"
              >
                Search
              </LocalizedClientLink>
            )}
            <LocalizedClientLink
              className="hidden small:inline hover:text-[var(--brand-accent)]"
              href="/account"
              data-testid="nav-account-link"
            >
              Account
            </LocalizedClientLink>
            <Suspense
              fallback={
                <LocalizedClientLink
                  className="hover:text-[var(--brand-accent)] flex gap-2"
                  href="/cart"
                  data-testid="nav-cart-link"
                >
                  Cart (0)
                </LocalizedClientLink>
              }
            >
              <CartButton />
            </Suspense>
          </div>
        </nav>
      </header>
    </div>
  )
}
