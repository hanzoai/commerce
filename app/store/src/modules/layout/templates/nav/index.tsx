import { signInEnabled } from "@lib/iam"
import { getBrand } from "@lib/brand"
import { listMenuCollections, type MenuCollection } from "@lib/data/menu-collections"
import { listRegions } from "@lib/data/regions"
import { listLocales, type Locale } from "@lib/data/locales"
import { getLocale } from "@lib/data/locale-actions"
import { useStoreData } from "@lib/hooks/use-store-data"
import { StoreRegion } from "@hanzo/commerce-types"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import BrandLinkView from "@modules/layout/components/brand-link"
import BrandMark from "@modules/layout/components/brand-mark"
import GarageNav from "@modules/garage/garage-nav"
import CartButton from "@modules/layout/components/cart-button"
import MegaMenu from "@modules/layout/components/mega-menu"
import RegionControls from "@modules/layout/components/region-controls"
import SideMenu from "@modules/layout/components/side-menu"

type NavData = {
  regions: StoreRegion[]
  locales: Locale[] | null
  currentLocale: string | null
  collections: MenuCollection[] | null
}

export default function Nav() {
  const brand = getBrand()
  const { data } = useStoreData<NavData>(
    async () => {
      const [regions, locales, currentLocale, collections] = await Promise.all([
        listRegions().catch(() => [] as StoreRegion[]),
        listLocales().catch(() => null),
        getLocale().catch(() => null),
        listMenuCollections().catch(() => null),
      ])
      return { regions, locales, currentLocale, collections }
    },
    [],
    ["regions", "collections"]
  )

  const regions = data?.regions ?? []
  const locales = data?.locales ?? null
  const currentLocale = data?.currentLocale ?? null
  const collections = data?.collections ?? []

  return (
    <div className="sticky top-0 inset-x-0 z-50 group">
      <header
        data-brand-surface="true"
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
                  className="hover:opacity-75 transition-opacity"
                />
              ))}
            </div>
          </div>

          <div className="flex items-center h-full">
            <LocalizedClientLink
              href="/"
              aria-label={`${brand.name} home`}
              className="hover:opacity-75 transition-opacity"
              data-testid="nav-store-link"
            >
              <BrandMark />
            </LocalizedClientLink>
          </div>

          <div className="flex items-center gap-x-6 h-full flex-1 basis-0 justify-end">
            <div className="hidden small:block shrink-0 pl-6">
              <RegionControls
                regions={regions}
                locales={locales}
                currentLocale={currentLocale}
              />
            </div>
            <GarageNav />
            {brand.searchPath && (
              <LocalizedClientLink
                className="hidden small:inline hover:opacity-75 transition-opacity"
                href={brand.searchPath}
                data-testid="nav-search-link"
              >
                Search
              </LocalizedClientLink>
            )}
            {signInEnabled() && (
              <LocalizedClientLink
                className="hidden small:inline hover:opacity-75 transition-opacity"
                href="/account"
                data-testid="nav-account-link"
              >
                Account
              </LocalizedClientLink>
            )}
            <CartButton />
          </div>
        </nav>
      </header>
    </div>
  )
}
