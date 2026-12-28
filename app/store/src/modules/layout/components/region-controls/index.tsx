"use client"

import { HttpTypes } from "@hanzo/commerce-types"
import { useToggleState } from "@hanzo/commerce-ui"
import { Locale } from "@lib/data/locales"
import { offersLanguages } from "@lib/util/languages"
import CountrySelect from "../country-select"
import LanguageSelect from "../language-select"

/**
 * Country and language for the desktop header, on the same two selectors the
 * mobile menu uses. Their open state is driven from outside (that is how
 * CountrySelect/LanguageSelect are written), so the wrapper opens on hover,
 * click, and Enter/Space/ArrowDown on the trigger, and the selects close
 * themselves on Escape or a choice.
 */
const Opening = ({
  children,
  toggle,
}: {
  children: React.ReactNode
  toggle: { open: () => void; close: () => void }
}) => (
  <div
    onMouseEnter={toggle.open}
    onMouseLeave={toggle.close}
    onClick={toggle.open}
    onKeyDown={(e) => {
      if (e.key === "Enter" || e.key === " " || e.key === "ArrowDown") toggle.open()
    }}
  >
    {children}
  </div>
)

const RegionControls = ({
  regions,
  locales,
  currentLocale,
}: {
  regions: HttpTypes.StoreRegion[] | null
  locales: Locale[] | null
  currentLocale: string | null
}) => {
  const country = useToggleState()
  const language = useToggleState()
  return (
    <div className="flex items-center gap-x-4" data-testid="region-controls">
      {locales && offersLanguages(locales) && (
        <Opening toggle={language}>
          <LanguageSelect
            toggleState={language}
            locales={locales}
            currentLocale={currentLocale}
          />
        </Opening>
      )}
      {regions && (
        <Opening toggle={country}>
          <CountrySelect toggleState={country} regions={regions} />
        </Opening>
      )}
    </div>
  )
}

export default RegionControls
