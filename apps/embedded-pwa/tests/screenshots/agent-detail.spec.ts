// Screenshot capture for PWA UI PRs — runs in both desktop and mobile
// Playwright projects (see playwright.config.ts) so each tab gets a pair of
// PNGs dumped to pwa/screenshots/ for Matt's pre-merge review.
//
// Not a regression test: the point is to produce artifacts, not to assert
// visual equality. If a future PR wants visual diffing we can layer
// toHaveScreenshot on top — but keep it opt-in per spec, since pixel-diff
// across UI iterations tends to be more noise than signal.

import { expect, test } from '@playwright/test'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const AGENT = 'alice'
const __dirname = path.dirname(fileURLToPath(import.meta.url))
const OUT_DIR = path.resolve(__dirname, '..', '..', 'screenshots')

test.beforeAll(() => {
  fs.mkdirSync(OUT_DIR, { recursive: true })
})

test.beforeEach(async ({ page }) => {
  // Go to the agent detail directly; MSW handlers key on /alice. Below `sm`
  // (the mobile project) this route is the focused phone screen; the full
  // console's Overview is agents/alice/overview on every width.
  await page.goto(`/agents/${AGENT}`)
  // Wait for MSW to be booted (init.ts sets this after worker.start()).
  await page.waitForFunction(
    () => document.documentElement.getAttribute('data-mocks') === 'ready',
  )
  // And for the agent data to land so we're past the loading skeleton.
  await expect(page.getByText(AGENT, { exact: false }).first()).toBeVisible({
    timeout: 10_000,
  })
})

async function shot(page: import('@playwright/test').Page, name: string) {
  const project = test.info().project.name
  const file = path.join(OUT_DIR, `${project}-${name}.png`)
  await page.screenshot({ path: file, fullPage: true, animations: 'disabled' })
}

async function openSection(
  page: import('@playwright/test').Page,
  section: string,
) {
  await page.goto(`/agents/${AGENT}/${section}`)
  await page.waitForFunction(
    () => document.documentElement.getAttribute('data-mocks') === 'ready',
  )
  await expect(page.getByText(AGENT, { exact: false }).first()).toBeVisible()
}

test('overview tab', async ({ page }) => {
  await openSection(page, 'overview')
  await shot(page, '01-overview')
})

// Inject a scheduling-failure override into the MSW handler via the
// window.__mockAgentScheduling knob (see src/mocks/handlers.ts). Adding
// the script via addInitScript means it runs before MSW boots on the
// reloaded page, so the very first agent fetch already includes the
// scheduling field.
async function withScheduling(
  page: import('@playwright/test').Page,
  category: 'Capacity' | 'Image',
  lastError: string,
) {
  const firstObservedAt = new Date(Date.now() - 7 * 60_000).toISOString()
  await page.addInitScript(
    ({ category, lastError, firstObservedAt }) => {
      ;(window as unknown as { __mockAgentScheduling?: unknown }).__mockAgentScheduling = {
        category,
        lastError,
        firstObservedAt,
      }
    },
    { category, lastError, firstObservedAt },
  )
  await page.reload()
  await page.waitForFunction(
    () => document.documentElement.getAttribute('data-mocks') === 'ready',
  )
}

test('overview tab — SchedulingFailureBanner (Capacity)', async ({ page }) => {
  await withScheduling(
    page,
    'Capacity',
    "0/1 nodes are available: 1 Insufficient memory. preemption: 0/1 nodes are available: 1 No preemption victims found for incoming pod.",
  )
  await expect(page.getByTestId('scheduling-failure-banner')).toBeVisible()
  await shot(page, '11-overview-scheduling-capacity')
})

test('overview tab — SchedulingFailureBanner (Image)', async ({ page }) => {
  await withScheduling(
    page,
    'Image',
    'Failed to pull image "ghcr.io/matty-v/kyber-agent-claude-code:bogus-tag": rpc error: code = NotFound desc = manifest unknown',
  )
  await expect(page.getByTestId('scheduling-failure-banner')).toBeVisible()
  await shot(page, '12-overview-scheduling-image')
})

test('secrets tab', async ({ page }) => {
  await openSection(page, 'secrets')
  await shot(page, '02-secrets')
})

test('jobs tab', async ({ page }) => {
  await openSection(page, 'jobs')
  await shot(page, '03-jobs')
})

test('settings tab - general', async ({ page }) => {
  await openSection(page, 'general')
  await shot(page, '13-settings-general')
})

test('agent navigation', async ({ page }) => {
  await openSection(page, 'overview')
  const navigationButton = page.getByRole('button', { name: /Overview: Health and live resources/i })
  if (await navigationButton.isVisible()) await navigationButton.click()
  await expect(page.getByRole('navigation', { name: 'Section pages' })).toBeVisible()
  await shot(page, '15-agent-navigation')
})

test('automations tab - webhooks', async ({ page }) => {
  await openSection(page, 'webhooks')
  await shot(page, '14-automations-webhooks')
})

test('activity tab - structured history', async ({ page }) => {
  await openSection(page, 'activity')
  // The Activity tab is now just the structured history (sub-tabs removed) —
  // wait for the Recent conversation section to render before capturing.
  await page.getByText(/recent conversation/i).waitFor()
  await shot(page, '04-activity-history')
})

test('shell tab', async ({ page }) => {
  await openSection(page, 'shell')
  await page.waitForTimeout(800)
  await shot(page, '06-shell')
})

test('shell tab with help popover open', async ({ page }) => {
  await openSection(page, 'shell')
  // Popover trigger should be an aria-labeled button in the tab header.
  const helpTrigger = page.getByRole('button', { name: /help|aliases/i }).first()
  if (await helpTrigger.isVisible().catch(() => false)) {
    await helpTrigger.click()
    await page.waitForTimeout(200)
  }
  await shot(page, '07-shell-help-open')
})

test('header actions - single-row layout, More dropdown closed', async ({ page }) => {
  // Single-row header (#262): back arrow + title + status/scheduling/activity badges + ⋯
  // Restart session moved into the dropdown's Lifecycle section. The header
  // also carries the model chip.
  await openSection(page, 'overview')
  await expect(page.getByTestId('model-chip')).toBeVisible()
  await shot(page, '08-header-actions')
})

test('header actions - More dropdown open shows Restart session at top', async ({ page }) => {
  await openSection(page, 'overview')
  await page.getByRole('button', { name: /more actions/i }).click()
  await page.waitForTimeout(200)
  await shot(page, '09-header-more-open')
})

test('restart session confirmation dialog', async ({ page }) => {
  await openSection(page, 'overview')
  await page.getByRole('button', { name: /more actions/i }).click()
  await page.waitForTimeout(200)
  await page.getByRole('menuitem', { name: /restart session/i }).click()
  await page.waitForTimeout(200)
  await shot(page, '10-restart-session-confirm')
})

test('model sheet from the header chip', async ({ page }) => {
  await openSection(page, 'overview')
  await page.getByTestId('model-chip').click()
  await expect(page.getByRole('dialog', { name: `Model for ${AGENT}` })).toBeVisible()
  await page.waitForTimeout(200)
  await shot(page, '16-model-sheet')
})

// The focused phone screen (agents/:name below `sm`): the status card (who,
// model, status, goal; it opens the agent details), the live terminal at a
// fixed height, one Actions button.
// Pinned to 390x844 in both projects so the pair of PNGs is the same screen;
// phone-or-not is decided once per mount, hence the reload after resizing.
test.describe('focused phone screen (390x844)', () => {
  test.use({ viewport: { width: 390, height: 844 } })

  async function openFocused(page: import('@playwright/test').Page, query = '') {
    await page.goto(`/agents/${AGENT}${query}`)
    await page.waitForFunction(
      () => document.documentElement.getAttribute('data-mocks') === 'ready',
    )
    await expect(page.getByTestId('agent-focus')).toBeVisible({ timeout: 10_000 })
  }

  test('focused screen', async ({ page }) => {
    await openFocused(page)
    await expect(page.getByTestId('agent-status-card')).toBeVisible()
    await expect(page.getByTestId('model-chip')).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Actions', exact: true })).toBeVisible()
    // Nothing is wider than the phone.
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await expect(page.getByRole('navigation', { name: 'Section pages' })).toHaveCount(0)
    await page.waitForTimeout(800) // let the terminal attach and paint
    await shot(page, '17-focus')
  })

  test('focused screen - Actions sheet', async ({ page }) => {
    await openFocused(page)
    await page.getByRole('button', { name: 'Actions', exact: true }).click()
    await expect(page.getByRole('dialog', { name: `Actions for ${AGENT}` })).toBeVisible()
    await page.waitForTimeout(500) // the sheet slides up
    await shot(page, '18-focus-actions-sheet')
  })

  test('focused screen - agent details, model picker in place and confirm step', async ({ page }) => {
    await openFocused(page)
    await page.getByTestId('agent-status-card').click()
    const sheet = page.getByRole('dialog', { name: `Details for ${AGENT}` })
    await expect(sheet).toBeVisible()
    await page.waitForTimeout(500) // the sheet slides up
    await shot(page, '19-focus-details-sheet')
    await sheet.getByRole('button', { name: /^Model/ }).click()
    await expect(sheet.getByRole('list', { name: 'Models' })).toBeVisible()
    await page.waitForTimeout(250)
    await shot(page, '19b-focus-details-model')
    // The first model that is not the running one, if the mock catalog has one.
    const other = sheet.getByRole('list', { name: 'Models' }).getByRole('button', { disabled: false }).first()
    if (await other.isVisible().catch(() => false)) {
      await other.click()
      await expect(sheet.getByRole('button', { name: 'Switch' })).toBeVisible()
      await shot(page, '20-focus-model-confirm')
    }
  })

  test('focused screen - opened from Telegram has no app bars', async ({ page }) => {
    await openFocused(page, '?from=telegram')
    await expect(page.getByRole('banner')).toHaveCount(0)
    await expect(page.getByRole('link', { name: /dashboard/i })).toHaveCount(0)
    await expect(page.getByRole('button', { name: 'Back to agents' })).toHaveCount(0)
    await page.waitForTimeout(800)
    await shot(page, '21-focus-from-telegram')
    // The tab stays chromeless after the parameter is gone; clear it so later
    // tests in this worker start from an ordinary tab.
    await page.evaluate(() => sessionStorage.clear())
  })
})
