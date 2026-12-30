// The storefront's confirmation page for the cart this order was made from.
export function back(settings, attributes) {
  const base = String(settings?.storefront_url || '').replace(/\/+$/, '');
  const cart = (attributes || []).find((a) => a.key === '_hanzo_cart')?.value;
  if (!base.startsWith('https://') || !settings.link_text || !cart) return '';
  return base + '/order/' + encodeURIComponent(cart) + '/confirmed';
}
