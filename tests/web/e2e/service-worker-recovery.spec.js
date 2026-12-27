// e2e/service-worker-recovery.spec.js -- network-loss recovery alongside the
// production service worker. sw.js lets EventSource streams (/events/* and
// any Accept: text/event-stream) bypass it to the network, so EventSource only
// retries native network failures and never pins an upgraded worker in
// "waiting".

import { test, expect } from '@playwright/test'
import { expandSeededCollapsedGroups } from '../helpers/seededSidebar.js'

const RECOVERED_TITLE = 'recovered-after-offline'
const OLD_SERVICE_WORKER = `
self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', event => event.waitUntil(self.clients.claim()))
`

test.describe('service worker SSE recovery', () => {
  test.beforeEach(async ({ request }) => {
    const reset = await request.post('/__fixture/reset')
    expect(reset.status()).toBe(204)
    const clearOutage = await request.post('/__fixture/stream-outage?enabled=false')
    expect(clearOutage.status()).toBe(200)
  })

  // replacedOnOnline ages the streams past the young-stream limit, so the
  // 'online' fired by setOffline(false) replaces them before the outage.
  async function streamsRecoverAfterTransientOutage({ context, page, request }, replacedOnOnline) {
    if (replacedOnOnline) await page.clock.install()
    let serveOldWorker = true
    await context.route('**/sw.js', async (route) => {
      if (serveOldWorker) {
        await route.fulfill({
          status: 200,
          contentType: 'application/javascript; charset=utf-8',
          headers: { 'Cache-Control': 'no-store', 'Service-Worker-Allowed': '/' },
          body: OLD_SERVICE_WORKER,
        })
        return
      }
      await route.continue()
    })

    // Retain references to the EventSource objects created by main.js. This
    // observes the app's singleton lifecycle without replacing native SSE.
    await page.addInitScript(() => {
      const NativeEventSource = window.EventSource
      const nativeFetch = window.fetch.bind(window)
      window.__agentDeckAppSSE = []
      window.__agentDeckSSEProbeStatuses = []
      // Registered before main.js, so its 'online' wake has run once this counts.
      window.__agentDeckOnlineEvents = 0
      window.addEventListener('online', () => { window.__agentDeckOnlineEvents += 1 })
      window.fetch = async (...args) => {
        const response = await nativeFetch(...args)
        const rawURL = typeof args[0] === 'string' ? args[0] : args[0]?.url
        if (rawURL && new URL(rawURL, location.href).pathname.startsWith('/events/')) {
          window.__agentDeckSSEProbeStatuses.push(response.status)
        }
        return response
      }
      window.EventSource = new Proxy(NativeEventSource, {
        construct(Target, args) {
          const source = new Target(...args)
          const state = { source, errors: 0 }
          source.addEventListener('error', () => { state.errors += 1 })
          window.__agentDeckAppSSE.push(state)
          return source
        },
      })
    })

    await expandSeededCollapsedGroups(page)
    await page.goto('/')
    await expect(page.locator('.sess')).toHaveCount(4, { timeout: 5000 })

    // First install a distinct older worker and let it control this page.
    await page.evaluate(async () => { await navigator.serviceWorker.ready })
    await page.reload()
    await page.waitForFunction(() => navigator.serviceWorker.controller !== null)
    await page.waitForFunction(() => window.__agentDeckAppSSE.length === 2)

    // Serve the production worker and prove skipWaiting + clients.claim
    // activate the changed script in this already-open document.
    serveOldWorker = false
    const activatedInPlace = await page.evaluate(async () => {
      const registration = await navigator.serviceWorker.getRegistration('/')
      const previous = navigator.serviceWorker.controller
      await new Promise((resolve, reject) => {
        const timeout = setTimeout(() => reject(new Error('service worker update timed out')), 5000)
        navigator.serviceWorker.addEventListener('controllerchange', () => {
          clearTimeout(timeout)
          resolve()
        }, { once: true })
        registration.update().catch(reject)
      })
      return navigator.serviceWorker.controller !== previous
    })
    expect(activatedInPlace).toBe(true)
    await context.unroute('**/sw.js')

    await context.setOffline(true)

    // REST callers keep the structured 503 fallback while offline.
    const apiFallback = await page.evaluate(async () => {
      const response = await fetch('/api/menu')
      return { status: response.status, body: await response.json() }
    })
    expect(apiFallback.status).toBe(503)
    expect(apiFallback.body.error.code).toBe('SERVER_UNAVAILABLE')

    if (replacedOnOnline) {
      await page.clock.fastForward(await page.evaluate(async () => (await import('/static/app/sseWake.js')).SSE_YOUNG_STREAM_MS))
    }
    await context.setOffline(false)
    // That 'online' wake replaces both streams once they are past the
    // young-stream limit (a slow run, or replacedOnOnline). Either way the
    // newest two are OPEN, and later counts are relative to them.
    await page.waitForFunction(() => window.__agentDeckOnlineEvents > 0)
    await page.waitForFunction(() =>
      window.__agentDeckAppSSE.slice(-2).every(state => state.source.readyState === 1))
    const base = await page.evaluate(() => window.__agentDeckAppSSE.length)
    if (replacedOnOnline) expect(base).toBe(4)

    // Terminate both established response bodies, then return a transient
    // 503 to their native reconnect and to the app's readiness probe.
    const outage = await request.post('/__fixture/stream-outage?enabled=true')
    expect(outage.status()).toBe(200)
    expect((await outage.json()).disconnected).toBe(2)
    await expect.poll(
      () => page.evaluate(() => window.__agentDeckAppSSE.slice(-2).map(state => state.source.readyState)),
      { timeout: 5000 },
    ).toEqual([2, 2])

    // The recovery probe must tolerate a transient 503 while the service
    // remains unavailable rather than consuming its only retry.
    await expect.poll(
      () => page.evaluate(() => window.__agentDeckSSEProbeStatuses.filter(status => status === 503).length),
      { timeout: 10000 },
    ).toBeGreaterThanOrEqual(1)

    const restored = await request.post('/__fixture/stream-outage?enabled=false')
    expect(restored.status()).toBe(200)

    const titleUpdate = await request.patch('/api/sessions/sess-003', {
      data: { title: RECOVERED_TITLE },
    })
    expect(titleUpdate.status()).toBe(200)
    const statusUpdate = await request.post('/__fixture/session/sess-002/status?to=waiting')
    expect(statusUpdate.status()).toBe(204)

    await page.waitForFunction(n => window.__agentDeckAppSSE.length === n, base + 2)
    await expect.poll(
      () => page.evaluate(() => window.__agentDeckAppSSE.slice(-2).map(state => state.source.readyState)),
      { timeout: 10000 },
    ).toEqual([1, 1])

    // The existing menu source must repaint the DOM with the new title.
    await expect(page.locator('.sess .tt', { hasText: RECOVERED_TITLE })).toHaveCount(1, { timeout: 10000 })

    // The existing command-center source must also repaint its live totals.
    if ((page.viewportSize()?.width || 1280) < 768) {
      await page.locator('[data-testid="mobile-tab-command-center"]').click()
    } else {
      await page.locator('.top-tab', { hasText: 'Command Center' }).click()
    }
    await expect(page.locator('[data-testid="cc-totals"]')).toContainText('0 running', { timeout: 10000 })
    await expect(page.locator('[data-testid="cc-totals"]')).toContainText('1 waiting')

    // Explicit shutdown during a pending transient retry cancels recovery and
    // remains idempotent, even when browser wake events follow.
    const probeCountBeforeStopOutage = await page.evaluate(() =>
      window.__agentDeckSSEProbeStatuses.filter(status => status === 503).length,
    )
    const stopOutage = await request.post('/__fixture/stream-outage?enabled=true')
    expect(stopOutage.status()).toBe(200)
    expect((await stopOutage.json()).disconnected).toBe(2)
    await expect.poll(
      () => page.evaluate(() => window.__agentDeckSSEProbeStatuses.filter(status => status === 503).length),
      { timeout: 10000 },
    ).toBe(probeCountBeforeStopOutage + 2)
    await page.waitForTimeout(100)

    const stoppedCounts = await page.evaluate(async () => {
      const app = await import('/static/app/main.js')
      app.stopSSE()
      app.stopSSE()
      return {
        sources: window.__agentDeckAppSSE.length,
        probes: window.__agentDeckSSEProbeStatuses.length,
      }
    })
    const stopRestored = await request.post('/__fixture/stream-outage?enabled=false')
    expect(stopRestored.status()).toBe(200)
    await page.evaluate(() => {
      window.dispatchEvent(new Event('online'))
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await page.waitForTimeout(2500)
    expect(await page.evaluate(() => window.__agentDeckAppSSE.length)).toBe(stoppedCounts.sources)
    expect(await page.evaluate(() => window.__agentDeckSSEProbeStatuses.length)).toBe(stoppedCounts.probes)
    expect(await page.evaluate(() => window.__agentDeckAppSSE.slice(-2).map(state => state.source.readyState))).toEqual([2, 2])
  }

  test('existing menu and command-center streams recover after a transient outage', async ({ context, page, request }) => {
    await streamsRecoverAfterTransientOutage({ context, page, request }, false)
  })

  test('streams replaced by a visible online wake still recover after a transient outage', async ({ context, page, request }) => {
    await streamsRecoverAfterTransientOutage({ context, page, request }, true)
  })

  test('new native streams remain retryable when their first fetch is offline', async ({ context, page, request }) => {
    await page.goto('/')
    await page.evaluate(async () => { await navigator.serviceWorker.ready })
    await page.reload()
    await page.waitForFunction(() => navigator.serviceWorker.controller !== null)

    await context.setOffline(true)
    await page.evaluate(() => {
      window.__offlineNativeSSE = []
      for (const [path, eventType] of [
        ['/events/menu', 'menu'],
        ['/events/command-center', 'command-center'],
      ]) {
        const source = new EventSource(path)
        const state = { source, errors: 0, snapshots: [] }
        source.addEventListener('error', () => { state.errors += 1 })
        source.addEventListener(eventType, event => { state.snapshots.push(JSON.parse(event.data)) })
        window.__offlineNativeSSE.push(state)
      }
    })
    await page.waitForFunction(() => window.__offlineNativeSSE.every(state => state.errors > 0))
    expect(await page.evaluate(() => window.__offlineNativeSSE.map(state => state.source.readyState))).toEqual([0, 0])

    const update = await request.patch('/api/sessions/sess-003', {
      data: { title: RECOVERED_TITLE },
    })
    expect(update.status()).toBe(200)
    await context.setOffline(false)

    await page.waitForFunction(title => {
      const [menu, commandCenter] = window.__offlineNativeSSE
      return menu.snapshots.some(snapshot => snapshot.items?.some(item => item.session?.title === title)) &&
        commandCenter.snapshots.some(snapshot =>
          snapshot.conductors?.some(conductor =>
            conductor.sessions?.some(session => session.title === title),
          ),
        )
    }, RECOVERED_TITLE)
    await page.evaluate(() => window.__offlineNativeSSE.forEach(state => state.source.close()))
  })

  test('an upgraded worker activates while the app streams are open', async ({ context, page }) => {
    // A byte-changed copy of the production worker plays the running build;
    // the unmodified production worker is the upgrade.
    let servePreviousBuild = true
    await context.route('**/sw.js', async (route) => {
      if (!servePreviousBuild) return route.continue()
      const response = await route.fetch()
      await route.fulfill({ response, body: (await response.text()) + '\n// previous build\n' })
    })
    await page.addInitScript(() => {
      const NativeEventSource = window.EventSource
      window.__agentDeckAppSSE = []
      window.EventSource = new Proxy(NativeEventSource, {
        construct(Target, args) {
          const source = new Target(...args)
          window.__agentDeckAppSSE.push(source)
          return source
        },
      })
    })

    await page.goto('/')
    await page.evaluate(async () => { await navigator.serviceWorker.ready })
    await page.reload()
    await page.waitForFunction(() => navigator.serviceWorker.controller !== null)
    // main.js opened its streams while this worker controls the page.
    await page.waitForFunction(() =>
      window.__agentDeckAppSSE.length === 2 &&
      window.__agentDeckAppSSE.every(source => source.readyState === EventSource.OPEN),
    )

    servePreviousBuild = false
    const upgrade = await page.evaluate(async () => {
      const registration = await navigator.serviceWorker.getRegistration('/')
      const previous = registration.active
      await registration.update()
      const deadline = Date.now() + 5000
      while (registration.active === previous && Date.now() < deadline) {
        await new Promise(resolve => setTimeout(resolve, 100))
      }
      return {
        activated: registration.active !== previous,
        installing: registration.installing ? registration.installing.state : null,
        waiting: registration.waiting ? registration.waiting.state : null,
      }
    })
    expect(upgrade).toEqual({ activated: true, installing: null, waiting: null })
  })

  test('permanent auth failures wait for a browser wake before retrying', async ({ page, request }) => {
    await page.addInitScript(() => {
      const NativeEventSource = window.EventSource
      const nativeFetch = window.fetch.bind(window)
      window.__agentDeckAppSSE = []
      window.__agentDeckSSEProbeStatuses = []
      window.fetch = async (...args) => {
        const response = await nativeFetch(...args)
        const rawURL = typeof args[0] === 'string' ? args[0] : args[0]?.url
        if (rawURL && new URL(rawURL, location.href).pathname.startsWith('/events/')) {
          window.__agentDeckSSEProbeStatuses.push(response.status)
        }
        return response
      }
      window.EventSource = new Proxy(NativeEventSource, {
        construct(Target, args) {
          const source = new Target(...args)
          window.__agentDeckAppSSE.push(source)
          return source
        },
      })
    })

    await page.goto('/')
    await page.waitForFunction(() =>
      window.__agentDeckAppSSE.length === 2 &&
      window.__agentDeckAppSSE.every(source => source.readyState === EventSource.OPEN),
    )

    const outage = await request.post('/__fixture/stream-outage?enabled=true&status=401')
    expect(outage.status()).toBe(200)
    expect((await outage.json()).disconnected).toBe(2)
    await expect.poll(
      () => page.evaluate(() => window.__agentDeckSSEProbeStatuses.filter(status => status === 401).length),
      { timeout: 10000 },
    ).toBe(2)

    await page.waitForTimeout(2500)
    expect(await page.evaluate(() => window.__agentDeckSSEProbeStatuses.filter(status => status === 401).length)).toBe(2)
    expect(await page.evaluate(() => window.__agentDeckAppSSE.length)).toBe(2)

    const restored = await request.post('/__fixture/stream-outage?enabled=false')
    expect(restored.status()).toBe(200)
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await page.waitForFunction(() =>
      window.__agentDeckAppSSE.length === 4 &&
      window.__agentDeckAppSSE.slice(-2).every(source => source.readyState === EventSource.OPEN),
    )
  })

  test('recovers a peer that closes while another source is being probed', async ({ page }) => {
    await page.addInitScript(() => {
      class ControlledEventSource {
        static CONNECTING = 0
        static OPEN = 1
        static CLOSED = 2

        constructor(url) {
          this.url = url
          this.readyState = ControlledEventSource.OPEN
          this.listeners = new Map()
          window.__controlledSSE.push(this)
        }

        addEventListener(type, listener) {
          const listeners = this.listeners.get(type) || []
          listeners.push(listener)
          this.listeners.set(type, listeners)
        }

        close() { this.readyState = ControlledEventSource.CLOSED }

        emit(type) {
          for (const listener of this.listeners.get(type) || []) listener({})
        }
      }

      window.__controlledSSE = []
      window.EventSource = ControlledEventSource
      const nativeFetch = window.fetch.bind(window)
      window.__sseRecoveryProbes = []
      window.fetch = async (...args) => {
        const rawURL = typeof args[0] === 'string' ? args[0] : args[0]?.url
        const path = rawURL && new URL(rawURL, location.href).pathname
        if (!path?.startsWith('/events/')) return nativeFetch(...args)
        window.__sseRecoveryProbes.push(path)
        if (path === '/events/menu') {
          const commandCenter = window.__controlledSSE.find(source =>
            new URL(source.url, location.href).pathname === '/events/command-center')
          commandCenter.close()
          commandCenter.emit('error')
        }
        return new Response('', { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
      }
    })

    await page.goto('/')
    await page.waitForFunction(() => window.__controlledSSE.length === 2)
    await page.evaluate(() => {
      const menu = window.__controlledSSE.find(source =>
        new URL(source.url, location.href).pathname === '/events/menu')
      menu.close()
      menu.emit('error')
    })

    await expect.poll(
      () => page.evaluate(() => window.__sseRecoveryProbes),
      { timeout: 5000 },
    ).toEqual(['/events/menu', '/events/command-center'])

    // Both probes were ready, so both streams must have been reopened.
    await expect.poll(
      () => page.evaluate(() => window.__controlledSSE
        .filter(source => source.readyState === 1)
        .map(source => new URL(source.url, location.href).pathname)
        .sort()),
      { timeout: 5000 },
    ).toEqual(['/events/command-center', '/events/menu'])
  })

  test('recycles stalled CONNECTING, bfcache-restored and (after an online) old OPEN streams on wake, leaving healthy and young streams alone', async ({ page }) => {
    await page.addInitScript(() => {
      class ControlledEventSource {
        static CONNECTING = 0
        static OPEN = 1
        static CLOSED = 2

        constructor(url) {
          this.url = url
          this.readyState = ControlledEventSource.OPEN
          this.listeners = new Map()
          window.__controlledSSE.push(this)
        }

        addEventListener(type, listener) {
          const listeners = this.listeners.get(type) || []
          listeners.push(listener)
          this.listeners.set(type, listeners)
        }

        close() { this.readyState = ControlledEventSource.CLOSED }

        emit(type) {
          for (const listener of this.listeners.get(type) || []) listener({})
        }
      }

      window.__controlledSSE = []
      window.EventSource = ControlledEventSource
      const nativeFetch = window.fetch.bind(window)
      window.__sseWakeProbes = []
      window.fetch = async (...args) => {
        const rawURL = typeof args[0] === 'string' ? args[0] : args[0]?.url
        const path = rawURL && new URL(rawURL, location.href).pathname
        if (!path?.startsWith('/events/')) return nativeFetch(...args)
        window.__sseWakeProbes.push(path)
        return new Response('', { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
      }
    })

    await page.clock.install()
    await page.goto('/')
    await page.waitForFunction(() => window.__controlledSSE.length === 2)
    const youngMs = await page.evaluate(async () => (await import('/static/app/sseWake.js')).SSE_YOUNG_STREAM_MS)

    // Healthy OPEN streams on a short visibility wake must not be recycled.
    await page.evaluate(() => {
      const [menu] = window.__controlledSSE
      menu.emit('open')
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await page.waitForTimeout(150)
    expect(await page.evaluate(() => window.__sseWakeProbes.length)).toBe(0)

    // A CONNECTING menu stream that has just started is left alone on visibility wake.
    await page.evaluate(() => {
      const menu = window.__controlledSSE.find(s => new URL(s.url, location.href).pathname === '/events/menu')
      menu.readyState = 0
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await page.waitForTimeout(150)
    expect(await page.evaluate(() => window.__sseWakeProbes.length)).toBe(0)

    // Still CONNECTING past the young-stream limit, it is recycled.
    await page.clock.fastForward(youngMs)
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    await expect.poll(
      () => page.evaluate(() => window.__controlledSSE.length),
      { timeout: 5000 },
    ).toBe(3)

    // A bfcache restore (pageshow persisted) recycles both streams.
    await page.evaluate(() => {
      const ev = new Event('pageshow')
      Object.defineProperty(ev, 'persisted', { value: true })
      window.dispatchEvent(ev)
    })
    await expect.poll(
      () => page.evaluate(() => window.__controlledSSE.length),
      { timeout: 5000 },
    ).toBe(5)

    // After a Wi-Fi to mobile data switch both streams can still say OPEN with
    // the menu connected. A visible online wake replaces them, unless young.
    await page.evaluate(() => {
      window.__controlledSSE.findLast(s => new URL(s.url, location.href).pathname === '/events/menu').emit('open')
      window.dispatchEvent(new Event('online'))
    })
    await page.waitForTimeout(150)
    expect(await page.evaluate(() => window.__controlledSSE.length)).toBe(5)
    await page.clock.fastForward(youngMs)
    await page.evaluate(() => window.dispatchEvent(new Event('online')))
    await expect.poll(
      () => page.evaluate(() => window.__controlledSSE.length),
      { timeout: 5000 },
    ).toBe(7)

    // The same switch made while hidden (from the OS settings, or 'online'
    // landing just before a short wake) is replayed by the next visible wake.
    const streamCount = () => page.evaluate(() => window.__controlledSSE.length)
    const openNewestMenu = () => page.evaluate(() =>
      window.__controlledSSE.findLast(s => new URL(s.url, location.href).pathname === '/events/menu').emit('open'))
    const setVisibility = (v) => page.evaluate((v) => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
      document.dispatchEvent(new Event('visibilitychange'))
    }, v)
    const onlineWhileHiddenThenShortWake = async () => {
      await openNewestMenu()
      await setVisibility('hidden')
      await page.evaluate(() => window.dispatchEvent(new Event('online')))
      // Nothing is replaced while hidden.
      await page.waitForTimeout(150)
      expect(await page.evaluate(() => window.__controlledSSE.slice(-2).map(s => s.readyState))).toEqual([1, 1])
      expect(await streamCount()).toBe(7)
      await setVisibility('visible')
    }
    await onlineWhileHiddenThenShortWake()
    await page.waitForTimeout(150)
    expect(await streamCount()).toBe(7)
    await page.clock.fastForward(youngMs)
    await onlineWhileHiddenThenShortWake()
    await expect.poll(streamCount, { timeout: 5000 }).toBe(9)

    // The replay is used once: a later short wake without 'online' keeps old streams.
    await page.clock.fastForward(youngMs)
    await openNewestMenu()
    await setVisibility('hidden')
    await setVisibility('visible')
    await page.waitForTimeout(150)
    expect(await streamCount()).toBe(9)
  })

  test('a wake recycle refused by the server shows disconnected, not connecting', async ({ page }) => {
    await page.addInitScript(() => {
      class ControlledEventSource {
        static CONNECTING = 0
        static OPEN = 1
        static CLOSED = 2

        constructor(url) {
          this.url = url
          this.readyState = ControlledEventSource.OPEN
          this.listeners = new Map()
          window.__controlledSSE.push(this)
        }

        addEventListener(type, listener) {
          const listeners = this.listeners.get(type) || []
          listeners.push(listener)
          this.listeners.set(type, listeners)
        }

        close() { this.readyState = ControlledEventSource.CLOSED }

        emit(type) {
          for (const listener of this.listeners.get(type) || []) listener({})
        }
      }

      window.__controlledSSE = []
      window.EventSource = ControlledEventSource
      const nativeFetch = window.fetch.bind(window)
      window.__sseWakeProbes = []
      window.fetch = async (...args) => {
        const rawURL = typeof args[0] === 'string' ? args[0] : args[0]?.url
        const path = rawURL && new URL(rawURL, location.href).pathname
        if (!path?.startsWith('/events/')) return nativeFetch(...args)
        window.__sseWakeProbes.push(path)
        // The token expired while the phone slept: a terminal probe result.
        return new Response('', { status: 401 })
      }
    })
    const connection = () => page.evaluate(async () => (await import('/static/app/state.js')).connectionSignal.value)

    await page.clock.install()
    await page.goto('/')
    await page.waitForFunction(() => window.__controlledSSE.length === 2)
    await page.evaluate(() => window.__controlledSSE[0].emit('open'))
    await expect.poll(connection).toBe('connected')

    // The menu stream stalled in CONNECTING; the wake recycles it and probes.
    await page.clock.fastForward(await page.evaluate(async () => (await import('/static/app/sseWake.js')).SSE_YOUNG_STREAM_MS))
    await page.evaluate(() => {
      const menu = window.__controlledSSE.find(s => new URL(s.url, location.href).pathname === '/events/menu')
      menu.readyState = 0
      document.dispatchEvent(new Event('visibilitychange'))
    })
    await expect.poll(() => page.evaluate(() => window.__sseWakeProbes), { timeout: 5000 }).toContain('/events/menu')
    await expect.poll(connection, { timeout: 5000 }).toBe('disconnected')
    expect(await page.evaluate(() => window.__controlledSSE.length)).toBe(2)
  })
})
