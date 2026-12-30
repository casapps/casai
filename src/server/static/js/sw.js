const CACHE_NAME = 'casai-cache-__ASSET_STAMP__';
const STATIC_ASSETS = [
  '/static/common.css?v=__ASSET_STAMP__',
  '/static/components.css?v=__ASSET_STAMP__',
  '/static/public.css?v=__ASSET_STAMP__',
  '/static/js/app.js?v=__ASSET_STAMP__',
  '/static/icons/icon-192.svg?v=__ASSET_STAMP__',
  '/static/icons/icon-512.svg?v=__ASSET_STAMP__',
  '/offline'
];
const NAV_TIMEOUT_MS = 8000;
const VARIANT_KEY = '/__offline/current-variant';
const validVariant = (value) => /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(value || '');
const offlineKey = (variant, url) => new Request(`/__offline/${variant}${url.pathname}${url.search}`);

self.addEventListener('install', (event) => {
  event.waitUntil(caches.open(CACHE_NAME).then((cache) => cache.addAll(STATIC_ASSETS)));
});

self.addEventListener('message', (event) => {
  if (event.data?.type === 'SKIP_WAITING') self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(caches.keys().then((names) => Promise.all(names.filter((name) => name.startsWith('casai-cache-') && name !== CACHE_NAME).map((name) => caches.delete(name)))).then(() => self.clients.claim()));
});

self.addEventListener('message', (event) => {
  const data = event.data || {};
  if (data.type !== 'OFFLINE_VARIANT' || !validVariant(data.variant)) return;
  event.waitUntil(caches.open(CACHE_NAME).then(async (cache) => {
    await cache.put(VARIANT_KEY, new Response(data.variant));
    const language = encodeURIComponent(data.language || 'en');
    const returnTo = encodeURIComponent(data.returnTo || '/');
    const offlinePage = await fetch(`/offline?lang=${language}&return_to=${returnTo}`, { cache: 'no-store' });
    if (offlinePage.ok && !offlinePage.redirected) await cache.put(`/__offline/fallback/${data.variant}`, offlinePage);
  }));
});

async function fetchWithTimeout(request) {
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), NAV_TIMEOUT_MS);
  try {
    return await fetch(request, { signal: controller.signal });
  } finally {
    clearTimeout(timeout);
  }
}

async function fetchNavigation(request) {
  const deadline = Date.now() + NAV_TIMEOUT_MS;
  try {
    return await fetchWithTimeout(request);
  } catch (error) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw error;
    const retryController = new AbortController();
    const timeout = setTimeout(() => retryController.abort(), remaining);
    try {
      return await fetch(request, { signal: retryController.signal });
    } finally {
      clearTimeout(timeout);
    }
  }
}

async function removeOfflineCopies(cache, url) {
  const target = `${url.pathname}${url.search}`;
  for (const request of await cache.keys()) {
    const stored = new URL(request.url);
    if (!stored.pathname.startsWith('/__offline/')) continue;
    const suffix = stored.pathname.slice('/__offline/'.length);
    const slash = suffix.indexOf('/');
    if (slash > 0 && suffix.slice(slash) + stored.search === target) await cache.delete(request);
  }
}

async function offlineFallback(cache, url) {
  try {
    const variant = await cache.match(VARIANT_KEY);
    const key = variant ? await variant.text() : '';
    const publicCopy = key && await cache.match(offlineKey(key, url));
    if (publicCopy) return publicCopy;
  } catch {
    // Storage failure uses the guaranteed fallback below.
  }
  const variant = await cache.match(VARIANT_KEY);
  const key = variant ? await variant.text() : '';
  const offlinePage = (key && await cache.match(`/__offline/fallback/${key}`)) || await cache.match('/offline');
  if (offlinePage) return offlinePage;
  return new Response('The server did not respond. Reconnect and try again.', { status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8', 'Retry-After': '10' } });
}

self.addEventListener('fetch', (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== self.location.origin || url.pathname.startsWith('/api/')) return;
  if (request.mode === 'navigate') {
    event.respondWith(fetchNavigation(request).then(async (response) => {
      const variant = response.headers.get('X-Offline-Variant') || '';
      const cache = await caches.open(CACHE_NAME);
      if (response.ok && !response.redirected && response.headers.get('X-Offline-Cache') === 'public' && validVariant(variant)) {
        await cache.put(offlineKey(variant, url), response.clone());
      } else {
        await removeOfflineCopies(cache, url);
      }
      return response;
    }).catch(async () => {
      const cache = await caches.open(CACHE_NAME).catch(() => null);
      if (cache) return offlineFallback(cache, url);
      return new Response('The server did not respond. Reconnect and try again.', { status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8', 'Retry-After': '10' } });
    }));
    return;
  }
  if (url.pathname.startsWith('/static/')) {
    event.respondWith(caches.match(request).then((cached) => cached || fetch(request).then(async (response) => {
      if (response.ok) await (await caches.open(CACHE_NAME)).put(request, response.clone());
      return response;
    })).catch(() => new Response('', { status: 504 })));
  }
});
