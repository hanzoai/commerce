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

// The pixel leaves out only what it must never send, an email address however
// it is written, and what is too long to be what its field names. Campaign
// names, numbers and catalogue paths go as they are: what else a value may be
// is the server's to say, and it blanks the value, not the event.

// Whether s names an address: in compatibility form, through any percent
// encoding, or wrapped too often to read.
function mail(s) {
  for (let i = 0; i < 8; i++) {
    const n = s.normalize('NFKC');
    if (n.includes('@')) return true;
    const d = n.replace(/(%[0-9A-Fa-f]{2})+/g, (run) => {
      try {
        return decodeURIComponent(run);
      } catch {
        return run.replace(/%40/g, '@');
      }
    });
    if (d === n) return false;
    s = d;
  }
  return true;
}

// v when it is a value of at most `most` characters naming no address.
const kept = (v, most) => (typeof v === 'string' && v !== '' && v.length <= most && !mail(v) ? v : '');

// Only these kinds of page have their address sent: home, products,
// collections, search, the cart, and the shop's own pages, articles and
// policies. Any other may carry a token or a key in its address, so only its
// kind is said. A locale may come first, written any way.
const locale = /^[a-z]{2,3}(-[a-z0-9]{2,16}){0,2}$/i;
const known = [
  /^\/?$/,
  /^\/products\/[^/]+\/?$/,
  /^\/collections\/?$/,
  /^\/collections\/[^/]+(\/products\/[^/]+)?\/?$/,
  /^\/search\/?$/,
  /^\/cart\/?$/,
  /^\/pages\/[^/]+\/?$/,
  /^\/blogs\/[^/]+(\/[^/]+)?\/?$/,
  /^\/policies\/[^/]+\/?$/,
];
const kinds = ['account', 'apps', 'cart', 'checkouts', 'gift_cards', 'orders'];

// The page at pathname: its address when it is a known page, else its kind.
function page(pathname) {
  const parts = pathname.split('/');
  const prefixed = parts.length > 1 && locale.test(parts[1]);
  const rest = prefixed ? '/' + parts.slice(2).join('/') : pathname;
  // A tag after a collection is the merchant's own word: the collection is sent.
  const tagged = rest.match(/^(\/collections\/[^/]+)\/(?!products\/)[^/]+\/?$/);
  if (tagged) return {path: (prefixed ? '/' + parts[1] : '') + tagged[1], address: true};
  if (known.some((k) => k.test(rest))) return {path: pathname, address: true};
  const at = prefixed || /^\d+$/.test(parts[1]) ? parts[2] : parts[1];
  return {path: '/' + (kinds.includes(at) ? at : 'other'), address: false};
}

export function capture(event, shop) {
  const out = {
    type: event.name === 'page_viewed' ? 'pageview' : 'event',
    event: event.name,
    product: 'site',
    site: shop,
  };
  const set = (name, v) => { if (v) out[name] = v; };
  set('timestamp', kept(event.timestamp, 64));
  set('messageId', kept(event.id, 128));
  set('anonymousId', kept(event.clientId, 128));
  set('distinctId', out.anonymousId);
  const href = event.context?.document?.location?.href;
  if (href) {
    const u = new URL(href);
    const at = page(u.pathname);
    const path = kept(at.path, 512);
    if (path) out.path = path;
    if (path && at.address && (u.protocol === 'https:' || u.protocol === 'http:') && kept(u.host, 260)) {
      out.url = u.protocol + '//' + u.host + path;
    }
    const tags = {};
    for (const k of ['source', 'medium', 'campaign', 'term', 'content']) {
      const v = kept(u.searchParams.get('utm_' + k), 256);
      if (v) tags[k] = v;
    }
    if (Object.keys(tags).length) out.utm = tags;
  }
  const data = event.data || {};
  const line = data.cartLine;
  set('productId', kept(String((data.productVariant || line?.merchandise)?.product?.id ?? ''), 64));
  if (Number.isInteger(line?.quantity) && line.quantity > 0 && line.quantity < 2 ** 32) out.quantity = line.quantity;
  return out;
}
