"use client"

import { useId, useState } from "react"

import { choose, narrow, vehicleLabel, type PickerVehicle, type Selection } from "./picker"
import type { GarageEntry } from "./garage"

/**
 * Make, model, generation, model year, then whatever tells the remaining cars
 * apart. Native selects, each with a label, so the keyboard and a screen reader
 * get the platform's own behaviour. A step offers only values a real vehicle
 * has and stays disabled until the one before it is chosen.
 */
export default function VehiclePicker({
  vehicles,
  onAdd,
}: {
  vehicles: PickerVehicle[]
  onAdd: (entry: GarageEntry) => void
}) {
  const [sel, setSel] = useState<Selection>({})
  const [said, setSaid] = useState("")
  const id = useId()
  const n = narrow(vehicles, sel, new Date().getFullYear())

  const field = (
    step: keyof Selection,
    label: string,
    options: { value: string; label: string }[],
    enabled: boolean
  ) => {
    const value = sel[step] === undefined ? "" : String(sel[step])
    return (
      <div className="flex flex-col gap-y-1" key={step}>
        <label htmlFor={`${id}-${step}`} className="txt-small-plus">
          {label}
        </label>
        <select
          id={`${id}-${step}`}
          data-testid={`picker-${step}`}
          value={value}
          disabled={!enabled}
          onChange={(e) => {
            const v = e.target.value
            setSaid("")
            setSel(choose(sel, step, step === "year" && v ? Number(v) : v) as Selection)
          }}
          className="border border-ui-border-base bg-ui-bg-subtle rounded-md px-3 py-2.5 disabled:opacity-50"
        >
          <option value="">{enabled ? `Choose ${label.toLowerCase()}` : `Choose ${label.toLowerCase()} first`}</option>
          {options.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>
      </div>
    )
  }

  const same = (xs: string[]) => xs.map((x) => ({ value: x, label: x }))

  return (
    <form
      className="grid gap-4 small:grid-cols-2"
      aria-label="Add a vehicle"
      onSubmit={(e) => {
        e.preventDefault()
        if (!n.vehicle || sel.year === undefined) return
        onAdd({ id: n.vehicle.id, label: vehicleLabel(n.vehicle), year: sel.year })
        setSaid(`Added ${vehicleLabel(n.vehicle)} to your garage.`)
        setSel({})
      }}
    >
      {field("make", "Make", same(n.makes), true)}
      {field("model", "Model", same(n.models), !!sel.make)}
      {field("generation", "Generation", same(n.generations), !!sel.model)}
      {field(
        "year",
        "Year",
        n.years.map((y) => ({ value: String(y), label: String(y) })),
        !!sel.generation
      )}
      {n.variants.length > 1 &&
        field(
          "variant",
          "Trim and variant",
          n.variants.map((v) => ({ value: v.id, label: v.label })),
          true
        )}
      <div className="small:col-span-2 flex items-center gap-x-4">
        <button
          type="submit"
          disabled={!n.vehicle}
          data-testid="picker-add"
          className="px-5 py-2.5 font-semibold border border-current disabled:opacity-40 bg-[var(--brand-accent)] text-[var(--brand-on-accent)]"
        >
          Add to my garage
        </button>
        {n.vehicle && (
          <p className="txt-small text-ui-fg-subtle">
            {vehicleLabel(n.vehicle)} · {sel.year}
          </p>
        )}
        {/* Mounted empty, filled on add, so a screen reader announces it. */}
        <p role="status" aria-live="polite" className="sr-only" data-testid="picker-said">
          {said}
        </p>
      </div>
    </form>
  )
}
