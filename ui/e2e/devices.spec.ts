import { expect, test, type Page } from '@playwright/test'

// Devices list checks read the BUILT demo bundle (its CSS is the shipped CSS and
// its twelve devices are self-contained): a gateway, three switches (one offline)
// and eight access points (one paused, one monitor-only). The second web server
// in playwright.config.ts serves it.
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

async function openDevices(page: Page, width: number, height: number, theme: 'dark' | 'light') {
  await page.setViewportSize({ width, height })
  await page.emulateMedia({ colorScheme: theme })
  await page.goto('/devices')
  await expect(page.getByRole('table', { name: 'Managed devices' })).toBeVisible()
  await expect(page.locator('tr[data-row]')).toHaveCount(12)
}

const row = (page: Page, name: string) => page.locator('tr[data-row]', { hasText: name })

for (const theme of ['dark', 'light'] as const) {
  for (const [width, height] of [[1440, 900], [1080, 800], [390, 844], [320, 640]] as const) {
    test(`${theme} ${width}px: the page does not scroll sideways and the heading does not wrap`, async ({ page }) => {
      await openDevices(page, width, height, theme)
      await page.waitForLoadState('networkidle')
      const overflow = await page.evaluate(() => {
        const root = document.documentElement
        const main = document.querySelector<HTMLElement>('#main-content')!
        return { document: root.scrollWidth - root.clientWidth, main: main.scrollWidth - main.clientWidth }
      })
      expect(overflow.document).toBeLessThanOrEqual(0)
      expect(overflow.main).toBeLessThanOrEqual(0)
      const title = page.locator('.app-topbar :is(h1, .app-title-text)')
      const fit = await title.evaluate((node) => ({ width: node.scrollWidth - node.clientWidth, height: node.scrollHeight - node.clientHeight }))
      expect(fit.width).toBeLessThanOrEqual(0)
      expect(fit.height).toBeLessThanOrEqual(0)
    })
  }
}

test('1440 px: table rows are 36 px, and a gateway and an access point each draw a trend with its own text alternative', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  for (const box of await page.locator('tr[data-row]').evaluateAll((rows) => rows.map((tr) => tr.getBoundingClientRect().height))) {
    expect(box).toBe(36)
  }
  await expect(row(page, 'Studio gateway').getByRole('img', { name: /^Download rate on the WAN of Studio gateway, last 24 hours/ })).toHaveCount(1)
  await expect(row(page, 'Workspace access point').getByRole('img', { name: /^Average clients on Workspace access point, last 24 hours/ })).toHaveCount(1)
  // A switch has no suitable series: its cell holds no drawing and no zero.
  await expect(row(page, 'Lab switch').getByRole('img')).toHaveCount(0)
})

test('1440 px: an unknown vital prints "—" and its reason, never a zero; an offline device shows the age of its poll', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  const ap2 = row(page, 'Workspace access point')
  const memory = ap2.getByRole('button', { name: 'Unknown: the device did not report its memory total' })
  await expect(memory).toHaveCount(1)
  await expect(memory).toHaveText('—')
  const ap3 = row(page, 'Lounge access point')
  const clients = ap3.getByRole('button', { name: 'Unknown: the poll could not count associated stations' })
  await expect(clients).toHaveCount(1)
  await expect(clients).toHaveText('—')
  await expect(row(page, 'Lab switch').getByText(/^polled 3 h ago$/)).toHaveCount(1)
  await expect(row(page, 'Studio gateway').getByText(/^\d+ d/)).toHaveCount(1)
})

test('390 px: list rows are 56 px and a row opens its panel from the keyboard', async ({ page }) => {
  await openDevices(page, 390, 844, 'dark')
  for (const height of await page.locator('tr[data-row]').evaluateAll((rows) => rows.map((tr) => tr.getBoundingClientRect().height))) {
    expect(height).toBe(56)
  }
  const first = page.locator('tr[data-row]').first()
  await first.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('dialog', { name: 'Studio gateway' })).toBeVisible()
})

for (const [width, height] of [[1440, 900], [390, 844]] as const) {
  test(`${width} px: the table sits on the page with its text on the page's left edge, and has nothing drawn around it`, async ({ page }) => {
    await openDevices(page, width, height, 'dark')
    const edges = await page.evaluate(() => {
      const grid = document.querySelector<HTMLElement>('.dg')!
      const pageBox = document.querySelector<HTMLElement>('.inventory-page')!
      const left = (el: Element) => Math.round(el.getBoundingClientRect().left * 10) / 10
      // Whatever wraps the table, however it is built, must draw no edge and no shadow of its own.
      const enclosures: string[] = []
      for (let el: HTMLElement | null = grid; el && el !== pageBox; el = el.parentElement) {
        const style = getComputedStyle(el)
        const drawn = ['Top', 'Right', 'Bottom', 'Left'].some((side) => parseFloat(style.getPropertyValue(`border-${side.toLowerCase()}-width`)) > 0)
        if (drawn || style.boxShadow !== 'none') enclosures.push(`${el.tagName.toLowerCase()}.${el.className}`)
      }
      return {
        enclosures,
        page: left(pageBox) + parseFloat(getComputedStyle(pageBox).paddingLeft),
        toolbar: left(grid.querySelector('.dg-toolbar')!.firstElementChild!),
      }
    })
    expect(edges.enclosures).toEqual([])
    expect(edges.toolbar).toBe(edges.page)
  })
}

// Between the phone list and a wide window the table is wider than its column. It scrolls inside itself; the page
// never scrolls sideways, and its last column is still reachable inside the table.
for (const width of [720, 900]) {
  for (const rail of ['collapsed', 'expanded'] as const) {
    test(`${width} px, rail ${rail}: a table wider than its column scrolls inside itself and never widens the page`, async ({ page }) => {
      await openDevices(page, width, 800, 'dark')
      if (rail === 'expanded') {
        await page.getByRole('button', { name: 'Expand navigation' }).click()
        await expect(page.getByRole('button', { name: 'Collapse navigation' })).toBeVisible()
      }
      expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBe(0)
      const reach = await page.evaluate(() => {
        const scroller = document.querySelector<HTMLElement>('.dg-scroll')!
        scroller.scrollLeft = scroller.scrollWidth
        const headers = scroller.querySelectorAll('thead th')
        const last = headers[headers.length - 1].getBoundingClientRect()
        const box = scroller.getBoundingClientRect()
        return { lastRight: Math.round(last.right), boxRight: Math.round(box.right), inside: last.right <= box.right + 1 && last.left >= box.left - 1 }
      })
      expect(reach.inside, JSON.stringify(reach)).toBe(true)
      expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBe(0)
    })
  }
}

test('1440 px: a device that is not online says so in a word after its name, and the word is in its accessible name', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  await expect(page.getByRole('columnheader', { name: 'Status' })).toHaveCount(0)
  const word = row(page, 'Lab switch').locator('.device-face-state')
  await expect(word).toHaveText('offline')
  const [name, state] = await Promise.all([
    row(page, 'Lab switch').locator('.device-face-name').boundingBox(),
    word.boundingBox(),
  ])
  expect(state!.x).toBeGreaterThanOrEqual(name!.x + name!.width - 0.5)
  // The age of the poll is read out with the figure, not only shown as a tooltip.
  await expect(row(page, 'Lab switch').getByRole('cell', { name: /last polled 3 h ago/ }).first()).toBeVisible()
  // Online: the word exists for assistive technology and takes no room.
  const online = await row(page, 'Studio gateway').locator('.device-face-state').boundingBox()
  expect(online!.width).toBeLessThanOrEqual(1)
})

/**
 * Every piece of visible text in a row, with where it is drawn (text nodes, so the markup
 * and the cell grouping around them do not matter). Rows are 56 px in list mode: the first
 * line is the upper half of the row, the second line the lower half.
 */
function drawnText(page: Page, name: string) {
  return page.locator('tr[data-row]', { hasText: name }).evaluate((tr) => {
    const box = tr.getBoundingClientRect()
    const found: { text: string; left: number; right: number; line: 1 | 2 }[] = []
    const walker = document.createTreeWalker(tr, NodeFilter.SHOW_TEXT)
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const text = (node.textContent ?? '').trim()
      const parent = node.parentElement
      if (!text || !parent?.checkVisibility({ visibilityProperty: true })) continue
      const range = document.createRange()
      range.selectNodeContents(node)
      const rect = range.getBoundingClientRect()
      if (rect.width <= 1 || rect.height <= 1) continue
      found.push({ text, left: rect.left, right: rect.right, line: rect.top + rect.height / 2 < box.top + box.height / 2 ? 1 : 2 })
    }
    return found
  })
}

// Accessible output, not markup: what a screen reader gets for a row, how many times the state is spoken for it,
// and (in list rows) where the name, the state and the facts are drawn.
for (const [width, height] of [[1440, 900], [390, 844]] as const) {
  test(`${width} px: the row reads the device and its state, and each row announces its state exactly once`, async ({ page }) => {
    await openDevices(page, width, height, 'dark')
    if (width >= 720) {
      // Table: the state follows the name inside the one name cell.
      const cells = (name: string) => row(page, name).getByRole('cell')
      await expect(cells('Studio gateway').first()).toHaveAccessibleName('Studio gateway online')
      await expect(cells('Lab switch').first()).toHaveAccessibleName('Lab switch offline')
    } else {
      // List rows: line one holds the name with the state word at its right; line two holds the facts (the client
      // count or an unknown count, then CPU use, or its state word beside the load average, then a measured
      // temperature, then the functions; while the device is not online, the age of the poll and the functions).
      // Read as drawn, left to right, whichever cells or elements carry the words. The demo temperature moves with
      // the clock, so only its form is fixed; a device without a figure shows no temperature in the row.
      const expected: Record<string, { one: string; two: string | RegExp }> = {
        'Studio gateway': { one: 'Studio gateway online', two: /^0 clients · CPU 23% · -?\d+\s°C · Gateway · Switch$/ },
        'Workspace access point': { one: 'Workspace access point online', two: '23 clients · CPU next poll · load 0.18 · Access point' },
        'Lounge access point': { one: 'Lounge access point online', two: '— clients · CPU unavailable · load 0.09 · Access point' },
        'Lab switch': { one: 'Lab switch offline', two: 'polled 3 h ago · Switch' },
      }
      for (const [name, lines] of Object.entries(expected)) {
        const drawn = await drawnText(page, name)
        const read = (line: 1 | 2) => drawn.filter((item) => item.line === line).sort((a, b) => a.left - b.left)
        for (const line of [1, 2] as const) {
          const items = read(line)
          items.slice(1).forEach((item, i) => expect(item.left, `${name} line ${line}: ${JSON.stringify(drawn)}`).toBeGreaterThanOrEqual(items[i].right - 0.5))
        }
        expect(read(1).map((item) => item.text).join(' '), JSON.stringify(drawn)).toBe(lines.one)
        const two = read(2).map((item) => item.text).join(' ')
        if (typeof lines.two === 'string') expect(two, JSON.stringify(drawn)).toBe(lines.two)
        else expect(two, JSON.stringify(drawn)).toMatch(lines.two)
      }
    }
    // What assistive technology gets: each cell's computed accessible name (first line of its
    // ARIA snapshot; the lines below are the same text again as children). The device is named,
    // and the state word is spoken once across the row's cells, whatever element carries it.
    for (const name of ['Studio gateway', 'Workspace access point', 'Lounge access point', 'Lab switch']) {
      const names: string[] = []
      for (const cell of await row(page, name).getByRole('cell').all()) {
        names.push((await cell.ariaSnapshot()).split('\n')[0])
      }
      expect(names.join('\n'), `${name}: ${names.join(' | ')}`).toContain(name)
      const spoken = names.join('\n').match(/\b(online|offline|pending)\b/g) ?? []
      expect(spoken, `${name}: ${names.join(' | ')}`).toHaveLength(1)
    }
  })
}

test('1440 px: searching "ap" finds every access point and not the gateway or the switches', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  await page.getByRole('searchbox', { name: 'Search devices' }).fill('ap')
  await expect(page.locator('tr[data-row] .device-face-name')).toHaveText(['Workspace access point', 'Lounge access point', 'Library access point',
    'Garden mesh point', 'Workshop mesh point', 'Gallery access point', 'Upstairs access point', 'Reception access point'])
})

/** What a CSS colour value resolves to on this page, in the form getComputedStyle reports. */
function resolveColour(page: Page, value: string) {
  return page.evaluate((value) => {
    const probe = document.createElement('span')
    probe.style.color = value
    document.body.append(probe)
    const colour = getComputedStyle(probe).color
    probe.remove()
    return colour
  }, value)
}

for (const theme of ['dark', 'light'] as const) {
  test(`1440 px ${theme}: an offline device's last-poll figures are drawn muted, an online device's are not`, async ({ page }) => {
    await openDevices(page, 1440, 900, theme)
    const muted = await resolveColour(page, 'var(--text-muted)')
    const colour = (name: string, text: string) => row(page, name).getByText(text).evaluate((node) => getComputedStyle(node).color)
    expect(await colour('Lab switch', '4%')).toBe(muted)
    expect(await colour('Studio gateway', '23%')).not.toBe(muted)
  })
}

type Raster = { width: number; height: number; data: number[] }

/** A screenshot's pixels (RGBA, row by row), decoded by the page. */
function rasterOf(page: Page, png: Buffer): Promise<Raster> {
  return page.evaluate(async (data) => {
    const image = new Image()
    image.src = `data:image/png;base64,${data}`
    await image.decode()
    const canvas = document.createElement('canvas')
    canvas.width = image.width
    canvas.height = image.height
    const context = canvas.getContext('2d')!
    context.drawImage(image, 0, 0)
    return { width: image.width, height: image.height, data: [...context.getImageData(0, 0, image.width, image.height).data] }
  }, png.toString('base64'))
}

/** Where two same-size rasters differ by more than a modest amount in some colour channel. */
function differing(a: Raster, b: Raster): { x: number; y: number }[] {
  expect([b.width, b.height]).toEqual([a.width, a.height])
  const out: { x: number; y: number }[] = []
  for (let at = 0; at < a.data.length; at += 4) {
    if ([0, 1, 2].some((c) => Math.abs(a.data[at + c] - b.data[at + c]) > 24)) out.push({ x: (at / 4) % a.width, y: Math.floor(at / 4 / a.width) })
  }
  return out
}

/** The mean row of the pixels inside a box that differ from the raster's own background (its top-left pixel). */
function inkRow(r: Raster, box: { left: number; right: number; top: number; bottom: number }): number {
  let sum = 0
  let count = 0
  for (let y = box.top; y <= box.bottom; y++) {
    for (let x = box.left; x <= box.right; x++) {
      const at = (y * r.width + x) * 4
      if ([0, 1, 2].some((c) => Math.abs(r.data[at + c] - r.data[c]) > 24)) { sum += y; count++ }
    }
  }
  expect(count).toBeGreaterThan(0)
  return sum / count
}

test('1440 px: the sorted column, and only it, shows which way it is sorted', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  const load = page.getByRole('columnheader', { name: 'CPU' })
  const memory = page.getByRole('columnheader', { name: 'Memory' })
  // Pixels as a person sees them, with no hover, focus ring or transition in the way, once fonts and layout have settled.
  const look = async () => {
    await page.mouse.move(1, 899)
    await page.evaluate(async () => {
      await document.fonts.ready
      ;(document.activeElement as HTMLElement | null)?.blur()
    })
    const shoot = async () => Promise.all([load.screenshot({ animations: 'disabled' }), memory.screenshot({ animations: 'disabled' })])
    let previous = await shoot()
    for (let attempt = 0; attempt < 20; attempt++) {
      await page.waitForTimeout(50)
      const next = await shoot()
      if (next[0].equals(previous[0]) && next[1].equals(previous[1])) break
      previous = next
    }
    return Promise.all(previous.map((png) => rasterOf(page, png)))
  }
  const [unsorted, memoryBefore] = await look()
  await load.getByRole('button').click()
  await expect(load).toHaveAttribute('aria-sort', 'ascending')
  const [ascending, memoryAscending] = await look()
  await load.getByRole('button').click()
  await expect(load).toHaveAttribute('aria-sort', 'descending')
  const [descending] = await look()
  await load.getByRole('button').click()
  await expect(load).toHaveAttribute('aria-sort', 'none')
  const [again] = await look()

  // Sorting draws something in the header, and only a little: an indicator, not a new label or background.
  expect(differing(ascending, unsorted).length).toBeGreaterThan(8)
  expect(differing(descending, unsorted).length).toBeGreaterThan(8)
  // The two directions are drawn differently, and the difference is confined to a small region (the arrow).
  const directions = differing(ascending, descending)
  expect(directions.length).toBeGreaterThan(6)
  const region = {
    left: Math.min(...directions.map((p) => p.x)), right: Math.max(...directions.map((p) => p.x)),
    top: Math.min(...directions.map((p) => p.y)), bottom: Math.max(...directions.map((p) => p.y)),
  }
  expect(region.right - region.left).toBeLessThanOrEqual(24)
  expect(region.bottom - region.top).toBeLessThanOrEqual(24)
  // Ascending is an upward mark (its ink sits higher), descending a downward one.
  expect(inkRow(descending, region) - inkRow(ascending, region)).toBeGreaterThan(1)
  // Back to unsorted, the header looks as it did; no other column's header changed.
  expect(differing(again, unsorted).length).toBeLessThanOrEqual(2)
  expect(differing(memoryAscending, memoryBefore)).toEqual([])
})

// ---- the device panel (design direction 4.3) ----

const panelHeading = (page: Page) => page.locator('.property-panel h2')

test('1440 px: the panel docks beside a list that stays usable; the arrow keys move it, Escape steps back to the row and then closes it', async ({ page }) => {
  await openDevices(page, 1440, 900, 'dark')
  await row(page, 'Studio gateway').focus()
  await page.keyboard.press('Enter')
  const panel = page.getByRole('complementary', { name: 'Details: Studio gateway' })
  await expect(panel).toBeVisible()
  await expect(panelHeading(page)).toBeFocused()
  await expect(page).toHaveURL(/\/devices\?open=1$/)
  // The content narrows instead of being covered, and the priority-2 columns make the room.
  const [panelBox, mainBox] = [await panel.boundingBox(), await page.locator('#main-content').boundingBox()]
  expect(panelBox!.width).toBe(440)
  expect(mainBox!.x + mainBox!.width).toBeLessThanOrEqual(panelBox!.x)
  await expect(page.getByRole('columnheader', { name: 'CPU' })).toHaveCount(0)
  await expect(page.getByRole('columnheader', { name: 'Memory' })).toHaveCount(1)

  await page.keyboard.press('Escape')
  await expect(row(page, 'Studio gateway')).toBeFocused()
  await expect(panel).toBeVisible()
  await page.keyboard.press('ArrowDown')
  await expect(page.getByRole('complementary', { name: 'Details: Workspace access point' })).toBeVisible()
  await expect(row(page, 'Workspace access point')).toBeFocused()
  await expect(page).toHaveURL(/\/devices\?open=2$/)
  await page.keyboard.press('Escape')
  await expect(page.locator('.property-panel')).toHaveCount(0)
  await expect(page).toHaveURL(/\/devices$/)
  await expect(page.getByRole('columnheader', { name: 'CPU' })).toHaveCount(1)
})

test('1440 px: Escape closes the docked panel of a device the list does not hold, and focus goes to the table', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/devices?open=999')
  await expect(page.locator('tr[data-row]')).toHaveCount(12)
  const panel = page.locator('.property-panel')
  await expect(panel).toBeVisible()
  await panel.getByRole('button', { name: 'Close' }).first().focus()
  await page.keyboard.press('Escape')
  // Before: focus jumped to the first row and the panel stayed open.
  await expect(panel).toHaveCount(0)
  await expect(page).toHaveURL(/\/devices$/)
  await expect(page.locator('tr[data-row][tabindex="0"]')).toBeFocused()
})

test('1440 px: a linked panel opens on its tab, and previous and next keep the tab and stop at the ends', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/devices?open=11&tab=insights')
  await expect(panelHeading(page)).toHaveText('Annex switch')
  await expect(page.getByRole('tab', { name: 'Insights' })).toHaveAttribute('aria-selected', 'true')
  await page.getByRole('button', { name: 'Next device' }).click()
  await expect(panelHeading(page)).toHaveText('Reception access point')
  await expect(page).toHaveURL(/\/devices\?open=12&tab=insights$/)
  await expect(page.getByRole('button', { name: 'Next device' })).toHaveAttribute('aria-disabled', 'true')
  await page.getByRole('button', { name: 'Previous device' }).click()
  await expect(panelHeading(page)).toHaveText('Annex switch')
})

test('1024 px: the panel is a modal overlay; closing it keeps the filter and the scroll and puts focus back on the row', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 260 })
  await page.goto('/devices?status=online')
  await expect(page.locator('tr[data-row]')).toHaveCount(10)
  const main = page.locator('#main-content')
  await main.evaluate((node) => { node.scrollTop = 40 })
  expect(await main.evaluate((node) => node.scrollTop)).toBeGreaterThan(0)

  await row(page, 'Lounge access point').getByText('Lounge access point').click()
  const dialog = page.getByRole('dialog', { name: 'Lounge access point' })
  await expect(dialog).toBeVisible()
  await expect(main).toHaveJSProperty('inert', true)
  // Measured with the panel open: the click itself may scroll the row into view.
  const scrolled = await main.evaluate((node) => node.scrollTop)
  expect(scrolled).toBeGreaterThan(0)
  // Tab stays inside the panel.
  for (let i = 0; i < 8; i++) {
    await page.keyboard.press('Tab')
    expect(await page.evaluate(() => Boolean(document.activeElement?.closest('.property-panel')))).toBe(true)
  }
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect(row(page, 'Lounge access point')).toBeFocused()
  await expect(page).toHaveURL(/\/devices\?status=online$/)
  await expect(page.locator('tr[data-row]')).toHaveCount(10)
  expect(await main.evaluate((node) => node.scrollTop)).toBe(scrolled)
})

test('1024 px: a panel opened from a link on first load takes focus and keeps Tab inside it', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 768 })
  await page.goto('/devices?open=3&tab=manage')
  await expect(page.getByRole('dialog', { name: 'Lounge access point' })).toBeVisible()
  await expect(panelHeading(page)).toBeFocused()
  const inPanel = () => page.evaluate(() => Boolean(document.activeElement?.closest('.property-panel')))
  const seen = new Set<string>()
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press('Tab')
    expect(await inPanel()).toBe(true)
    seen.add(await page.evaluate(() => document.activeElement?.outerHTML.slice(0, 80) ?? ''))
  }
  // Tab moves between controls rather than sitting on one.
  expect(seen.size).toBeGreaterThan(3)
})
