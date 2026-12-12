// e2e/terminal-plain-links.spec.js -- plain-text URLs in the web terminal (#3475).
//
// Before the fix only OSC 8 hyperlinks were clickable: a bare https:// or
// file:// URL a session printed (Claude Code writes bare URLs in replies) was
// plain text. Now the terminal registers a link provider for plain http(s)
// and file URLs and opens them through the same policy as OSC 8 links:
// http(s) confirms unless trusted, file links copy the path outside
// `[web] file_link_roots`, and no other scheme becomes a link.
//
// The pane is faked as in terminal-links.spec.js: the WebSocket emits the
// text and records what the terminal sends back.

import { test, expect } from '@playwright/test'

const WEB_LINK = 'https://example.com/plain%20docs'
const FILE_LINK = 'file:///etc/hosts'

async function bootPane(page, { capture }) {
  await page.addInitScript(({ webLink, fileLink, capture }) => {
    Object.defineProperty(navigator, 'platform', { get: () => 'MacIntel' })
    window.__confirmCalls = []
    window.__openedLinks = []
    window.__openCalls = 0
    window.__sentInput = []
    window.confirm = (message) => {
      window.__confirmCalls.push(message)
      return true
    }
    window.open = () => {
      window.__openCalls++
      return {
        opener: {},
        location: {
          set href(value) { window.__openedLinks.push(value) },
          get href() { return window.__openedLinks[window.__openedLinks.length - 1] },
        },
      }
    }
    const NativeWebSocket = window.WebSocket
    window.WebSocket = class extends EventTarget {
      static OPEN = 1
      constructor(url) {
        super()
        if (!url.includes('/ws/session/')) return new NativeWebSocket(url)
        this.readyState = 1
        queueMicrotask(() => {
          this.dispatchEvent(new Event('open'))
          this.dispatchEvent(new MessageEvent('message', {
            data: JSON.stringify({ type: 'status', event: 'terminal_attached' }),
          }))
          // Plain text, no OSC 8: row 1 the web link, row 2 the file link,
          // row 3 a javascript: URL that must never become a link.
          const out = '\x1b[2J\x1b[H' + `see ${webLink} now` + '\r\n' +
            `see ${fileLink} now` + '\r\n' +
            'see javascript://x/%0aalert(1) now' + '\r\n' +
            (capture ? '\x1b[?1000h\x1b[?1006h' : '')
          this.dispatchEvent(new MessageEvent('message', { data: new TextEncoder().encode(out).buffer }))
          window.__terminalOutputSent = true
        })
      }
      send(data) {
        try {
          const msg = JSON.parse(data)
          if (msg.type === 'input') window.__sentInput.push(msg.data)
        } catch (_) { /* binary frames are not input */ }
      }
      close() { this.readyState = 3; this.dispatchEvent(new Event('close')) }
    }
  }, { webLink: WEB_LINK, fileLink: FILE_LINK, capture })

  await page.goto('/')
  await page.locator('.sess').first().click()
  const screen = page.locator('.xterm-screen')
  await expect(screen).toBeVisible()
  await page.waitForFunction(() => window.__terminalOutputSent)
  await page.waitForTimeout(100)
  return screen.boundingBox()
}

const mouseReports = (page) =>
  page.evaluate(() => window.__sentInput.filter((d) => d.includes('\x1b[<')).length)

test.beforeEach(async ({ request }, testInfo) => {
  test.skip(testInfo.project.name !== 'chromium-desktop', 'pointer clicks are covered on desktop')
  await request.post('/__fixture/reset')
})

test('a plain-text https URL opens on click through the confirm policy', async ({ page }) => {
  const box = await bootPane(page, { capture: false })
  const x = box.x + 80
  const y = box.y + 9

  await page.mouse.move(x, y)
  await page.mouse.move(x + 2, y)
  await page.mouse.click(x + 2, y)

  // example.com is not trusted, so it confirmed; %20 stayed part of the URL.
  await expect.poll(() => page.evaluate(() => window.__openedLinks)).toEqual([WEB_LINK])
  expect(await page.evaluate(() => window.__confirmCalls.length)).toBe(1)
})

test('Cmd-click on a plain-text file:// URL in a mouse-capturing pane copies the path', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const box = await bootPane(page, { capture: true })
  const x = box.x + 80
  const y = box.y + 26

  await page.evaluate(() => navigator.clipboard.writeText('sentinel'))
  await page.mouse.move(x, y)
  await page.mouse.move(x + 2, y)
  const reportsBefore = await mouseReports(page)
  await page.keyboard.down('Meta')
  await page.mouse.down()
  await page.mouse.up()
  await page.keyboard.up('Meta')

  await expect(page.getByTestId('toast').filter({ hasText: '/etc/hosts' })).toBeVisible()
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe('/etc/hosts')
  expect(await page.evaluate(() => window.__openCalls)).toBe(0)
  expect(await page.evaluate(() => window.__confirmCalls.length)).toBe(0)
  // The modifier-click never reached the app.
  expect(await mouseReports(page)).toBe(reportsBefore)
})

test('a plain-text javascript: URL is not a link', async ({ page }) => {
  const box = await bootPane(page, { capture: false })
  const x = box.x + 80
  const y = box.y + 43

  await page.mouse.move(x, y)
  await page.mouse.move(x + 2, y)
  await page.mouse.click(x + 2, y)
  await page.waitForTimeout(300)

  expect(await page.evaluate(() => window.__openCalls)).toBe(0)
  expect(await page.evaluate(() => window.__confirmCalls.length)).toBe(0)
  await expect(page.getByTestId('toast')).toHaveCount(0)
})
