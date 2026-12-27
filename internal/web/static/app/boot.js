// boot.js -- upgrades stale Service Workers before main.js opens SSE streams,
// then imports ./main.js at its canonical URL so module singletons stay shared.
export const RELOAD_KEY = 'agentdeck.swBuildReload'
// Cap on register() + update() + the wait for the new worker to activate.
const UPDATE_TIMEOUT_MS = 10000
// A new worker still "installed" this long after reaching that state is held
// back by another tab on the old worker; reload then instead of at the deadline.
const INSTALLED_GRACE_MS = 1000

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

// Resolves once the new worker is activated (or controls the page), shortly
// after it is installed without taking over, when there is no new worker to
// wait for, or at the deadline. One deadline covers
// register(), update() and the state wait, so a stalled script fetch cannot
// keep main.js from loading; a late answer only reaches the finished guard.
function waitForNewWorker(sw, timeoutMs) {
  return new Promise((resolve) => {
    const cleanup = []
    let done = false
    const finish = () => {
      if (done) return
      done = true
      cleanup.forEach((fn) => fn())
      resolve()
    }
    const timer = setTimeout(finish, timeoutMs)
    cleanup.push(() => clearTimeout(timer))
    sw.addEventListener('controllerchange', finish)
    cleanup.push(() => sw.removeEventListener('controllerchange', finish))
    Promise.resolve()
      .then(() => sw.register('/sw.js', { scope: '/' }))
      .then(async (reg) => {
        await reg.update().catch(() => {})
        const worker = reg.installing || reg.waiting
        if (!worker || done) return finish()
        let graceTimer
        const onState = () => {
          if (worker.state === 'activated' || worker.state === 'redundant') finish()
          else if (worker.state === 'installed' && !graceTimer) {
            graceTimer = setTimeout(finish, INSTALLED_GRACE_MS)
            cleanup.push(() => clearTimeout(graceTimer))
          }
        }
        worker.addEventListener('statechange', onState)
        cleanup.push(() => worker.removeEventListener('statechange', onState))
        onState()
      })
      .catch(finish)
  })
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
    await waitForNewWorker(nav.serviceWorker, timeoutMs)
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
