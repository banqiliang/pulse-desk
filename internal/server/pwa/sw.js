const CACHE_NAME = "__PULSEDESK_CACHE_NAME__";
const SHELL_ASSETS = [
  "/",
  "/app",
  "/pwa.js",
  "/manifest.webmanifest",
  "/icon-192.png",
  "/icon-512.png",
];

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(SHELL_ASSETS.map((u) => new Request(u, { cache: "reload" }))))
      .then(() => self.skipWaiting())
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
  if (
    url.pathname.startsWith("/ws/") ||
    url.pathname === "/geo" ||
    url.pathname === "/status" ||
    url.pathname === "/pwa-config" ||
    url.pathname === "/healthz"
  ) {
    return;
  }
  event.respondWith(
    fetch(req)
      .then((res) => {
        if (res && res.ok && SHELL_ASSETS.includes(url.pathname)) {
          const clone = res.clone();
          caches
            .open(CACHE_NAME)
            .then((c) => c.put(req, clone))
            .catch(() => {});
        }
        return res;
      })
      .catch(async () => {
        const cached = await caches.match(req);
        if (cached) return cached;
        if (req.mode === "navigate") {
          return caches.match("/app");
        }
        return undefined;
      })
  );
});
