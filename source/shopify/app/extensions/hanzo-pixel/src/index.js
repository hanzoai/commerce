import {register} from '@shopify/web-pixels-extension';
import {events, endpoint, capture} from './events.js';

register(({analytics, settings, init}) => {
  if (!/^pk-[A-Za-z0-9_-]+$/.test(settings.key || '')) return;
  const shop = init.data.shop.myshopifyDomain;
  for (const name of events) {
    analytics.subscribe(name, (event) => {
      fetch(endpoint + '?ingest_key=' + encodeURIComponent(settings.key), {
        method: 'POST',
        headers: {'content-type': 'application/json'},
        body: JSON.stringify({batch: [capture(event, shop)]}),
        keepalive: true,
      });
    });
  }
});
