import { getBrand } from "@lib/brand"
import { Heading } from "@hanzo/commerce-ui"
import BrandLinkView from "@modules/layout/components/brand-link"

/** The home hero. Words, image and call to action are the brand's own
 *  configuration; with none set it is the neutral Hanzo Commerce hero. */
const Hero = () => {
  const { hero, name } = getBrand()
  return (
    <section
      aria-labelledby="hero-title"
      className="relative w-full min-h-[28rem] h-[70vh] max-h-[48rem] border-b border-ui-border-base bg-ui-bg-subtle overflow-hidden"
      data-testid="hero"
    >
      {hero.imageUrl && (
        // eslint-disable-next-line @next/next/no-img-element
        <img
          src={hero.imageUrl}
          alt=""
          className="absolute inset-0 h-full w-full object-cover"
        />
      )}
      {hero.imageUrl && (
        <div className="absolute inset-0" style={{ background: "rgba(0,0,0,0.45)" }} />
      )}
      <div
        className="absolute inset-0 z-10 flex flex-col justify-center items-center text-center px-6 small:px-16 gap-6"
        style={hero.imageUrl ? { color: "#fff" } : undefined}
      >
        <Heading
          level="h1"
          id="hero-title"
          className="text-3xl small:text-5xl leading-tight font-normal"
        >
          {hero.title}
        </Heading>
        <p className="text-lg small:text-xl max-w-2xl opacity-80">
          {hero.subtitle}
        </p>
        {hero.cta && (
          <BrandLinkView
            link={hero.cta}
            data-testid="hero-cta"
            className="inline-flex items-center justify-center min-h-11 px-8 rounded-base txt-compact-medium-plus text-white hover:opacity-90 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2"
            style={{ background: "var(--brand-accent)", color: "var(--brand-on-accent)" }}
          />
        )}
        {hero.promise && (
          <p className="text-sm opacity-70" data-testid="hero-promise">
            {hero.promise}
          </p>
        )}
        <span className="sr-only">{name}</span>
      </div>
    </section>
  )
}

export default Hero
