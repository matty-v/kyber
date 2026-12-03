import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { mockAgent } from '../../../../packages/pwa-views/src/mocks/fixtures'

const out = process.env.KYBER_SCREENSHOT_DIR ?? path.resolve('screenshots')

for (const width of [320, 390, 430, 1024, 1440]) test(`native Claude recovery at ${width}px`, async ({ page, context }, info) => {
  test.skip(info.project.name === 'mobile' ? width >= 1000 : width < 1000)
  await page.setViewportSize({ width, height: 900 })
  fs.mkdirSync(out, { recursive: true })
  await context.route('https://claude.ai/**', route => route.fulfill({ contentType: 'text/html', body: '<h1>Mock provider consent</h1>' }))
  await page.addInitScript(agent => {
    let phase = 'Running'
    const original = window.fetch.bind(window)
    window.fetch = async (input, init) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, location.origin)
      if (url.pathname === '/api/v1/agents/alice/force-needs-auth') {
        phase = 'NeedsAuth'
        return new Response(null, { status: 204 })
      }
      if (url.pathname === '/api/v1/agents/alice/oauth') {
        const body = JSON.parse(String(init?.body))
        if (!body.oauthCode || !body.pkceVerifier || !body.state) return new Response(null, { status: 400 })
        phase = 'Running'
        return new Response(null, { status: 204 })
      }
      if (url.pathname === '/api/v1/agents/alice') {
        return Response.json({ ...agent, authType: 'oauth', phase })
      }
      return original(input, init)
    }
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
      readText: async () => { throw new DOMException('Denied', 'NotAllowedError') },
    } })
  }, mockAgent)


    await page.goto('/agents/alice/general')
    await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible()
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page.getByRole('dialog')).toContainText('interrupts current work')
    await page.screenshot({ path: path.join(out, `${info.project.name}-login-confirm-${width}.png`), animations: 'disabled', caret: 'hide' })
    await page.getByRole('button', { name: 'Pause and continue' }).click()
    const link = page.getByRole('link', { name: /Open Claude Code login/ })
    await expect(link).toBeVisible()
    const state = new URL((await link.getAttribute('href'))!).searchParams.get('state')!
    const popupPromise = page.waitForEvent('popup')
    await link.click()
    const popup = await popupPromise
    await expect(popup.getByRole('heading')).toHaveText('Mock provider consent')
    await popup.close()
    await page.getByRole('button', { name: 'Paste code', exact: true }).click()
    await expect(page.getByRole('alert')).toContainText('keyboard’s Paste')
    await page.getByLabel('Paste authorization code').fill('example-provider-code-' + 'x'.repeat(100) + '#' + state)
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
    await page.screenshot({ path: path.join(out, `${info.project.name}-native-login-${width}.png`), fullPage: true, animations: 'disabled', caret: 'hide' })
    await page.getByRole('button', { name: 'Sign in and resume', exact: true }).click()
    await expect(page.getByRole('heading', { name: 'Re-authorization required' })).not.toBeVisible()
    await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible()
    expect(page.url()).not.toContain('/shell')
})
