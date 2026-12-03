"use client"

import { useRef } from "react"

import { vehiclePartsHref } from "@lib/util/catalog-url"
import LocalizedClientLink from "@modules/common/components/localized-client-link"
import VehiclePicker from "./vehicle-picker"
import type { PickerVehicle } from "./picker"
import { useGarage } from "./use-garage"

/** The garage page: the vehicles kept, which is active, and a picker to add one. */
export default function GaragePanel({
  vehicles,
  unavailable,
}: {
  /** The real catalogue, or null when it could not be read. */
  vehicles: PickerVehicle[] | null
  unavailable?: string
}) {
  const { garage, persisted, add, remove, activate } = useGarage()
  const heading = useRef<HTMLHeadingElement>(null)
  const known = new Set((vehicles ?? []).map((v) => v.id))
  const btn =
    "px-3 py-1.5 border border-ui-border-base hover:bg-ui-bg-base-hover focus-visible:bg-ui-bg-base-hover"

  return (
    <div className="grid gap-y-10" data-testid="garage-panel">
      {!persisted && (
        <p role="status" className="border border-ui-border-base p-3 txt-small">
          Your browser would not keep the garage, so it lasts only until you leave this page.
        </p>
      )}

      <section aria-labelledby="garage-list">
        <h2 id="garage-list" ref={heading} tabIndex={-1} className="text-xl-semi mb-4 outline-none">
          Vehicles in my garage
        </h2>
        {garage.vehicles.length === 0 ? (
          <p className="text-ui-fg-subtle" data-testid="garage-empty">
            Nothing here yet. Add your vehicle below and we will show the parts that fit it.
          </p>
        ) : (
          <ul className="grid gap-3">
            {[...garage.vehicles].reverse().map((v) => {
              const isActive = garage.active === v.id
              const gone = vehicles !== null && !known.has(v.id)
              return (
                <li
                  key={v.id}
                  className="flex flex-wrap items-center justify-between gap-3 border border-ui-border-base p-4"
                  data-testid="garage-item"
                >
                  <div>
                    <p className="font-semibold">
                      {v.label} · {v.year}
                      {isActive && (
                        <span className="ml-2 txt-small-plus uppercase" data-testid="garage-active">
                          Active
                        </span>
                      )}
                    </p>
                    {gone && (
                      <p className="txt-small text-ui-fg-subtle">
                        This vehicle is no longer in the catalogue.
                      </p>
                    )}
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {!isActive && (
                      <button type="button" className={btn} onClick={() => activate(v.id)}>
                        Make active<span className="sr-only"> {v.label}</span>
                      </button>
                    )}
                    {isActive && !gone && (
                      <LocalizedClientLink href={vehiclePartsHref(v.id)} className={btn}>
                        Parts for my {v.label}
                      </LocalizedClientLink>
                    )}
                    <button type="button" className={btn} onClick={() => {
                        remove(v.id)
                        // The button is gone: keep focus inside the page, on the list heading.
                        heading.current?.focus()
                      }}>
                      Remove<span className="sr-only"> {v.label}</span>
                    </button>
                  </div>
                </li>
              )
            })}
          </ul>
        )}
      </section>

      <section aria-labelledby="garage-add">
        <h2 id="garage-add" className="text-xl-semi mb-4">
          Add a vehicle
        </h2>
        {vehicles === null ? (
          <p role="status" data-testid="garage-unavailable">
            {unavailable ?? "Vehicles could not be loaded."} You can come back to add one later.
          </p>
        ) : vehicles.length === 0 ? (
          <p data-testid="garage-no-vehicles">
            No vehicles are listed yet, so there is nothing to choose from.
          </p>
        ) : (
          <VehiclePicker vehicles={vehicles} onAdd={add} />
        )}
      </section>
    </div>
  )
}
