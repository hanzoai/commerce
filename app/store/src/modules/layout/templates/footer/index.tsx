import { listCategories } from "@lib/data/categories"
import { listPageHandles } from "@lib/data/pages"
import { isLive } from "@lib/util/content-page"
import { listMenuCollections, type MenuCollection } from "@lib/data/menu-collections"
import { useStoreData } from "@lib/hooks/use-store-data"
import { HttpTypes } from "@hanzo/commerce-types"
import { Text, clx } from "@hanzo/commerce-ui"
import { getBrand } from "@lib/brand"
import BrandLinkView from "@modules/layout/components/brand-link"
import BrandMark from "@modules/layout/components/brand-mark"

import LocalizedClientLink from "@modules/common/components/localized-client-link"
import HanzoCTA from "@modules/layout/components/hanzo-cta"

export default function Footer() {
  const brand = getBrand()
  const { data } = useStoreData<{
    collections: MenuCollection[] | null
    productCategories: HttpTypes.StoreProductCategory[]
  }>(
    async () => {
      const [collections, productCategories] = await Promise.all([
        listMenuCollections().catch(() => null),
        listCategories().catch(() => [] as HttpTypes.StoreProductCategory[]),
      ])
      return { collections, productCategories }
    },
    [],
    ["collections", "categories"]
  )

  const { data: pages } = useStoreData(listPageHandles, [], ["pages"])
  const collections = data?.collections ?? []
  const productCategories = data?.productCategories ?? []

  return (
    <footer
      data-brand-surface="true"
      className="border-t border-ui-border-base w-full"
      style={{ background: "var(--brand-bg)", color: "var(--brand-fg)" }}
    >
      <div className="content-container flex flex-col w-full">
        <div className="flex flex-col gap-y-6 xsmall:flex-row items-start justify-between py-16">
          <div>
            <LocalizedClientLink
              href="/"
              aria-label={`${brand.name} home`}
              className="hover:opacity-75 transition-opacity"
            >
              <BrandMark />
            </LocalizedClientLink>
          </div>
          <div className="text-small-regular gap-10 md:gap-x-16 grid grid-cols-2 sm:grid-cols-3">
            {productCategories.length > 0 && (
              <div className="flex flex-col gap-y-2">
                <span className="txt-small-plus">Categories</span>
                <ul
                  className="grid grid-cols-1 gap-2"
                  data-testid="footer-categories"
                >
                  {productCategories.slice(0, 6).map((c) => {
                    if (c.parent_category) {
                      return null
                    }

                    const children =
                      c.category_children?.map((child) => ({
                        name: child.name,
                        handle: child.handle,
                        id: child.id,
                      })) || null

                    return (
                      <li
                        className="flex flex-col gap-2 opacity-80 txt-small"
                        key={c.id}
                      >
                        <LocalizedClientLink
                          className={clx(
                            "hover:opacity-100",
                            children && "txt-small-plus"
                          )}
                          href={`/categories/${c.handle}`}
                          data-testid="category-link"
                        >
                          {c.name}
                        </LocalizedClientLink>
                        {children && (
                          <ul className="grid grid-cols-1 ml-3 gap-2">
                            {children.map((child) => (
                              <li key={child.id}>
                                <LocalizedClientLink
                                  className="hover:opacity-100"
                                  href={`/categories/${child.handle}`}
                                  data-testid="category-link"
                                >
                                  {child.name}
                                </LocalizedClientLink>
                              </li>
                            ))}
                          </ul>
                        )}
                      </li>
                    )
                  })}
                </ul>
              </div>
            )}
            {collections === null && (
              <p
                className="txt-small opacity-70"
                data-testid="footer-collections-unavailable"
              >
                Collections are unavailable right now.
              </p>
            )}
            {collections && collections.length > 0 && (
              <div className="flex flex-col gap-y-2">
                <span className="txt-small-plus">Collections</span>
                <ul
                  className={clx("grid grid-cols-1 gap-2 opacity-80 txt-small", {
                    "grid-cols-2": collections.length > 3,
                  })}
                >
                  {collections.slice(0, 6).map((c) => (
                    <li key={c.id}>
                      <LocalizedClientLink
                        className="hover:opacity-100"
                        href={`/collections/${c.handle}`}
                      >
                        {c.title}
                      </LocalizedClientLink>
                    </li>
                  ))}
                </ul>
              </div>
            )}
            <div className="flex flex-col gap-y-2">
              <span className="txt-small-plus">{brand.name}</span>
              <ul className="grid grid-cols-1 gap-y-2 opacity-80 txt-small">
                {brand.footerLinks
                  .filter((link) => isLive(link.href, pages ?? new Set()))
                  .map((link) => (
                  <li key={link.href + link.label}>
                    <BrandLinkView
                      link={link}
                      className="hover:opacity-100"
                    />
                  </li>
                ))}
              </ul>
            </div>
          </div>
        </div>
        <div className="flex w-full mb-16 justify-between opacity-70">
          <Text className="txt-compact-small">
            © {new Date().getFullYear()} {brand.name}. All rights reserved.
          </Text>
          <HanzoCTA />
        </div>
      </div>
    </footer>
  )
}
