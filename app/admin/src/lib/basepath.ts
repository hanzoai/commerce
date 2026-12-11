/**
 * Where this static SPA is mounted. `spa build -base-path /admin` sets
 * `publicPath` to `${BASE_PATH}/assets/` and `src/lib/router.ts` prefixes/strips
 * `BASE_PATH` on every navigation and pathname read, so app code spells
 * mount-relative paths (`/overview`, `/orders`, `/login`) everywhere.
 *
 * This constant is also used for absolute OIDC redirect URIs and hard
 * navigations out of the SPA so the built bundle and the server mount always
 * agree on where it lives.
 */
export const BASE_PATH = '/admin'
