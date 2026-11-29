import { getBrand } from "@lib/brand"

/** The brand's logo when one is configured, else its name set as text. */
const BrandMark = ({ className }: { className?: string }) => {
  const brand = getBrand()
  return brand.logoUrl ? (
    // eslint-disable-next-line @next/next/no-img-element
    <img src={brand.logoUrl} alt={brand.name} className={className ?? "h-7 w-auto"} />
  ) : (
    <span className="txt-compact-xlarge-plus uppercase">{brand.name}</span>
  )
}

export default BrandMark
