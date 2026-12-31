"use client"

import { useEffect, useId, useRef, useState } from "react"

import { useFitment } from "@lib/data/capabilities"
import { vehiclePartsHref } from "@lib/util/catalog-url"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import { activeEntry } from "./garage"
import { useGarage } from "./use-garage"

/**
 * The header's garage control. With no vehicle it invites one; with an active
 * vehicle it names it and opens a small disclosure: parts for it, change it,
 * remove it. A disclosure and not a modal: nothing here needs to trap focus,
 * but Escape and an outside click close it and Escape returns focus to the
 * button, so the keyboard path is the same as the pointer's.
 */
/** An invitation in, so only where the shop is known to have fitment. */
export default function GarageControl() {
  return useFitment() === "yes" ? <GarageNav /> : null
}

function GarageNav() {
  const { garage, remove } = useGarage()
  const active = activeEntry(garage)
  const [open, setOpen] = useState(false)
  const button = useRef<HTMLButtonElement>(null)
  const root = useRef<HTMLDivElement>(null)
  const panelId = useId()

  useEffect(() => {
    if (!open) return
    const away = (e: MouseEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false)
    }
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setOpen(false)
        button.current?.focus()
      }
    }
    document.addEventListener("mousedown", away)
    document.addEventListener("keydown", key)
    return () => {
      document.removeEventListener("mousedown", away)
      document.removeEventListener("keydown", key)
    }
  }, [open])

  if (!active) {
    return (
      <LocalizedClientLink
        href="/garage"
        className="ml-3 whitespace-nowrap hover:text-[var(--brand-accent)]"
        data-testid="nav-garage-link"
      >
        <span className="small:hidden">Garage</span>
        <span className="hidden small:inline">Add your vehicle</span>
      </LocalizedClientLink>
    )
  }

  const close = () => setOpen(false)
  const onlyOne = garage.vehicles.length === 1
  const item =
    "block w-full text-left px-3 py-2 hover:bg-ui-bg-base-hover focus-visible:bg-ui-bg-base-hover"

  return (
    <div className="relative ml-3" ref={root} data-testid="nav-garage">
      <button
        ref={button}
        type="button"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onClick={() => setOpen((o) => !o)}
        className="flex items-center gap-x-2 whitespace-nowrap hover:text-[var(--brand-accent)]"
        data-testid="nav-garage-button"
      >
        <span className="small:hidden">Garage</span>
        <span className="hidden small:inline opacity-70">My car</span>
        <span className="hidden small:inline max-w-[14rem] truncate font-semibold">
          {active.label}
        </span>
        <span className="sr-only small:hidden">: {active.label}</span>
      </button>
      {open && (
        <div
          id={panelId}
          role="group"
          aria-label="My vehicle"
          className="absolute right-0 top-full mt-2 w-64 border border-ui-border-base bg-white text-ui-fg-base shadow-lg z-50"
          data-testid="nav-garage-panel"
        >
          <p className="px-3 py-2 txt-small text-ui-fg-subtle">
            {active.label} · {active.year}
          </p>
          <LocalizedClientLink
            href={vehiclePartsHref(active.id)}
            className={item}
            onClick={close}
            data-testid="nav-garage-parts"
          >
            Parts for my {active.label}
          </LocalizedClientLink>
          <LocalizedClientLink
            href="/garage/build"
            className={item}
            onClick={close}
            data-testid="nav-garage-build"
          >
            Plan a build
          </LocalizedClientLink>
          <LocalizedClientLink
            href="/garage"
            className={item}
            onClick={close}
            data-testid="nav-garage-change"
          >
            Change vehicle
          </LocalizedClientLink>
          <button
            type="button"
            className={item}
            onClick={() => {
              remove(active.id)
              close()
              // The button goes with the last vehicle: focus the way back in.
              if (onlyOne) setTimeout(() => document.querySelector<HTMLElement>('[data-testid="nav-garage-link"]')?.focus())
              else setTimeout(() => button.current?.focus())
            }}
            data-testid="nav-garage-remove"
          >
            Remove {active.label}
          </button>
        </div>
      )}
    </div>
  )
}
