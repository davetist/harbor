import { expect, test, type Page } from '@playwright/test'
import AxeBuilder from '@axe-core/playwright'

async function setup(page: Page, running = false, tools = true) {
  const GiB = 2 ** 30
  const database = { bytes: 42 * GiB, mapBytes: 48 * GiB, unused: 36 * GiB, checked: new Date().toISOString(), stale: running ? 3 : 0, readersChecked: running, rapid: true, bloated: true, nearLimit: true }
  const missed = [{ kind: 'roll', count: 3, reason: 'Snapshot exceeds the measured maintenance limit.' }]
  const ship = { id: 'demo', name: '~sampel-palnet', nickname: '', runtimeVersion: 'Vere 4.6', loomExponent: 31, state: running ? 'running' : 'stopped', desiredRunning: running, pierBytes: 44 * GiB, health: { database, tools, missed } }
  const actions: unknown[] = []
  await page.route('**/api/v1/host', route => route.fulfill({ json: { hostname: 'example', platform: 'linux/arm64', timezone: 'UTC' } }))
  await page.route('**/api/v1/updates', route => route.fulfill({ json: {} }))
  await page.route('**/api/v1/events', route => route.fulfill({ contentType: 'text/event-stream', body: 'event: resync\ndata: {}\n\n' }))
  await page.route('**/api/v1/ships', route => route.fulfill({ json: [ship] }))
  await page.route('**/api/v1/ships/demo/schedules', route => route.fulfill({ json: [] }))
  await page.route('**/api/v1/ships/demo/backups', route => route.fulfill({ json: [] }))
  await page.route('**/api/v1/ships/demo/compact', route => {
    actions.push(route.request().postDataJSON())
    return route.fulfill({ status: 202, json: { jobId: 'offline' } })
  })
  await page.route('**/api/v1/jobs/offline', route => {
    Object.assign(database, { bytes: 6 * GiB, unused: 0, rapid: false, bloated: false, nearLimit: false })
    return route.fulfill({ json: { phase: 'completed', result: 'Recovery export verified. Ship remains stopped.' } })
  })
  await page.goto('/#ships')
  await expect(page.getByText('Check maintenance')).toBeVisible()
  await page.getByRole('button', { name: 'Manage ~sampel-palnet' }).click()
  await expect(page.getByText('Roll skipped 3 times.')).toBeVisible()
  if (running) await expect(page.getByText('3 stale readers detected.')).toBeVisible()
  await page.getByRole('button', { name: 'Review maintenance →' }).click()
  await expect(page.getByText(/About 36.0 GiB/)).toBeVisible()
  return actions
}

for (const width of [390, 1280]) {
  test(`recovery export and compaction confirmation at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    const actions = await setup(page)
    const compact = page.getByRole('button', { name: 'Compact database…' })
    await expect(compact).toBeEnabled()
    await expect(page.getByRole('meter')).toHaveAttribute('value', String(42 * 2 ** 30))
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    const results = await new AxeBuilder({ page }).include('.database-health').analyze()
    expect(results.violations).toEqual([])
    await compact.click()
    const dialog = page.getByRole('dialog')
    await expect(dialog).toContainText('All events are retained')
    await expect(dialog.getByText('Cancel')).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(dialog).toHaveCount(0)
    expect(actions).toEqual([])
    await compact.click()
    await dialog.getByRole('button', { name: 'Compact database', exact: true }).click()
    await expect(page.getByText('Recovery export verified. Ship remains stopped.')).toBeVisible()
    expect(actions).toEqual([{ confirm: true }])
    await expect(compact).toBeDisabled()
    await expect(page.getByText('Roll skipped 3 times.')).toBeVisible()
  })
}
test('no compaction action while running', async ({page}) => {
  const actions = await setup(page, true)
  await expect(page.getByRole('button', { name: 'Compact database…' })).toBeDisabled()
  expect(actions).toEqual([])
})
test('unavailable tools leave monitoring active', async ({page}) => {
  await setup(page, false, false)
  await expect(page.getByText(/Install the LMDB tools/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Compact database…' })).toBeDisabled()
})
