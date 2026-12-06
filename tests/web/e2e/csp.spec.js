// e2e/csp.spec.js -- the page Content-Security-Policy, checked in a real
// browser: the app boots under it (theme script, import map, module entry)
// with zero violations, and an inline script added at run time is refused on
// every route that serves an app page, including the static file paths.

import { test, expect } from '@playwright/test'

async function recordViolations(page) {
  await page.addInitScript(() => {
    window.__cspViolations = []
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(`${e.violatedDirective} ${e.blockedURI}`)
    })
  })
}

async function injectedInlineRuns(page) {
  return page.evaluate(() => new Promise((resolve) => {
    const s = document.createElement('script')
    s.textContent = 'window.__injectedInlineRan = true'
    document.head.appendChild(s)
    setTimeout(() => resolve(!!window.__injectedInlineRan), 200)
  }))
}

test.describe('content security policy', () => {
  test('index boots with zero CSP violations and the import map resolves', async ({ page }) => {
    await recordViolations(page)
    const response = await page.goto('/')
    expect(response?.headers()['content-security-policy']).toContain("script-src 'self' 'sha256-")
    await page.waitForFunction(() => {
      const root = document.getElementById('app-root')
      return root && root.childElementCount > 0
    }, { timeout: 5000 })
    const state = await page.evaluate(async () => ({
      dark: document.documentElement.classList.contains('dark'),
      importMap: await import('preact').then((m) => typeof m.h === 'function').catch(() => false),
      violations: window.__cspViolations.slice(),
    }))
    expect(state.violations).toEqual([])
    expect(state.importMap).toBe(true) // the hashed import map was accepted
    expect(state.dark).toBe(true) // the hashed inline theme script ran
    expect(await injectedInlineRuns(page)).toBe(false)
  })

  for (const path of ['/connect', '/static/connect.html', '/static/']) {
    test(`${path} loads with zero CSP violations and refuses injected inline script`, async ({ page }) => {
      await recordViolations(page)
      const response = await page.goto(path)
      expect(response?.status()).toBe(200)
      expect(response?.headers()['content-security-policy']).toContain("script-src 'self'")
      await page.waitForLoadState('load')
      expect(await page.evaluate(() => window.__cspViolations.slice())).toEqual([])
      expect(await injectedInlineRuns(page)).toBe(false)
    })
  }
})
