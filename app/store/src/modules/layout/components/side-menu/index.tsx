"use client"

import { Dialog, DialogContent, DialogTitle } from "@hanzo/ui"
import { ArrowRightMini, XMark } from "@hanzo/commerce-icons"
import { clx, useToggleState } from "@hanzo/commerce-ui"
import { useState } from "react"

import LocalizedClientLink from "@modules/common/components/localized-client-link"
import CountrySelect from "../country-select"
import LanguageSelect from "../language-select"
import { HttpTypes } from "@hanzo/commerce-types"
import { Locale } from "@lib/data/locales"
import { offersLanguages } from "@lib/util/languages"
import type { BrandLink } from "@lib/brand"
import { signInEnabled } from "@lib/iam"
import BrandLinkView from "../brand-link"
import type { MenuCollection } from "@lib/data/menu-collections"

const fixedItems = (): BrandLink[] => [
  ...(signInEnabled() ? [{ label: "Account", href: "/account" }] : []),
  { label: "Cart", href: "/cart" },
]

type SideMenuProps = {
  regions: HttpTypes.StoreRegion[] | null
  locales: Locale[] | null
  currentLocale: string | null
  collections: MenuCollection[] | null
  nav: BrandLink[]
  menuLabel: string
}

const SideMenu = ({
  regions,
  locales,
  currentLocale,
  collections,
  nav,
  menuLabel,
}: SideMenuProps) => {
  const [open, setOpen] = useState(false)
  const close = () => setOpen(false)
  const countryToggleState = useToggleState()
  const languageToggleState = useToggleState()

  return (
    <div className="h-full">
      <div className="flex items-center h-full">
        {/* A full-height panel with its own hand-drawn backdrop, its own click
            handler to dismiss, and no escape key or focus trap is a dialog that
            was missing three of a dialog's four parts. DialogContent brings all
            of them; the only thing said here is that this one is anchored left
            rather than centred. */}
        <button
          data-testid="nav-menu-button"
          onClick={() => setOpen(true)}
          aria-haspopup="dialog"
          aria-expanded={open}
          className="relative h-full flex items-center transition-all ease-out duration-200 focus:outline-none hover:text-ui-fg-base"
        >
          Menu
        </button>

        <Dialog modal open={open} onOpenChange={setOpen}>
          <DialogContent
            data-testid="nav-menu-popup"
            showCloseButton={false}
            p={0}
            style={{
              position: "fixed",
              inset: "0.5rem auto 0.5rem 0.5rem",
              transform: "none",
              width: "min(100%, 28rem)",
              maxWidth: "none",
              height: "calc(100vh - 1rem)",
            }}
          >
            <DialogTitle style={{ position: "absolute", left: -9999 }}>
              Menu
            </DialogTitle>
            <div className="grid h-full bg-[rgba(3,7,18,0.5)] rounded-rounded p-6 text-sm text-ui-fg-on-color backdrop-blur-2xl" style={{ gridTemplateRows: "auto 1fr auto" }}>
              <div className="flex justify-end" id="xmark">
                <button
                  data-testid="close-menu-button"
                  aria-label="Close menu"
                  onClick={close}
                >
                  <XMark />
                </button>
              </div>
              <nav aria-label="Mobile" className="overflow-y-auto">
                <ul className="grid gap-4 justify-items-start content-start">
                  {[{ label: "Home", href: "/" }, ...nav, ...fixedItems()].map(
                    (link) => (
                      <li key={link.href + link.label}>
                        <BrandLinkView
                          link={link}
                          className="text-3xl leading-10 hover:text-ui-fg-disabled"
                          onClick={close}
                          data-testid={`${link.label.toLowerCase()}-link`}
                        />
                      </li>
                    )
                  )}
                </ul>
                <p className="mt-6 txt-small-plus uppercase text-ui-fg-on-color">
                  {menuLabel}
                </p>
                {collections && collections.length ? (
                  <ul className="mt-2 grid gap-2 justify-items-start">
                    {collections.map((c) => (
                      <li key={c.id}>
                        <BrandLinkView
                          link={{
                            label: c.title,
                            href: `/collections/${c.handle}`,
                          }}
                          className="text-xl hover:text-ui-fg-disabled"
                          onClick={close}
                        />
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p className="mt-2 text-ui-fg-disabled">
                    {collections
                      ? "No collections have been published yet."
                      : "Collections are unavailable right now."}
                  </p>
                )}
              </nav>
              <div className="grid gap-y-6">
                {locales && offersLanguages(locales) && (
                  <div
                    className="flex justify-between"
                    onMouseEnter={languageToggleState.open}
                    onMouseLeave={languageToggleState.close}
                  >
                    <LanguageSelect
                      toggleState={languageToggleState}
                      locales={locales}
                      currentLocale={currentLocale}
                    />
                    <ArrowRightMini
                      className={clx(
                        "transition-transform duration-150",
                        languageToggleState.state ? "-rotate-90" : ""
                      )}
                    />
                  </div>
                )}
                <div
                  className="flex justify-between"
                  onMouseEnter={countryToggleState.open}
                  onMouseLeave={countryToggleState.close}
                >
                  {regions && (
                    <CountrySelect
                      toggleState={countryToggleState}
                      regions={regions}
                    />
                  )}
                  <ArrowRightMini
                    className={clx(
                      "transition-transform duration-150",
                      countryToggleState.state ? "-rotate-90" : ""
                    )}
                  />
                </div>
              </div>
            </div>
          </DialogContent>
        </Dialog>
      </div>
    </div>
  )
}

export default SideMenu
