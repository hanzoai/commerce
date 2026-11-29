"use client"

import { useEffect, useId, useRef, useState } from "react"

import LocalizedClientLink from "@modules/common/components/localized-client-link"

import type { MenuCollection } from "@lib/data/menu-collections"

/**
 * The desktop mega menu: one disclosure button, one panel of the store's own
 * collections. It is a disclosure rather than an ARIA `menu` because it holds
 * ordinary links: the button carries aria-expanded/aria-controls, Escape closes
 * and returns focus to the button, focus leaving the region closes it, and
 * Arrow keys step through the links. With no collections the panel says so —
 * it never invents a list.
 */
const MegaMenu = ({
  label,
  collections,
}: {
  label: string
  collections: MenuCollection[] | null
}) => {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const button = useRef<HTMLButtonElement>(null)
  const panelId = useId()

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener("mousedown", onDown)
    return () => document.removeEventListener("mousedown", onDown)
  }, [open])

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === "Escape" && open) {
      setOpen(false)
      button.current?.focus()
      return
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return
    e.preventDefault()
    const down = e.key === "ArrowDown"
    const links = () =>
      Array.from(
        root.current?.querySelectorAll<HTMLElement>("[data-menu-link]") ?? []
      )
    if (!open) {
      // The panel is not mounted yet: open it, then focus its first/last link.
      setOpen(true)
      requestAnimationFrame(() => {
        const l = links()
        ;(down ? l[0] : l[l.length - 1])?.focus()
      })
      return
    }
    const l = links()
    if (!l.length) return
    const i = l.indexOf(document.activeElement as HTMLElement)
    l[down ? (i + 1) % l.length : (i <= 0 ? l.length : i) - 1].focus()
  }

  return (
    <div
      ref={root}
      className="relative h-full"
      onKeyDown={onKeyDown}
      onBlur={(e) => {
        if (!root.current?.contains(e.relatedTarget as Node | null)) setOpen(false)
      }}
    >
      <button
        ref={button}
        type="button"
        data-testid="mega-menu-button"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((o) => !o)}
        className="h-full flex items-center gap-x-1 hover:text-[var(--brand-accent)] focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-[-2px]"
      >
        {label}
        <span aria-hidden="true">{open ? "▴" : "▾"}</span>
      </button>
      {open && (
        <div
          id={panelId}
          data-testid="mega-menu-panel"
          className="absolute left-0 top-full w-[min(48rem,90vw)] border border-ui-border-base p-6 shadow-xl"
          style={{ background: "var(--brand-bg)", color: "var(--brand-fg)" }}
        >
          {collections && collections.length ? (
            <ul className="grid grid-cols-2 lg:grid-cols-3 gap-x-8 gap-y-3">
              {collections.map((c) => (
                <li key={c.id}>
                  <LocalizedClientLink
                    href={`/collections/${c.handle}`}
                    data-menu-link
                    onClick={() => setOpen(false)}
                    className="block py-1 hover:text-[var(--brand-accent)] hover:underline"
                  >
                    {c.title}
                  </LocalizedClientLink>
                </li>
              ))}
            </ul>
          ) : (
            <p className="opacity-70" data-testid="mega-menu-empty">
              {collections
                ? "No collections have been published yet."
                : "Collections are unavailable right now."}
            </p>
          )}
          <div className="mt-4 border-t border-ui-border-base pt-3">
            <LocalizedClientLink
              href="/store"
              data-menu-link
              onClick={() => setOpen(false)}
              className="txt-small-plus hover:text-[var(--brand-accent)] hover:underline"
            >
              Shop all
            </LocalizedClientLink>
          </div>
        </div>
      )}
    </div>
  )
}

export default MegaMenu
