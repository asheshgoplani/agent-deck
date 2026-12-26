// boot.js -- upgrades stale Service Workers before main.js opens SSE streams,
// then imports ./main.js at its canonical URL so module singletons stay shared.
export const RELOAD_KEY = 'agentdeck.swBuildReload'
const UPDATE_TIMEOUT_MS = 1200

function currentBuildTag() {
  try {
    return new URL(import.meta.url).searchParams.get('v') || ''
  } catch (_e) {
    return ''
  }
}

function defaultCaches() {
  try {
    return typeof caches !== 'undefined' ? caches : undefined
  } catch (_e) {
    return undefined
  }
}

function defaultSessionStorage() {
  try {
    return typeof sessionStorage !== 'undefined' ? sessionStorage : undefined
  } catch (_e) {
    return undefined
  }
}

export async function upgradeStaleServiceWorker({
  buildTag = currentBuildTag(),
  nav = typeof navigator !== 'undefined' ? navigator : undefined,
  cacheStorage = defaultCaches(),
  storage = defaultSessionStorage(),
  loc = typeof window !== 'undefined' ? window.location : undefined,
  timeoutMs = UPDATE_TIMEOUT_MS,
} = {}) {
  if (!buildTag) return false
  if (!nav || nav.onLine === false) return false
  if (!nav.serviceWorker || !nav.serviceWorker.controller) {
    return false
  }
  if (!cacheStorage || !storage || !loc) return false
  // Space-separated build tags this tab already reloaded for (an older
  // single-tag value reads as a one-entry list).
  let tried
  try {
    tried = (storage.getItem(RELOAD_KEY) || '').split(' ').filter(Boolean)
  } catch (_e) {
    return false
  }
  if (tried.includes(buildTag)) return false

  let staleKeys = []
  try {
    const keys = await cacheStorage.keys()
    staleKeys = keys.filter((k) => k.startsWith('agentdeck-shell-') && !k.includes(buildTag))
  } catch (_e) {
    return false
  }
  if (staleKeys.length === 0) return false

  // Evict stale shell caches immediately: even if an older SW stays pinned in
  // "active" by an open /events/* FetchEvent in another tab, reloading once
  // fetches fresh CSS, JS, and webfonts instead of stale cached copies.
  try {
    await Promise.all(staleKeys.map((k) => cacheStorage.delete(k)))
  } catch (_e) {}

  try {
    let timer = null
    const switched = new Promise((resolve) => {
      const onChange = () => {
        if (timer) clearTimeout(timer)
        resolve(true)
      }
      nav.serviceWorker.addEventListener('controllerchange', onChange, { once: true })
      timer = setTimeout(() => {
        nav.serviceWorker.removeEventListener('controllerchange', onChange)
        resolve(false)
      }, timeoutMs)
    })
    const reg = await nav.serviceWorker.register('/sw.js', { scope: '/' })
    reg.update().catch(() => {})
    await switched
  } catch (_e) {
    // Still reload once below so the cleared shell cache repopulates fresh.
  }

  // Remember every build tried, not only the last: with two builds behind
  // one address (rolling deploy) a last-tag-only guard reloads A -> B -> A
  // without end. Fail closed if sessionStorage cannot keep the list (quota
  // exceeded, legacy private mode), or an old SW pinned by another tab could
  // trigger a reload loop.
  try {
    storage.setItem(RELOAD_KEY, [...tried, buildTag].join(' '))
    if (!(storage.getItem(RELOAD_KEY) || '').split(' ').includes(buildTag)) return false
  } catch (_e) {
    return false
  }
  loc.reload()
  return true
}

export function bootApp({ loadMain = () => import('./main.js'), ...opts } = {}) {
  return upgradeStaleServiceWorker(opts)
    .catch(() => false)
    .then((reloading) => {
      if (!reloading) return loadMain()
      return undefined
    })
}

if (typeof window !== 'undefined' && typeof document !== 'undefined') {
  bootApp()
}
