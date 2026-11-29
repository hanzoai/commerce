import { HttpTypes } from "@hanzo/commerce-types"
import { clx } from "@hanzo/commerce-ui"
import React, { useRef } from "react"
import {
  valueState,
  type Selection,
} from "@modules/products/lib/variant-selection"

type OptionSelectProps = {
  option: HttpTypes.StoreProductOption
  /** The product's real variants: they decide which values exist. */
  variants: HttpTypes.StoreProductVariant[] | null | undefined
  /** Every option's chosen value so far. */
  selection: Selection
  updateOption: (optionId: string, value: string) => void
  title: string
  disabled: boolean
  "data-testid"?: string
}

/**
 * One option as an ARIA radio group: one tab stop (the chosen value, or the
 * first when none is chosen), arrow keys move and choose. A value that conflicts
 * with the rest of the choice stays selectable (the page moves to the nearest
 * existing variant and says so); a value no variant carries is aria-disabled
 * with its reason, and a sold-out one says "Sold out" in text.
 */
const OptionSelect: React.FC<OptionSelectProps> = ({
  option,
  variants,
  selection,
  updateOption,
  title,
  "data-testid": dataTestId,
  disabled,
}) => {
  const values = (option.values ?? []).map((v) => v.value)
  const current = selection[option.id]
  const refs = useRef<(HTMLButtonElement | null)[]>([])
  const tabStop = current !== undefined && values.includes(current) ? current : values[0]

  const move = (from: number, delta: number) => {
    for (let step = 1; step <= values.length; step++) {
      const i = (from + delta * step + values.length * step) % values.length
      if (valueState(variants, selection, option.id, values[i]) !== "unavailable") {
        updateOption(option.id, values[i])
        refs.current[i]?.focus()
        return
      }
    }
  }

  return (
    <div className="flex flex-col gap-y-3">
      <span className="text-sm" id={`option-${option.id}`}>
        {title}
      </span>
      <div
        role="radiogroup"
        aria-labelledby={`option-${option.id}`}
        className="flex flex-wrap gap-2"
        data-testid={dataTestId}
      >
        {values.map((v, i) => {
          const state = valueState(variants, selection, option.id, v)
          const chosen = v === current
          const unavailable = state === "unavailable"
          return (
            <button
              type="button"
              role="radio"
              ref={(el) => {
                refs.current[i] = el
              }}
              aria-checked={chosen}
              aria-disabled={unavailable || undefined}
              tabIndex={v === tabStop ? 0 : -1}
              disabled={disabled}
              onClick={() => !unavailable && updateOption(option.id, v)}
              onKeyDown={(e) => {
                if (e.key === "ArrowRight" || e.key === "ArrowDown") {
                  e.preventDefault()
                  move(i, 1)
                } else if (e.key === "ArrowLeft" || e.key === "ArrowUp") {
                  e.preventDefault()
                  move(i, -1)
                }
              }}
              key={v}
              className={clx(
                "border bg-ui-bg-subtle text-small-regular min-h-10 min-w-16 rounded-rounded px-4 flex-1 flex flex-col items-center justify-center",
                "focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2",
                {
                  "border-ui-border-interactive": chosen,
                  "border-ui-border-base hover:shadow-elevation-card-rest transition-shadow":
                    !chosen,
                  "text-ui-fg-disabled line-through": unavailable,
                }
              )}
              data-testid="option-button"
              data-state={state}
            >
              {v}
              {state === "soldOut" && (
                <span className="text-xs text-ui-fg-subtle">Sold out</span>
              )}
              {unavailable && <span className="sr-only"> (not offered)</span>}
            </button>
          )
        })}
      </div>
    </div>
  )
}

export default OptionSelect
