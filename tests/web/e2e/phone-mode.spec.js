// e2e/phone-mode.spec.js -- the opt-in phone layout ([web] phone_view).
// The switch is the phone_view meta tag the server writes into index.html.
// It is forced by rewriting the page, so the fixture server needs no config.
// Phone project only.
import { expect, test } from '@playwright/test'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

test.use({ serviceWorkers: 'block' })

test.describe('phone mode', () => {
  test.skip(({ viewport }) => (viewport?.width || 1280) > 720, 'phone project only')

  async function setPhoneView(page, on) {
    await page.route(url => url.pathname === '/' || url.pathname.startsWith('/s/'), async route => {
      if (route.request().resourceType() !== 'document') return route.fallback()
      const response = await route.fetch()
      const body = (await response.text()).replace(
        '<meta name="agentdeck-phone-view" content="false"', `<meta name="agentdeck-phone-view" content="${on}"`)
      await route.fulfill({ response, body })
    })
  }

  test.beforeEach(async ({ request }) => {
    await request.post('/__fixture/reset')
  })

  test('lists sessions, opens Chat, shows the Terminal tab and returns', async ({ page }) => {
    await setPhoneView(page, true)
    await page.route('**/api/sessions/sess-001/timeline?*', route => route.fulfill({ json: {
      schema: 'agent-deck.recall.rows/v2',
      through_cursor: 'cursor',
      turns: [{ id: 'a', kind: 'assistant', body: 'Phone chat reply' }],
    } }))
    let connections = 0
    await page.routeWebSocket('**/ws/session/sess-001*', () => { connections++ })
    await page.goto('/')
    const shell = page.getByTestId('phone-shell')
    await expect(shell).toBeVisible()
    await expect(page.locator('.sidebar')).toHaveCount(0)
    await expect(shell.getByRole('heading', { name: 'Sessions' })).toBeVisible()
    await expect(shell.locator('[data-group-path="work"]')).toBeVisible()
    await expect(shell.locator('[data-session-id="sess-002"]')).toContainText('running')

    await shell.locator('[data-session-id="sess-001"]').click()
    await expect(page).toHaveURL(/\/s\/sess-001$/)
    await expect(shell.getByRole('heading', { name: 'agent-deck' })).toBeVisible()
    const chat = shell.getByRole('button', { name: 'Chat' })
    const terminal = shell.getByRole('button', { name: 'Terminal' })
    await expect(chat).toHaveAttribute('aria-pressed', 'true')
    await expect(shell.getByRole('region', { name: 'Chat history' }).getByText('Phone chat reply')).toBeVisible()
    expect(connections).toBe(0)

    await terminal.click()
    await expect(terminal).toHaveAttribute('aria-pressed', 'true')
    const xterm = shell.locator('.xterm-viewport')
    await expect(xterm).toBeVisible()
    await expect.poll(() => connections).toBe(1)
    await chat.click()
    await expect(xterm).toBeHidden()
    await terminal.click()
    await expect(xterm).toBeVisible()
    expect(connections).toBe(1)

    await shell.getByRole('button', { name: 'Back to sessions' }).click()
    await expect(page).toHaveURL(/\/$/)
    await expect(shell.getByRole('heading', { name: 'Sessions' })).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })

  test('opens a shell session straight in Terminal', async ({ page }) => {
    await setPhoneView(page, true)
    await page.routeWebSocket('**/ws/session/sess-004*', () => {})
    await page.goto('/s/sess-004')
    const shell = page.getByTestId('phone-shell')
    await expect(shell.locator('.xterm-viewport')).toBeVisible()
    await expect(shell.getByRole('group', { name: 'Session view' })).toHaveCount(0)
  })

  test('falls back to the desktop layout and back', async ({ page }) => {
    await setPhoneView(page, true)
    await page.goto('/')
    await page.getByTestId('phone-shell').getByRole('button', { name: 'Use desktop layout' }).click()
    await expect(page.locator('[data-testid="mobile-tabs"]')).toBeVisible()
    await page.reload()
    await expect(page.locator('[data-testid="mobile-tabs"]')).toBeVisible()
    await page.getByRole('button', { name: 'Phone layout' }).click()
    await expect(page.getByTestId('phone-shell')).toBeVisible()
  })

  test('keeps the Phone layout button under an open dialog', async ({ page }) => {
    await setPhoneView(page, true)
    await page.goto('/')
    await page.getByTestId('phone-shell').getByRole('button', { name: 'Use desktop layout' }).click()
    const button = page.getByRole('button', { name: 'Phone layout' })
    await expect(button).toBeVisible()
    await page.keyboard.press('Control+k')
    await expect(page.locator('[data-testid="command-palette"]')).toBeVisible()
    const onTop = await button.evaluate(b => {
      const r = b.getBoundingClientRect()
      return document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2) === b
    })
    expect(onTop).toBe(false)
  })

  test('searches and filters the session list', async ({ page }) => {
    await setPhoneView(page, true)
    await page.goto('/')
    const shell = page.getByTestId('phone-shell')
    await expect(shell.locator('[data-session-id="sess-003"]')).toBeVisible()
    await shell.getByRole('searchbox', { name: 'Search sessions' }).fill('innotrade')
    await expect(shell.locator('[data-session-id="sess-003"]')).toBeVisible()
    await expect(shell.locator('[data-session-id="sess-001"]')).toHaveCount(0)
    await expect(shell.locator('[data-group-path="personal"]')).toHaveCount(0)
    await shell.getByRole('searchbox', { name: 'Search sessions' }).fill('')
    await expect(shell.locator('[data-session-id="sess-001"]')).toBeVisible()

    const filter = shell.getByRole('button', { name: 'Filter: All' })
    await filter.click()
    await shell.getByRole('menuitemradio', { name: 'Running' }).click()
    await expect(shell.getByRole('button', { name: 'Filter: Running' })).toBeFocused()
    await expect(shell.locator('[data-session-id="sess-002"]')).toBeVisible()
    await expect(shell.locator('[data-session-id="sess-001"]')).toHaveCount(0)
    await shell.getByRole('button', { name: 'Filter: Running' }).click()
    await page.keyboard.press('Escape')
    await expect(shell.getByRole('menu')).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  })

  test('opens a remote session with Chat and Terminal tabs and returns to the list', async ({ page }) => {
    await setPhoneView(page, true)
    await page.route('**/api/remotes', route => route.fulfill({ json: { remotes: [
      { name: 'gpu', online: true, sessions: [{ id: 'r-1', title: 'train', tool: 'claude', status: 'waiting', group: 'ml' }] },
      { name: 'nas', online: false, sessions: [] },
    ] } }))
    await page.route('**/api/remotes/gpu/sessions/r-1/timeline?*', route => route.fulfill({ json: {
      schema: 'agent-deck.recall.rows/v2',
      through_cursor: 'cursor',
      turns: [{ id: 'a', kind: 'assistant', body: 'Remote chat reply' }],
    } }))
    await page.goto('/')
    const shell = page.getByTestId('phone-shell')
    const gpu = shell.getByRole('region', { name: 'Remote gpu' })
    await expect(gpu.locator('[data-session-id="r-1"]')).toContainText('Waiting for you')
    await expect(shell.getByRole('region', { name: 'Remote nas' })).toContainText('Offline')

    await gpu.locator('[data-session-id="r-1"]').click()
    await expect(page).toHaveURL(/\/s\/remote%3Agpu%3Ar-1$/)
    await expect(shell.getByRole('heading', { name: 'train' })).toBeVisible()
    await expect(shell.getByRole('region', { name: 'Chat history' }).getByText('Remote chat reply')).toBeVisible()
    await expect(shell.getByRole('button', { name: 'Chat' })).toHaveAttribute('aria-pressed', 'true')
    await expect(shell.getByRole('button', { name: 'Terminal' })).toHaveAttribute('aria-pressed', 'false')

    await shell.getByRole('button', { name: 'Back to sessions' }).click()
    await expect(page).toHaveURL(/\/$/)
    await expect(gpu.locator('[data-session-id="r-1"]')).toBeVisible()
  })

  test('creates a session in the chosen group and opens it', async ({ page }) => {
    const dir = mkdtempSync(join(tmpdir(), 'web-phone-create-'))
    try {
      await setPhoneView(page, true)
      await page.route('**/api/sessions/*/timeline?*', route => route.fulfill({ json: {
        schema: 'agent-deck.recall.rows/v2', through_cursor: 'cursor', turns: [],
      } }))
      await page.goto('/')
      const shell = page.getByTestId('phone-shell')
      await shell.getByRole('button', { name: 'New session' }).click()
      const dialog = shell.locator('.dialog')
      await expect(dialog).toBeVisible()
      await dialog.getByTestId('create-session-group-picker').selectOption('work/innotrade')
      await dialog.getByPlaceholder('session-name').fill('phone-made')
      await dialog.getByRole('combobox', { name: 'Working dir' }).fill(dir)
      const post = page.waitForRequest(r => r.method() === 'POST' && new URL(r.url()).pathname === '/api/sessions')
      await dialog.getByRole('button', { name: /Create session/ }).click()
      expect((await post).postDataJSON()).toMatchObject({ title: 'phone-made', groupPath: 'work/innotrade' })
      await expect(page).toHaveURL(/\/s\/sess-\d+$/)
      await expect(shell.getByRole('heading', { name: 'phone-made' })).toBeVisible()
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
      await shell.getByRole('button', { name: 'Back to sessions' }).click()
      await expect(shell.locator('[data-group-path="work/innotrade"]').getByText('phone-made')).toBeVisible()
    } finally {
      rmSync(dir, { recursive: true, force: true })
    }
  })

  test('keeps the desktop layout when the switch is off', async ({ page }) => {
    await setPhoneView(page, false)
    await page.goto('/')
    await expect(page.locator('[data-testid="mobile-tabs"]')).toBeVisible()
    await expect(page.getByTestId('phone-shell')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Phone layout' })).toHaveCount(0)
  })
})
