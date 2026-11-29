// e2e/phone-mode.spec.js -- the opt-in phone layout ([web] phone_view).
// The switch is the phone_view meta tag the server writes into index.html.
// It is forced by rewriting the page, so the fixture server needs no config.
// Phone project only.
import { expect, test } from '@playwright/test'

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

  test('keeps the desktop layout when the switch is off', async ({ page }) => {
    await setPhoneView(page, false)
    await page.goto('/')
    await expect(page.locator('[data-testid="mobile-tabs"]')).toBeVisible()
    await expect(page.getByTestId('phone-shell')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Phone layout' })).toHaveCount(0)
  })
})
