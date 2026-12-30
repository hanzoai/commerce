// What a Shopify customer event becomes on Hanzo's own event stream (POST
// /v1/event, CaptureEvent). Nothing that names a person is sent: no contact,
// address or payment step is subscribed to, and a page address keeps only its
// path and campaign tags.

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
  'checkout_completed',
];

const utm = ['source', 'medium', 'campaign', 'term', 'content'];

export function capture(event, shop) {
  const out = {
    messageId: event.id,
    type: event.name === 'page_viewed' ? 'pageview' : 'event',
    event: event.name,
    timestamp: event.timestamp,
    anonymousId: event.clientId,
    distinctId: event.clientId,
    product: 'site',
    site: shop,
  };
  const href = event.context?.document?.location?.href;
  if (href) {
    const u = new URL(href);
    // A checkout's path carries its token.
    out.path = u.pathname.replace(/^\/(checkouts|orders)\/.*$/, '/$1');
    out.url = u.origin + out.path;
    const tags = {};
    for (const k of utm) {
      const v = u.searchParams.get('utm_' + k);
      if (v) tags[k] = v;
    }
    if (Object.keys(tags).length) out.utm = tags;
  }
  const data = event.data || {};
  const line = data.cartLine;
  const variant = data.productVariant || line?.merchandise;
  if (variant?.product?.id) out.productId = String(variant.product.id);
  if (line?.quantity) out.quantity = line.quantity;
  const total = data.checkout?.totalPrice;
  if (event.name === 'checkout_completed' && total) {
    out.revenue = Number(total.amount);
    out.currency = total.currencyCode || data.checkout.currencyCode;
  }
  return out;
}
