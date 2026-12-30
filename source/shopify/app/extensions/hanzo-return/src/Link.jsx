import '@shopify/ui-extensions/preact';
import {render} from 'preact';
import {back} from './address.js';

export default function extension() {
  render(<Link />, document.body);
}

function Link() {
  const href = back(shopify.settings.value, shopify.attributes.value);
  return href ? <s-link href={href}>{shopify.settings.value.link_text}</s-link> : null;
}
