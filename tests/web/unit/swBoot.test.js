// unit/swBoot.test.js -- behavioral tests for sw.js streaming bypass and
// precache rules, and the boot.js one-reload-per-build guard.
import { describe, it, expect, vi } from 'vitest'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import vm from 'node:vm'

vi.mock('../../../internal/web/static/app/main.js', () => ({}))

import { upgradeStaleServiceWorker, bootApp } from '../../../internal/web/static/app/boot.js'

const swSource = readFileSync(resolve(import.meta.dirname, '../../../internal/web/static/sw.js'), 'utf8')
  .replace('{{SW_BUILD_ID}}', 'test-v2-abcdef0123456789')

describe('sw.js: streaming bypass, deferred skipWaiting, and offline boot.js', () => {
  function loadSW() {
    const listeners = {}
    const stored = new Map()
    let skipWaitingCalls = 0
    const addAllCalls = []
    let resolveAddAll
    const addAllPending = new Promise((r) => { resolveAddAll = r })
    const keyFor = (req, opts) => {
      const raw = typeof req === 'string' ? req : req.url
      const u = new URL(raw, 'https://hub.example')
      return opts?.ignoreSearch ? u.origin + u.pathname : u.href
    }
    class FakeResponse {
      constructor(body, init = {}) {
        this.body = body
        this.status = init.status ?? 200
        this.ok = this.status >= 200 && this.status < 300
        this.redirected = !!init.redirected
        this.headers = init.headers || {}
      }
      clone() {
        return new FakeResponse(this.body, {
          status: this.status,
          redirected: this.redirected,
          headers: this.headers,
        })
      }
    }
    const fakeCache = {
      addAll: async (urls) => {
        addAllCalls.push(...urls)
        await addAllPending
        for (const u of urls) stored.set(keyFor(u), new FakeResponse('cached:' + u, { status: 200 }))
      },
      match: async (req, opts) => {
        const key = keyFor(req, opts)
        if (stored.has(key)) return stored.get(key)
        if (opts?.ignoreSearch) {
          for (const [k, v] of stored.entries()) {
            if (keyFor(k, { ignoreSearch: true }) === key) return v
          }
        }
        return undefined
      },
      put: async (req, res) => { stored.set(keyFor(req), res) },
    }
    let nextFetch = async () => new FakeResponse('ok', { status: 200 })
    const self = {
      location: { origin: 'https://hub.example' },
      addEventListener: (type, fn) => { listeners[type] = fn },
      skipWaiting: async () => { skipWaitingCalls += 1 },
      clients: { claim: async () => {} },
    }
    vm.runInNewContext(swSource, {
      self,
      clients: self.clients,
      caches: { open: async () => fakeCache, keys: async () => [], delete: async () => true },
      URL,
      JSON,
      Response: FakeResponse,
      fetch: (...args) => nextFetch(...args),
      console,
    })
    return {
      listeners,
      stored,
      addAllCalls,
      resolveAddAll,
      FakeResponse,
      getSkipWaitingCalls: () => skipWaitingCalls,
      setFetch: (fn) => { nextFetch = fn },
    }
  }

  it('waits for cache.addAll before skipWaiting and precaches boot.js without /static/index.html', async () => {
    const sw = loadSW()
    const waits = []
    sw.listeners.install({ waitUntil: (p) => waits.push(p) })
    await Promise.resolve()
    await Promise.resolve()
    expect(sw.getSkipWaitingCalls()).toBe(0)
    sw.resolveAddAll()
    await Promise.all(waits)
    expect(sw.getSkipWaitingCalls()).toBe(1)
    expect(sw.addAllCalls).toContain('/static/app/boot.js')
    expect(sw.addAllCalls).not.toContain('/static/index.html')
  })

  it('never intercepts /events/* or /ws/* requests', () => {
    const sw = loadSW()
    for (const p of ['/events/menu', '/events/command-center', '/ws/session/1', '/ws/remotes/h/sessions/1']) {
      let responded = false
      sw.listeners.fetch({
        request: { method: 'GET', url: 'https://hub.example' + p, mode: 'cors', headers: new Headers() },
        respondWith: () => { responded = true },
      })
      expect(responded).toBe(false)
    }
  })

  it('never intercepts text/event-stream requests on other routes', () => {
    const sw = loadSW()
    const intercepted = (path, accept) => {
      let responded = false
      sw.listeners.fetch({
        request: { method: 'GET', url: 'https://hub.example' + path, mode: 'cors', headers: new Headers({ Accept: accept }) },
        respondWith: () => { responded = true },
      })
      return responded
    }
    // EventSource always sends Accept: text/event-stream.
    expect(intercepted('/api/costs/stream', 'text/event-stream')).toBe(false)
    expect(intercepted('/api/sessions/s1/timeline/stream?after=end', 'text/event-stream')).toBe(false)
    // Ordinary API calls keep the worker's offline 503 fallback.
    expect(intercepted('/api/menu', 'application/json')).toBe(true)
  })

  it('never writes a navigation response to the cache and serves the install copy of / offline', async () => {
    const sw = loadSW()
    const navigate = async (url) => {
      let p = null
      sw.listeners.fetch({
        request: { method: 'GET', url, mode: 'navigate', headers: new Headers() },
        respondWith: (r) => { p = r },
      })
      const res = await p
      await new Promise((r) => setTimeout(r, 0))
      return res
    }
    // A first visit carries ?token=; a captive proxy can answer 200 with its own page.
    sw.setFetch(async () => new sw.FakeResponse('fresh:index', { status: 200 }))
    expect((await navigate('https://hub.example/?token=secret')).body).toBe('fresh:index')
    expect((await navigate('https://hub.example/')).body).toBe('fresh:index')
    expect([...sw.stored.keys()]).toEqual([])

    const waits = []
    sw.listeners.install({ waitUntil: (p) => waits.push(p) })
    sw.resolveAddAll()
    await Promise.all(waits)
    sw.setFetch(async () => { throw new Error('offline') })
    expect((await navigate('https://hub.example/?token=secret')).body).toBe('cached:/')
  })

  it('fetches versioned boot.js?v= online, falls back to precached boot.js offline, and skips caching 206/redirected', async () => {
    const sw = loadSW()
    const waits = []
    sw.listeners.install({ waitUntil: (p) => waits.push(p) })
    sw.resolveAddAll()
    await Promise.all(waits)

    // Online: a new ?v= tag MUST bypass the unversioned precached /static/app/boot.js
    sw.setFetch(async () => new sw.FakeResponse('fresh:boot-v2', { status: 200 }))
    let onlineBootPromise = null
    sw.listeners.fetch({
      request: { method: 'GET', url: 'https://hub.example/static/app/boot.js?v=newtag2222222222', mode: 'cors', headers: new Headers() },
      respondWith: (p) => { onlineBootPromise = p },
    })
    expect((await onlineBootPromise).body).toBe('fresh:boot-v2')

    // Offline: an unseen ?v= tag falls back to precached /static/app/boot.js via ignoreSearch
    sw.setFetch(async () => { throw new Error('offline') })
    let offlineBootPromise = null
    sw.listeners.fetch({
      request: { method: 'GET', url: 'https://hub.example/static/app/boot.js?v=offline333333333', mode: 'cors', headers: new Headers() },
      respondWith: (p) => { offlineBootPromise = p },
    })
    expect((await offlineBootPromise).body).toBe('cached:/static/app/boot.js')

    sw.setFetch(async () => new sw.FakeResponse('part', { status: 206 }))
    let p206 = null
    sw.listeners.fetch({
      request: { method: 'GET', url: 'https://hub.example/static/fonts/a.woff2', mode: 'cors', headers: new Headers() },
      respondWith: (p) => { p206 = p },
    })
    await p206
    expect(sw.stored.has('https://hub.example/static/fonts/a.woff2')).toBe(false)

    sw.setFetch(async () => new sw.FakeResponse('redir', { status: 200, redirected: true }))
    let pRedir = null
    sw.listeners.fetch({
      request: { method: 'GET', url: 'https://hub.example/static/redir.js', mode: 'cors', headers: new Headers() },
      respondWith: (p) => { pRedir = p },
    })
    await pRedir
    expect(sw.stored.has('https://hub.example/static/redir.js')).toBe(false)
  })

  it('caches only /static/ assets and the manifest, never another path or a URL with a token', async () => {
    const sw = loadSW()
    sw.setFetch(async () => new sw.FakeResponse('fresh', { status: 200 }))
    const get = async (path) => {
      let p = null
      sw.listeners.fetch({
        request: { method: 'GET', url: 'https://hub.example' + path, mode: 'cors', headers: new Headers() },
        respondWith: (r) => { p = r },
      })
      const res = await p
      await new Promise((r) => setTimeout(r, 0))
      return res
    }
    for (const path of [
      '/static/app/x.js',
      '/manifest.webmanifest',
      '/favicon.ico',
      '/some/page.js',
      '/static/app/y.js?token=secret',
      '/manifest.webmanifest?token=secret',
    ]) {
      expect((await get(path)).body, path).toBe('fresh')
    }
    expect([...sw.stored.keys()].sort()).toEqual([
      'https://hub.example/manifest.webmanifest',
      'https://hub.example/static/app/x.js',
    ])
  })
})

describe('boot.js: one-reload-per-build guard', () => {
  function makeEnv({ keys = [], controller = {}, storedTag = null, onLine = true, emitChange = false } = {}) {
    const deleted = []
    const storage = new Map()
    if (storedTag !== null) storage.set('agentdeck.swBuildReload', storedTag)
    let reloads = 0
    const listeners = new Set()
    const sw = {
      controller,
      addEventListener: (t, fn) => { if (t === 'controllerchange') listeners.add(fn) },
      removeEventListener: (t, fn) => { if (t === 'controllerchange') listeners.delete(fn) },
      register: async () => ({
        update: async () => {
          if (emitChange) {
            for (const fn of [...listeners]) { listeners.delete(fn); fn() }
          }
        },
      }),
    }
    return {
      env: {
        buildTag: 'abcdef0123456789',
        nav: { onLine, serviceWorker: sw },
        cacheStorage: { keys: async () => keys, delete: async (k) => { deleted.push(k); return true } },
        storage: { getItem: (k) => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, v) },
        loc: { reload: () => { reloads += 1 } },
        timeoutMs: 30,
      },
      stats: () => ({ deleted, reloads, saved: storage.get('agentdeck.swBuildReload') ?? null }),
    }
  }

  it('evicts stale cache, stores tag, and reloads once on first visit', async () => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'] })
    expect(await upgradeStaleServiceWorker(env)).toBe(true)
    expect(stats()).toEqual({
      deleted: ['agentdeck-shell-old-1111111111111111'],
      reloads: 1,
      saved: 'abcdef0123456789',
    })
  })

  it('skips reload when sessionStorage already recorded this build tag', async () => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'], storedTag: 'abcdef0123456789' })
    expect(await upgradeStaleServiceWorker(env)).toBe(false)
    expect(stats().reloads).toBe(0)
    expect(stats().deleted).toEqual([])
  })

  it('skips reload when only current cache is present or controller is null or offline', async () => {
    for (const opts of [
      { keys: ['agentdeck-shell-1.16.46-abcdef0123456789'] },
      { keys: ['agentdeck-shell-old-1111111111111111'], controller: null },
      { keys: ['agentdeck-shell-old-1111111111111111'], onLine: false },
    ]) {
      const { env, stats } = makeEnv(opts)
      expect(await upgradeStaleServiceWorker(env)).toBe(false)
      expect(stats().reloads).toBe(0)
      expect(stats().deleted).toEqual([])
    }
  })

  it('still reloads exactly once when controllerchange fires immediately', async () => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'], emitChange: true })
    expect(await upgradeStaleServiceWorker(env)).toBe(true)
    expect(stats().reloads).toBe(1)
    expect(stats().saved).toBe('abcdef0123456789')
  })

  it('stops reloading when two builds alternate behind one address, but still tries a new build once', async () => {
    const saved = new Map()
    const storage = { getItem: (k) => saved.get(k) ?? null, setItem: (k, v) => saved.set(k, String(v)) }
    let reloads = 0
    const visit = async (tag, staleTag) => {
      const { env } = makeEnv({ keys: ['agentdeck-shell-1.0-' + staleTag] })
      Object.assign(env, { buildTag: tag, storage, loc: { reload: () => { reloads += 1 } } })
      return upgradeStaleServiceWorker(env)
    }
    const A = 'aaaaaaaaaaaaaaaa'
    const B = 'bbbbbbbbbbbbbbbb'
    // Rolling deploy: every load lands on the other build and finds its cache stale.
    for (let i = 0; i < 6; i++) await visit(i % 2 ? B : A, i % 2 ? A : B)
    expect(reloads).toBe(2)
    expect(await visit('cccccccccccccccc', B)).toBe(true)
    expect(reloads).toBe(3)
  })

  it('reloads by the deadline when register() or update() never settles, and a late answer adds no reload', async () => {
    const stalls = {
      register: (late) => () => new Promise((r) => { late.push(() => r({ update: async () => {} })) }),
      update: (late) => async () => ({ update: () => new Promise((r) => { late.push(r) }) }),
    }
    for (const [name, stall] of Object.entries(stalls)) {
      const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'] })
      const late = []
      env.nav.serviceWorker.register = stall(late)
      const result = await Promise.race([
        upgradeStaleServiceWorker(env),
        new Promise((r) => setTimeout(() => r('still waiting'), 1000)),
      ])
      expect(result, name).toBe(true)
      late.forEach((fn) => fn())
      await new Promise((r) => setTimeout(r, 20))
      expect(stats().reloads, name).toBe(1)
    }
  })

  it('waits for the new worker to activate instead of a fixed timer', async () => {
    const statechange = new Set()
    const worker = {
      state: 'installing',
      addEventListener: (t, fn) => { if (t === 'statechange') statechange.add(fn) },
      removeEventListener: (t, fn) => { statechange.delete(fn) },
      to(state) { this.state = state; for (const fn of [...statechange]) fn() },
    }
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'] })
    env.nav.serviceWorker.register = async () => ({ update: async () => {}, installing: worker, waiting: null })
    env.timeoutMs = 5000
    const done = upgradeStaleServiceWorker(env)
    await new Promise((r) => setTimeout(r, 20))
    worker.to('installed')
    await new Promise((r) => setTimeout(r, 20))
    expect(stats().reloads).toBe(0)
    worker.to('activated')
    expect(await Promise.race([done, new Promise((r) => setTimeout(() => r('still waiting'), 500))])).toBe(true)
    expect(stats().reloads).toBe(1)
    expect(statechange.size).toBe(0)
  })

  it('stops waiting about 1 s after the new worker is installed but another tab keeps the old one', async () => {
    // 'waiting': reg.waiting is already installed at registration; 'installing': it gets there later.
    for (const at of ['waiting', 'installing']) {
      const statechange = new Set()
      const worker = {
        state: at === 'waiting' ? 'installed' : 'installing',
        addEventListener: (t, fn) => { if (t === 'statechange') statechange.add(fn) },
        removeEventListener: (t, fn) => { statechange.delete(fn) },
      }
      const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'] })
      env.nav.serviceWorker.register = async () => ({
        update: async () => {},
        installing: at === 'installing' ? worker : null,
        waiting: at === 'waiting' ? worker : null,
      })
      env.timeoutMs = 5000
      const done = upgradeStaleServiceWorker(env)
      if (at === 'installing') {
        await new Promise((r) => setTimeout(r, 20))
        worker.state = 'installed'
        for (const fn of [...statechange]) fn()
      }
      // "installed" alone does not end the wait early.
      await new Promise((r) => setTimeout(r, 500))
      expect(stats().reloads, at).toBe(0)
      expect(await Promise.race([done, new Promise((r) => setTimeout(() => r('still waiting'), 1500))]), at).toBe(true)
      expect(stats().reloads, at).toBe(1)
      expect(statechange.size, at).toBe(0)
    }
  })

  it('skips reload when sessionStorage.setItem throws so a reload loop cannot occur', async () => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'] })
    env.storage = {
      getItem: () => null,
      setItem: () => { throw new Error('QuotaExceededError') },
    }
    expect(await upgradeStaleServiceWorker(env)).toBe(false)
    expect(stats().reloads).toBe(0)
  })

  it('bootApp reloads and does not load main.js when a live worker has a stale cache', async () => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'], controller: {} })
    let mainLoaded = 0
    await bootApp({ ...env, loadMain: () => { mainLoaded += 1; return 'loaded' } })
    expect(stats().reloads).toBe(1)
    expect(mainLoaded).toBe(0)
  })

  it.each([
    ['sessionStorage', 'storage'],
    ['caches', 'cacheStorage'],
  ])('loads main.js and skips reload when the %s getter throws SecurityError', async (globalName, option) => {
    const { env, stats } = makeEnv({ keys: ['agentdeck-shell-old-1111111111111111'], controller: {} })
    delete env[option] // make boot.js read the global
    const prev = Object.getOwnPropertyDescriptor(globalThis, globalName)
    let getterCalls = 0
    Object.defineProperty(globalThis, globalName, {
      configurable: true,
      get() { getterCalls += 1; throw new Error(`SecurityError: ${globalName} is blocked for this document.`) },
    })
    let mainLoaded = 0
    try {
      await bootApp({ ...env, loadMain: () => { mainLoaded += 1; return 'loaded' } })
    } finally {
      if (prev) Object.defineProperty(globalThis, globalName, prev)
      else delete globalThis[globalName]
    }
    expect(getterCalls).toBeGreaterThan(0)
    expect(mainLoaded).toBe(1)
    expect(stats().reloads).toBe(0)
  })

  it('loads main.js even if an unexpected getter throws during upgrade check', async () => {
    let mainLoaded = 0
    const badNav = {
      onLine: true,
      get serviceWorker() { throw new Error('unexpected SW access failure') },
    }
    await bootApp({
      buildTag: 'abcdef0123456789',
      nav: badNav,
      cacheStorage: { keys: async () => [] },
      storage: { getItem: () => null, setItem: () => {} },
      loc: { reload: () => {} },
      loadMain: () => { mainLoaded += 1; return 'loaded' },
    })
    expect(mainLoaded).toBe(1)
  })
})
