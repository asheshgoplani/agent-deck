// Filled in by handleServiceWorker (internal/web/static_files.go) with the
// build version and a hash of the embedded static tree, so every asset change
// installs a new worker and the activate handler drops the old caches.
const CACHE_VERSION = "agentdeck-shell-{{SW_BUILD_ID}}"
const SHELL_CACHE = CACHE_VERSION
const APP_SHELL_URLS = [
  "/",
  "/manifest.webmanifest",
  "/static/styles.css",
  "/static/app/boot.js",
  "/static/app/main.js",
  "/static/icons/logo.svg",
]

const DEFAULT_NOTIFICATION_ICON = "/static/icons/logo.svg"

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(SHELL_CACHE)
      .then((cache) => cache.addAll(APP_SHELL_URLS))
      .then(() => self.skipWaiting()),
  )
})

self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(
          keys
            .filter((key) => key !== SHELL_CACHE)
            .map((key) => caches.delete(key)),
        ),
      )
      .then(() => self.clients.claim()),
  )
})

self.addEventListener("fetch", (event) => {
  const req = event.request
  if (req.method !== "GET") {
    return
  }

  const url = new URL(req.url)
  if (url.origin !== self.location.origin) {
    return
  }

  if (url.pathname === "/sw.js") {
    event.respondWith(fetch(req))
    return
  }

  if (req.mode === "navigate") {
    event.respondWith(handleNavigate(req))
    return
  }

  // Never proxy long-lived streams through the worker: /events/, /ws/ and
  // any EventSource (Accept: text/event-stream, e.g. /api/costs/stream) go
  // straight to the network. A stream answered through respondWith() kept
  // an upgraded worker "waiting" even after skipWaiting() (e2e: "an
  // upgraded worker activates while the app streams are open").
  if (
    url.pathname.startsWith("/events/") ||
    url.pathname.startsWith("/ws/") ||
    (req.headers.get("accept") || "").includes("text/event-stream")
  ) {
    return
  }

  if (url.pathname.startsWith("/api/")) {
    event.respondWith(handleRuntimeRequest(req, url.pathname))
    return
  }

  event.respondWith(handleShellAsset(req, url))
})

self.addEventListener("push", (event) => {
  let payload = {}
  try {
    payload = event.data ? event.data.json() : {}
  } catch (_err) {
    payload = {
      title: "Agent Deck",
      body: event.data ? event.data.text() : "Session update received.",
    }
  }

  const title = payload.title || "Agent Deck"
  const options = {
    body: payload.body || "Session update received.",
    icon: payload.icon || DEFAULT_NOTIFICATION_ICON,
    badge: payload.badge || DEFAULT_NOTIFICATION_ICON,
    tag: payload.tag || `agentdeck-${payload.sessionId || "session"}`,
    renotify: !!payload.renotify,
    requireInteraction: !!payload.requireInteraction,
    data: {
      path: payload.path || "/",
      sessionId: payload.sessionId || "",
      profile: payload.profile || "",
      status: payload.status || "",
    },
  }

  // An approval push: Deny (only with a ticket) answers the "No" option
  // from the lock screen; Review, or a tap, opens the session's card.
  // Approve always needs the app. Without action buttons (iOS) a tap opens it.
  const approval = payload.approval
  if (approval && typeof approval === "object") {
    options.requireInteraction = true
    options.actions = [{ action: "review", title: "Review" }]
    const deny = Array.isArray(approval.options) ? approval.options[0] : null
    if (approval.ticket && deny && deny.choice) {
      options.actions.unshift({ action: "deny", title: "Deny" })
      options.data.ticket = approval.ticket
      options.data.choice = deny.choice
    }
  }

  event.waitUntil(self.registration.showNotification(title, options))
})

// denyFromPush posts the push's ticket with the owner's cookie. The server
// re-reads the pane and sends nothing on any doubt; the push is then
// replaced by one saying what happened.
async function denyFromPush(notification) {
  const data = notification.data || {}
  let body = "Not sent. Answer in the app."
  let postStarted = false
  try {
    const sub = await self.registration.pushManager.getSubscription()
    const payload = JSON.stringify({ ticket: data.ticket, choice: data.choice, endpoint: sub ? sub.endpoint : "" })
    postStarted = true
    const res = await fetch("/api/push/answer", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: payload,
    })
    if (res.ok) {
      body = "Denied."
    } else {
      let code = ""
      try {
        const errBody = typeof res.json === "function" ? await res.json() : null
        code = errBody && errBody.error && errBody.error.code ? String(errBody.error.code) : ""
      } catch (_parseErr) {
        code = ""
      }
      if (code === "ANSWER_UNCONFIRMED" || (res.status >= 500 && code !== "NOT_SENT")) {
        body = "May have been sent. Check in the app."
      }
    }
  } catch (_err) {
    // The server may have acted before the response was lost.
    if (postStarted) {
      body = "Couldn't confirm the denial. Check in the app."
    }
  }
  return self.registration.showNotification(notification.title || "Agent Deck", {
    body,
    tag: notification.tag,
    icon: DEFAULT_NOTIFICATION_ICON,
    data: { path: data.path || "/", sessionId: data.sessionId || "" },
  })
}

self.addEventListener("notificationclick", (event) => {
  event.notification.close()
  if (event.action === "deny") {
    event.waitUntil(denyFromPush(event.notification))
    return
  }
  const data = event.notification.data || {}
  const relativePath = typeof data.path === "string" && data.path ? data.path : "/"
  const targetURL = new URL(relativePath, self.location.origin).toString()

  event.waitUntil(
    clients.matchAll({ type: "window", includeUncontrolled: true }).then((allClients) => {
      for (const client of allClients) {
        const clientURL = new URL(client.url)
        if (clientURL.origin !== self.location.origin) {
          continue
        }
        if ("focus" in client) {
          if ("navigate" in client) {
            client.navigate(targetURL)
          }
          return client.focus()
        }
      }
      if (clients.openWindow) {
        return clients.openWindow(targetURL)
      }
      return undefined
    }),
  )
})

async function handleNavigate(req) {
  try {
    // Never cached: the response keeps its URL (a first visit's ?token=) and
    // can be a proxy sign-in page. The install-time copy of "/" serves offline.
    return await fetch(req)
  } catch (_err) {
    const cache = await caches.open(SHELL_CACHE)
    const cached = await cache.match("/")
    if (cached) {
      return cached
    }
    return new Response(
      "<!doctype html><title>Agent Deck Offline</title><p>Agent Deck server unavailable.</p>",
      {
        status: 503,
        headers: { "Content-Type": "text/html; charset=utf-8" },
      },
    )
  }
}

async function handleRuntimeRequest(req, pathname) {
  try {
    return await fetch(req)
  } catch (_err) {
    if (pathname.startsWith("/api/")) {
      return new Response(
        JSON.stringify({
          error: {
            code: "SERVER_UNAVAILABLE",
            message: "Agent Deck server unavailable",
          },
        }),
        {
          status: 503,
          headers: { "Content-Type": "application/json; charset=utf-8" },
        },
      )
    }

    return new Response("Agent Deck server unavailable", { status: 503 })
  }
}

async function handleShellAsset(req, url) {
  const cache = await caches.open(SHELL_CACHE)
  const cached = await cache.match(req)
  if (cached) {
    return cached
  }

  try {
    const fresh = await fetch(req)
    // Store build assets only: never a page, and never a URL carrying the auth token.
    const cacheable =
      (url.pathname.startsWith("/static/") || url.pathname === "/manifest.webmanifest") &&
      !url.searchParams.has("token")
    if (cacheable && fresh && fresh.status === 200 && !fresh.redirected) {
      cache.put(req, fresh.clone())
    }
    return fresh
  } catch (_err) {
    const offlineMatch = await cache.match(req, { ignoreSearch: true })
    if (offlineMatch) {
      return offlineMatch
    }
    const fallback = await cache.match("/")
    if (fallback) {
      return fallback
    }
    return new Response("offline", { status: 503 })
  }
}
