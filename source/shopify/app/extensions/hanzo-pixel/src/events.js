// What a Shopify customer event becomes on Hanzo's own event stream (POST
// /v1/event). The key that writes it is in every shopper's browser, so Cloud
// takes only the funnel before payment, in these fields, and refuses a batch
// holding anything else: no money, no order, no person. Orders and revenue come
// from the orders Shopify sends the server, never from here.

// Events go only where the server that installed the pixel said: over https,
// or to this machine.
export const endpoint = (settings) =>
  /^(https:\/\/|http:\/\/127\.0\.0\.1:)/.test(settings.endpoint || '') ? settings.endpoint : '';

export const events = [
  'page_viewed',
  'collection_viewed',
  'search_submitted',
  'product_viewed',
  'product_added_to_cart',
  'product_removed_from_cart',
  'cart_viewed',
  'checkout_started',
];

const utm = ['source', 'medium', 'campaign', 'term', 'content'];

// What Cloud accepts from a shop's key (apps/event/shop.go). A value it would
// refuse is left out here, so one stray tag does not lose the event.
const id = /^(sh[a-z]?-)?[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$/;
const product = /^(gid:\/\/shopify\/Product\/)?[0-9]{1,20}$/;
const time = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/;
const tag = /^[A-Za-z0-9._-]*$/;
const route = /^\/[\p{L}\p{M}0-9._~/-]*$/u;
const host = /^[a-z0-9.-]{1,253}(:[0-9]{1,5})?$/;

// s as a person reads it: compatibility form, percent-decoded until it stops
// changing; null when it does not decode or is wrapped too often.
function unfold(s) {
  s = s.normalize('NFKC');
  for (let i = 0; i <= 3; i++) {
    let d;
    try {
      d = decodeURIComponent(s).normalize('NFKC');
    } catch {
      return null;
    }
    if (d === s) return s;
    s = d;
  }
  return null;
}

// Digits held together as a telephone number is written: 9 to 15.
const telephone = (s) => (s.match(/[0-9]+([._~-]+[0-9]+)*/g) || [])
  .some((run) => { const n = run.replace(/[^0-9]/g, '').length; return n >= 9 && n <= 15; });

// s unfolded if it has the field's shape, fits and holds no telephone number.
function shaped(s, shape, most) {
  const p = unfold(s);
  return p !== null && encodeURIComponent(p).replace(/%../g, 'x').length <= most && shape.test(p) && !telephone(p) ? p : null;
}

export function capture(event, shop) {
  const out = {
    type: event.name === 'page_viewed' ? 'pageview' : 'event',
    event: event.name,
    product: 'site',
    site: shop,
  };
  if (time.test(event.timestamp)) out.timestamp = event.timestamp;
  if (id.test(event.id)) out.messageId = event.id;
  if (id.test(event.clientId)) out.anonymousId = out.distinctId = event.clientId;
  const href = event.context?.document?.location?.href;
  if (href) {
    const u = new URL(href);
    // A checkout's path carries its token.
    const path = u.pathname.replace(/^\/(checkouts|orders)\/.*$/, '/$1');
    if ((u.protocol === 'https:' || u.protocol === 'http:') && host.test(u.host) && !telephone(u.hostname) &&
        shaped(path, route, 512) !== null) {
      out.path = path;
      out.url = u.protocol + '//' + u.host + path;
    }
    const tags = {};
    for (const k of ['source', 'medium', 'campaign', 'term', 'content']) {
      const v = shaped(u.searchParams.get('utm_' + k) || '', tag, 64);
      if (v) tags[k] = v;
    }
    if (Object.keys(tags).length) out.utm = tags;
  }
  const data = event.data || {};
  const line = data.cartLine;
  const of = String((data.productVariant || line?.merchandise)?.product?.id ?? '');
  if (product.test(of)) out.productId = of;
  if (Number.isInteger(line?.quantity) && line.quantity > 0 && line.quantity < 2 ** 32) out.quantity = line.quantity;
  return out;
}
