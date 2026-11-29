/** First focusable element on every page: jumps past the header to <main>. */
const SkipLink = () => (
  <a
    href="#main-content"
    className="sr-only focus:not-sr-only focus:fixed focus:left-4 focus:top-4 focus:z-[100] focus:rounded-base focus:bg-white focus:px-4 focus:py-2 focus:text-ui-fg-base focus:shadow-lg"
  >
    Skip to content
  </a>
)

export default SkipLink
