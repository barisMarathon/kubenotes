// KubeNotes Service Worker: caches static shell assets while keeping live Kubernetes data network-first.
const CACHE_NAME = "kubenotes-shell-v2";
const PRECACHE_URLS = [
  "/static/app.css",
  "/static/map.css",
  "/static/map.js",
  "/static/live.js",
  "/static/pwa.js",
  "/static/htmx.min.js",
  "/static/icon.svg",
  "/static/icon-192.png",
  "/static/icon-512.png",
];

const OFFLINE_HTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0, viewport-fit=cover" />
  <meta name="theme-color" content="#0d1118" />
  <title>Offline — KubeNotes</title>
  <style>
    body {
      margin: 0; min-height: 100dvh; display: grid; place-items: center;
      background: #0d1118; color: #e2e8f0; padding: 24px;
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    }
    .card {
      max-width: 340px; width: 100%; text-align: center; padding: 26px 22px;
      background: #141a24; border: 1px solid rgba(56,189,248,0.28); border-radius: 16px;
      box-shadow: 0 18px 40px rgba(0,0,0,0.45);
    }
    .logo {
      width: 48px; height: 48px; margin: 0 auto 14px; border-radius: 50%;
      background: linear-gradient(135deg, #38bdf8, #0284c7); color: #fff;
      display: grid; place-items: center; font-weight: 800; font-size: 18px;
      box-shadow: 0 0 24px rgba(56,189,248,0.35);
    }
    h1 { margin: 0 0 8px; font-size: 17px; color: #fff; }
    p { margin: 0 0 18px; font-size: 13px; color: #94a3b8; line-height: 1.5; }
    button {
      height: 38px; padding: 0 20px; border-radius: 999px; border: none;
      background: linear-gradient(135deg, #38bdf8, #2563eb); color: #fff;
      font-weight: 700; font-size: 13px; cursor: pointer;
    }
  </style>
</head>
<body>
  <div class="card">
    <div class="logo">KN</div>
    <h1>Cluster Connection Offline</h1>
    <p>KubeNotes shows live Kubernetes cluster state. Check your connection and retry.</p>
    <button onclick="window.location.reload()">Retry</button>
  </div>
</body>
</html>`;

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches.open(CACHE_NAME).then((cache) => cache.addAll(PRECACHE_URLS)).then(() => self.skipWaiting())
  );
});

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) => Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener("fetch", (event) => {
  const req = event.request;
  if (req.method !== "GET") return;

  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  // Cache-first with background refresh for static assets only.
  if (url.pathname.startsWith("/static/")) {
    event.respondWith(
      caches.open(CACHE_NAME).then((cache) =>
        cache.match(req).then((cached) => {
          const networkFetch = fetch(req)
            .then((res) => {
              if (res && res.ok) cache.put(req, res.clone());
              return res;
            })
            .catch(() => cached);
          return cached || networkFetch;
        })
      )
    );
    return;
  }

  // Network-first for HTML navigations so live Kubernetes state is always fresh; fallback when offline.
  if (req.mode === "navigate") {
    event.respondWith(
      fetch(req).catch(
        () =>
          new Response(OFFLINE_HTML, {
            status: 503,
            headers: { "Content-Type": "text/html; charset=utf-8" },
          })
      )
    );
  }
});
