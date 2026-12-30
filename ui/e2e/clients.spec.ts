import { expect, test, type Page } from '@playwright/test'

// Clients checks read the BUILT demo bundle, like devices.spec.ts: 122 online
// clients, among them the named ones these checks pick out (Design laptop on a
// managed access point with a signal reading, Studio printer that no managed
// access point reports, so its signal is unknown, not weak).
test.use({ baseURL: 'http://127.0.0.1:4174' })

const pageErrors = new WeakMap<Page, string[]>()
test.beforeEach(async ({ page }) => {
  const errors: string[] = []
  pageErrors.set(page, errors)
  page.on('pageerror', (error) => errors.push(error.message))
})
test.afterEach(async ({ page }) => {
  expect(pageErrors.get(page)).toEqual([])
})

const laptop = '02:00:5e:10:00:20' // Design laptop: wireless, on a managed access point
const onlineClients = 122
const row = (page: Page, name: string) => page.locator('tr[data-row]', { hasText: name })

async function openClients(page: Page, width: number, height: number, path = '/clients') {
  await page.setViewportSize({ width, height })
  await page.goto(path)
  await expect(page.locator('tr[data-row]')).toHaveCount(onlineClients)
}

async function chooseDensity(page: Page, label: 'Comfortable' | 'Compact') {
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  await page.getByRole('dialog', { name: 'Account' }).getByRole('radio', { name: label }).check()
  await page.keyboard.press('Escape')
}

const rowHeights = (page: Page) => page.locator('tr[data-row]').evaluateAll((rows) => rows.map((tr) => tr.getBoundingClientRect().height))

test('1440 px: 36 px rows (32 px compact, kept after reload), whole MAC and IP, and unknown signal for a client no managed AP reports', async ({ page }) => {
  await openClients(page, 1440, 900)
  for (const h of await rowHeights(page)) expect(h).toBe(36)

  // Address cells never truncate.
  for (const cell of await page.locator('tr[data-row] td').filter({ hasText: /^(02:00:5e|192\.0\.2\.)/ }).all()) {
    expect(await cell.evaluate((td) => td.scrollWidth - td.clientWidth)).toBeLessThanOrEqual(0)
  }
  await expect(row(page, 'Desk workstation')).toContainText('02:00:5e:10:00:21')
  // A reading is a figure; no reading is the unknown mark, never a weak figure or empty bars.
  await expect(row(page, 'Design laptop')).toContainText(/−45\sdBm/)
  const printerSignal = row(page, 'Studio printer').locator('td').nth(await page.getByRole('columnheader').filter({ hasText: /^Signal/ }).evaluate((th) => (th as HTMLTableCellElement).cellIndex))
  await expect(printerSignal).toHaveText('—')
  await expect(page.getByRole('columnheader').filter({ hasText: /^First seen/ })).toHaveCount(1)

  await chooseDensity(page, 'Compact')
  await expect(page.locator('html')).toHaveAttribute('data-density', 'compact')
  for (const h of await rowHeights(page)) expect(h).toBe(32)
  await page.reload()
  await expect(page.locator('tr[data-row]')).toHaveCount(onlineClients)
  for (const h of await rowHeights(page)) expect(h).toBe(32)
})

for (const [width, height] of [[1440, 900], [1024, 768], [390, 844]] as const) {
  test(`${width} px: a link to a client's Insights opens the panel on first load with focus in it, and closing leaves the list clickable`, async ({ page }) => {
    await openClients(page, width, height, `/clients?open=${laptop}&tab=insights`)
    const panel = page.locator('.property-panel')
    await expect(panel.getByRole('heading', { name: 'Design laptop' })).toBeVisible()
    await expect(panel.getByRole('tab', { name: 'Insights' })).toHaveAttribute('aria-selected', 'true')
    expect(await panel.evaluate((node) => node.contains(document.activeElement))).toBe(true)
    await expect(panel.getByRole('slider', { name: 'Investigation time' })).toBeVisible()
    const signal = panel.getByRole('region', { name: 'Signal metric' })
    await signal.scrollIntoViewIfNeeded()
    await expect(signal).toBeVisible()
    // The workspace fits the panel: nothing drawn inside it scrolls sideways (visually hidden text is 1 px and clipped).
    expect(await panel.evaluate((node) => Math.max(...[node, ...node.querySelectorAll<HTMLElement>('*')]
      .filter((el) => el.clientWidth > 1 && getComputedStyle(el).overflowX !== 'visible').map((el) => el.scrollWidth - el.clientWidth)))).toBeLessThanOrEqual(1)

    if (width >= 720) {
      // The same tab, full width.
      const before = (await panel.boundingBox())!.width
      await panel.getByRole('button', { name: 'Full width' }).click()
      await expect(panel.getByRole('button', { name: 'Full width' })).toHaveAttribute('aria-pressed', 'true')
      expect(new URL(page.url()).searchParams.get('wide')).toBe('1')
      expect((await panel.boundingBox())!.width).toBeGreaterThan(before + 200)
      await expect(panel.getByRole('slider', { name: 'Investigation time' })).toBeVisible()
    }

    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
    expect(new URL(page.url()).search).toBe('')
    await row(page, 'Guest tablet').click()
    await expect(page.locator('.property-panel').getByRole('heading', { name: 'Guest tablet' })).toBeVisible()
    await expect(page.locator('.property-panel').getByRole('tab', { name: 'Overview' })).toHaveAttribute('aria-selected', 'true')
  })
}

test('1440 px: Escape closes the docked panel of an offline client that has no row on the online list', async ({ page }) => {
  await openClients(page, 1440, 900, '/clients?open=02:00:5e:10:00:27')
  const panel = page.locator('.property-panel')
  await expect(panel).toBeVisible()
  await panel.getByRole('button', { name: 'Close' }).first().focus()
  await page.keyboard.press('Escape')
  // Before: focus jumped to the first online client's row and the panel stayed open.
  await expect(panel).toHaveCount(0)
  expect(new URL(page.url()).search).toBe('')
  await expect(page.locator('tr[data-row][tabindex="0"]')).toBeFocused()
})

for (const density of ['Comfortable', 'Compact'] as const) {
  test(`390 x 844, ${density.toLowerCase()}: list rows leave room for at least ten clients on the first screen`, async ({ page }) => {
    await openClients(page, 390, 844)
    if (density === 'Compact') await chooseDensity(page, density)
    const rows = await page.locator('tr[data-row]').evaluateAll((all) => all.map((tr) => tr.getBoundingClientRect()).map((r) => ({ top: r.top, height: r.height })))
    const pitch = rows[1].top - rows[0].top
    expect(Math.floor((844 - rows[0].top) / pitch), JSON.stringify(rows)).toBeGreaterThanOrEqual(10)
    // Line two holds the address and the signal; the unknown signal reads as unknown there too.
    await expect(row(page, 'Design laptop')).toContainText('192.0.2.40')
    await expect(row(page, 'Studio printer')).toContainText('—')
  })
}

for (const theme of ['dark', 'light'] as const) {
  test(`320 px ${theme}: the list and an open panel do not scroll sideways`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: theme })
    await openClients(page, 320, 640)
    const overflow = () => page.evaluate(() => {
      const root = document.documentElement
      const main = document.querySelector<HTMLElement>('#main-content')!
      return Math.max(root.scrollWidth - root.clientWidth, main.scrollWidth - main.clientWidth)
    })
    expect(await overflow()).toBeLessThanOrEqual(0)
    await row(page, 'Design laptop').click()
    const panel = page.locator('.property-panel')
    for (const tab of ['Overview', 'Insights', 'Manage']) {
      await panel.getByRole('tab', { name: tab }).click()
      expect(await panel.evaluate((node) => node.scrollWidth - node.clientWidth), tab).toBeLessThanOrEqual(0)
      expect(await overflow(), tab).toBeLessThanOrEqual(0)
    }
  })
}
