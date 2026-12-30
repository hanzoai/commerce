import {register} from '@shopify/web-pixels-extension';
import {events, endpoint, capture} from './events.js';

register(({analytics, settings, init}) => {
  const to = endpoint(settings);
  if (!to || !/^pk-[A-Za-z0-9_-]+$/.test(settings.key || '')) return;
  const shop = init.data.shop.myshopifyDomain;
  for (const name of events) {
    analytics.subscribe(name, (event) => {
      fetch(to + '?ingest_key=' + encodeURIComponent(settings.key), {
        method: 'POST',
        // A request that needs no preflight: the pixel's sandbox has no
        // origin for the server to allow, and no answer is read.
        mode: 'no-cors',
        body: JSON.stringify({batch: [capture(event, shop)]}),
        keepalive: true,
      });
    });
  }
});
