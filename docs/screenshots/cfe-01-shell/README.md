# CFE-01 shell screenshots

Every image is **test fixture data, not the live catalogue**: the store was built and served against `app/store/e2e/stub.mjs` (one collection "Featured", four "Sample Product" rows). Widths 375 and 1440, deviceScaleFactor 2. `before/` is origin/main (132ad158), `after/` is this branch. Main has no desktop menu, so it has no 1440 menu images.

- `*-us.png`, `*-us-store.png`, `*-us-cart.png`: full-page home, shop-all and cart
- `1440-megamenu-open.png`: collections menu open (fixture collection "Featured")
- `1440-region-open.png`: desktop country control open
- `375-mobile-menu-open.png`: mobile menu open

`keyboard-check.txt` is the output of `e2e/nav-keyboard.mjs` against the same build.

Known and not changed here: the 375 pages scroll horizontally (792px wide) on main too, from the product grid; the cart link sits high in the header (cart-dropdown); the mobile menu text is dark on the grey scrim on main too.
