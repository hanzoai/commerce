import { listCategories } from "@lib/data/categories"
import { listMenuCollections } from "@lib/data/menu-collections"
import { Text, clx } from "@hanzo/commerce-ui"
import { getBrand } from "@lib/brand"
import BrandLinkView from "@modules/layout/components/brand-link"
import BrandMark from "@modules/layout/components/brand-mark"

import LocalizedClientLink from "@modules/common/components/localized-client-link"
import HanzoCTA from "@modules/layout/components/hanzo-cta"

export default async function Footer() {
  const brand = getBrand()
  const collections = await listMenuCollections()
  const productCategories = await listCategories()

  return (
    <footer
      className="border-t border-ui-border-base w-full"
      style={{ background: "var(--brand-bg)", color: "var(--brand-fg)" }}
    >
      <div className="content-container flex flex-col w-full">
        <div className="flex flex-col gap-y-6 xsmall:flex-row items-start justify-between py-16">
          <div>
            <LocalizedClientLink
              href="/"
              aria-label={`${brand.name} home`}
              className="text-ui-fg-subtle hover:text-[var(--brand-accent)]"
            >
              <BrandMark />
            </LocalizedClientLink>
          </div>
          <div className="text-small-regular gap-10 md:gap-x-16 grid grid-cols-2 sm:grid-cols-3">
            {productCategories && productCategories?.length > 0 && (
              <div className="flex flex-col gap-y-2">
                <span className="txt-small-plus">
                  Categories
                </span>
                <ul
                  className="grid grid-cols-1 gap-2"
                  data-testid="footer-categories"
                >
                  {productCategories?.slice(0, 6).map((c) => {
                    if (c.parent_category) {
                      return
                    }

                    const children =
                      c.category_children?.map((child) => ({
                        name: child.name,
                        handle: child.handle,
                        id: child.id,
                      })) || null

                    return (
                      <li
                        className="flex flex-col gap-2 text-ui-fg-subtle txt-small"
                        key={c.id}
                      >
                        <LocalizedClientLink
                          className={clx(
                            "hover:text-[var(--brand-accent)]",
                            children && "txt-small-plus"
                          )}
                          href={`/categories/${c.handle}`}
                          data-testid="category-link"
                        >
                          {c.name}
                        </LocalizedClientLink>
                        {children && (
                          <ul className="grid grid-cols-1 ml-3 gap-2">
                            {children &&
                              children.map((child) => (
                                <li key={child.id}>
                                  <LocalizedClientLink
                                    className="hover:text-[var(--brand-accent)]"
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
              <p className="txt-small opacity-70" data-testid="footer-collections-unavailable">
                Collections are unavailable right now.
              </p>
            )}
            {collections && collections.length > 0 && (
              <div className="flex flex-col gap-y-2">
                <span className="txt-small-plus">
                  Collections
                </span>
                <ul
                  className={clx(
                    "grid grid-cols-1 gap-2 text-ui-fg-subtle txt-small",
                    {
                      "grid-cols-2": (collections?.length || 0) > 3,
                    }
                  )}
                >
                  {collections?.slice(0, 6).map((c) => (
                    <li key={c.id}>
                      <LocalizedClientLink
                        className="hover:text-[var(--brand-accent)]"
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
              <ul className="grid grid-cols-1 gap-y-2 text-ui-fg-subtle txt-small">
                {brand.footerLinks.map((link) => (
                  <li key={link.href + link.label}>
                    <BrandLinkView
                      link={link}
                      className="hover:text-[var(--brand-accent)]"
                    />
                  </li>
                ))}
              </ul>
            </div>
          </div>
        </div>
        <div className="flex w-full mb-16 justify-between text-ui-fg-muted">
          <Text className="txt-compact-small">
            © {new Date().getFullYear()} {brand.name}. All rights reserved.
          </Text>
          <HanzoCTA />
        </div>
      </div>
    </footer>
  )
}
