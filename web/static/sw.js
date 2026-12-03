// Polycarbonate service worker: app-shell cache for installability + offline fallback.
// Network-first for same-origin GETs (so deploys show up immediately; the cache
// is only used when offline). The API and media streams are never cached.
const CACHE = "polycarbonate-shell-v2";
const SHELL = ["/", "/app.js", "/userdata.js", "/party.js", "/style.css", "/vis.js", "/lucide.svg", "/manifest.json", "/icon-192.png"];

self.addEventListener("install", e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(SHELL)).then(() => self.skipWaiting()));
});

self.addEventListener("activate", e => {
  e.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener("fetch", e => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== location.origin) return;
  if (url.pathname.startsWith("/api/")) return; // library/media/auth: always live

  e.respondWith(
    fetch(e.request)
      .then(res => {
        if (res.ok) {
          const copy = res.clone();
          caches.open(CACHE).then(c => c.put(e.request, copy));
        }
        return res;
      })
      .catch(() => caches.match(e.request).then(c => c || caches.match("/")))
  );
});
