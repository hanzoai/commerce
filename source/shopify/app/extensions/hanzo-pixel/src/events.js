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

// An identifier and not something about somebody.
const opaque = (s) => typeof s === 'string' && s.length <= 128 && /^[A-Za-z0-9_:/-]*$/.test(s);

// Text of an address that cannot carry a person and that the server can read.
const clean = (s, most) =>
  s.length <= most && !s.includes('@') && !s.includes('%40') && !/%(?![0-9A-Fa-f]{2})/.test(s);

export function capture(event, shop) {
  const out = {
    type: event.name === 'page_viewed' ? 'pageview' : 'event',
    event: event.name,
    timestamp: event.timestamp,
    product: 'site',
    site: shop,
  };
  if (opaque(event.id)) out.messageId = event.id;
  if (opaque(event.clientId)) out.anonymousId = out.distinctId = event.clientId;
  const href = event.context?.document?.location?.href;
  if (href) {
    const u = new URL(href);
    // A checkout's path carries its token.
    const path = u.pathname.replace(/^\/(checkouts|orders)\/.*$/, '/$1');
    if (clean(path, 2048)) {
      out.path = path;
      out.url = u.origin + path;
    }
    const tags = {};
    for (const k of utm) {
      const v = u.searchParams.get('utm_' + k);
      if (v && clean(v, 256)) tags[k] = v;
    }
    if (Object.keys(tags).length) out.utm = tags;
  }
  const data = event.data || {};
  const line = data.cartLine;
  const id = (data.productVariant || line?.merchandise)?.product?.id;
  if (id && opaque(String(id))) out.productId = String(id);
  if (Number.isInteger(line?.quantity) && line.quantity > 0 && line.quantity < 2 ** 32) out.quantity = line.quantity;
  return out;
}
