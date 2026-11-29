# CFE-03 catalogue pages, before and after

Test fixture data, not the live catalogue. Rendered by `next start` against `app/store/e2e/stub.mjs`
(30 invented products, two collections; stub honours `q`, `collection_id`, `order`, paging).
`before-*` is origin/main (132ad15), `after-*` is this branch. Widths 375 and 1440, scale 2.

Routes: `store` = `/us/store`; `hit` = `?q=oil`; `miss` = `?q=zzz`; `pastend` = `?page=9`; `facet` = `?collection=performance`.
Product images are the storefront's own empty-image placeholder (the stub serves none).
The facet-outage state could not be rendered: with the facet lists down the shared layout (outside this PR) fails first.
