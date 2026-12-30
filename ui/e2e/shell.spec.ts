import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, test, type Locator, type Page } from '@playwright/test'

// Shell checks (UI Phase 1a exit criteria) read the BUILT demo bundle: its
// CSS is the shipped CSS, and its data is self-contained. The second web
// server in playwright.config.ts builds and serves it on port 4174.
test.use({ baseURL: 'http://127.0.0.1:4174' })

const pageErrors = new WeakMap<Page, string[]>()
test.beforeEach(async ({ page }) => {
  const errors: string[] = []
  pageErrors.set(page, errors)
  page.on('pageerror', (error) => errors.push(error.message))
})

/** The top bar's title. It is the page's h1 everywhere except the dashboard, whose h1 is the headline sentence. */
const barTitle = (page: Page) => page.locator('.app-topbar :is(h1, .app-title-text)')
test.afterEach(async ({ page }) => {
  expect(pageErrors.get(page)).toEqual([])
})

type Theme = 'light' | 'dark'
const themes: Theme[] = ['dark', 'light']

/** Switches the theme through the real avatar menu, as a person does. */
async function chooseTheme(page: Page, theme: Theme) {
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  const menu = page.getByRole('dialog', { name: 'Account', exact: true })
  await menu.getByRole('radio', { name: theme === 'light' ? 'Light' : 'Dark', exact: true }).check()
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
}

async function openPalette(page: Page) {
  await page.keyboard.press('ControlOrMeta+K')
  const palette = page.locator('dialog.command-palette')
  await expect(palette).toBeVisible()
  return palette
}

/** Tab, as it reaches links and buttons. WebKit's plain Tab skips them, like Safari's default; Alt+Tab is its "every item" Tab. */
const tabKey = (browserName: string, back = false) => `${back ? 'Shift+' : ''}${browserName === 'webkit' ? 'Alt+' : ''}Tab`

// ---- measuring: WCAG 2.x relative luminance, computed here, not in the page ----

type Rgb = [number, number, number]

function luminance([red, green, blue]: Rgb) {
  const [r, g, b] = [red, green, blue].map((value) => {
    const normalized = value / 255
    return normalized <= 0.04045 ? normalized / 12.92 : ((normalized + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(foreground: Rgb, background: Rgb) {
  const [lighter, darker] = [luminance(foreground), luminance(background)].sort((a, b) => b - a)
  return (lighter + 0.05) / (darker + 0.05)
}

const hex = (colour: Rgb) => `#${colour.map((channel) => Math.round(channel).toString(16).padStart(2, '0')).join('')}`

/** What a probe looks at: all text inside a region, or one icon colour, or one border colour. */
interface Probe { region: string; selector: string; kind: 'text' | 'icon' | 'border' }

interface Sample {
  region: string
  kind: Probe['kind']
  /** Short description: element and its text. */
  node: string
  fontSize: number
  foreground: Rgb | null
  background: Rgb | null
}

/** Reads the computed colours (and, for text, the font size) of the probes on the current page. */
async function measure(page: Page, probes: Probe[]): Promise<Sample[]> {
  return page.evaluate((list) => {
    const numbers = (value: string) => (value.match(/[\d.]+/g) ?? []).map(Number)
    const blend = (top: number[], below: Rgb): Rgb => {
      const alpha = top[3] ?? 1
      return [0, 1, 2].map((index) => top[index] * alpha + below[index] * (1 - alpha)) as Rgb
    }
    /** The opaque colour a pixel behind the element has: ancestors' backgrounds blended. */
    const backgroundOf = (element: Element): Rgb | null => {
      const layers: number[][] = []
      for (let current: Element | null = element; current; current = current.parentElement) {
        const colour = numbers(getComputedStyle(current).backgroundColor)
        if (colour.length < 3 || (colour[3] ?? 1) === 0) continue
        layers.push(colour)
        if ((colour[3] ?? 1) >= 1) break
      }
      const bottom = layers.pop()
      if (!bottom || (bottom[3] ?? 1) < 1) return null
      return layers.reverse().reduce<Rgb>((below, layer) => blend(layer, below), [bottom[0], bottom[1], bottom[2]])
    }
    const describe = (element: Element, text: string) =>
      `${element.tagName.toLowerCase()}${element.classList.length ? `.${[...element.classList].join('.')}` : ''}${text ? ` "${text.slice(0, 40)}"` : ''}`
    const visible = (element: Element) => {
      const rect = element.getBoundingClientRect()
      return getComputedStyle(element).visibility !== 'hidden' && rect.width > 1 && rect.height > 1
    }
    const out: Array<{
      region: string; kind: 'text' | 'icon' | 'border'; node: string; fontSize: number
      foreground: Rgb | null; background: Rgb | null
    }> = []
    for (const probe of list) {
      if (probe.kind === 'text') {
        for (const root of document.querySelectorAll(probe.selector)) {
          const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
          for (let node = walker.nextNode(); node; node = walker.nextNode()) {
            const text = (node.textContent ?? '').trim()
            const element = node.parentElement
            if (!text || !element || !visible(element)) continue
            const style = getComputedStyle(element)
            const background = backgroundOf(element)
            const colour = numbers(style.color)
            out.push({
              region: probe.region, kind: 'text', node: describe(element, text), fontSize: parseFloat(style.fontSize),
              foreground: colour.length >= 3 && background ? blend(colour, background) : null, background,
            })
          }
        }
        continue
      }
      const element = document.querySelector(probe.selector)
      if (!element) { out.push({ region: probe.region, kind: probe.kind, node: `${probe.selector} (missing)`, fontSize: 0, foreground: null, background: null }); continue }
      const style = getComputedStyle(element)
      const colour = numbers(probe.kind === 'icon' ? style.color : style.borderTopColor)
      const background = backgroundOf(probe.kind === 'border' ? element.parentElement ?? element : element)
      out.push({
        region: probe.region, kind: probe.kind, node: describe(element, ''), fontSize: 0,
        foreground: colour.length >= 3 && background ? blend(colour, background) : null, background,
      })
    }
    return out
  }, probes)
}

/** Resolves colour tokens to the colours the browser really uses, through probe elements using var(--…). */
async function resolveTokens(page: Page, names: string[]): Promise<Record<string, Rgb>> {
  return page.evaluate((list) => {
    const out: Record<string, Rgb> = {}
    for (const name of list) {
      const probe = document.createElement('span')
      probe.style.color = `var(--${name})`
      document.body.append(probe)
      const [r, g, b] = (getComputedStyle(probe).color.match(/[\d.]+/g) ?? []).map(Number)
      probe.remove()
      out[name] = [r, g, b]
    }
    return out
  }, names)
}

// ---- the shell, walked region by region ----

/** One pass over every shell region, in the page's current theme and viewport. */
async function walkShell(page: Page): Promise<Sample[]> {
  const samples: Sample[] = []
  const take = async (probes: Probe[]) => { samples.push(...await measure(page, probes)) }

  await page.goto('/')
  await expect(barTitle(page)).toBeVisible()

  // Top bar and the search field (text, hint, border).
  await take([
    { region: 'top bar', selector: '.app-topbar', kind: 'text' },
    { region: 'search field', selector: '.app-palette-control', kind: 'border' },
  ])
  // Collapsed rail: icons, then the tooltip a hover shows.
  await take([
    { region: 'rail icon', selector: '.app-nav-item:not([aria-current])', kind: 'icon' },
    { region: 'rail icon (current)', selector: '.app-nav-item[aria-current="page"]', kind: 'icon' },
  ])
  await page.getByRole('button', { name: 'Devices', exact: true }).hover()
  await expect(page.locator('.app-tooltip')).toBeVisible()
  await take([{ region: 'rail tooltip', selector: '.app-tooltip', kind: 'text' }])
  await page.mouse.move(700, 400)
  // Expanded rail.
  await page.getByRole('button', { name: 'Expand navigation' }).click()
  await take([{ region: 'rail expanded', selector: '.app-rail', kind: 'text' }])
  await page.getByRole('button', { name: 'Collapse navigation' }).click()
  // Avatar menu.
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  await expect(page.getByRole('dialog', { name: 'Account', exact: true })).toBeVisible()
  await take([{ region: 'avatar menu', selector: '.app-popover', kind: 'text' }])
  await page.keyboard.press('Escape')
  // Page tabs (Insights).
  await page.getByRole('button', { name: 'Insights', exact: true }).click()
  await expect(page.getByRole('tab', { name: 'Statistics', exact: true })).toBeVisible()
  await take([{ region: 'page tabs', selector: '.page-tabs', kind: 'text' }])
  // Palette with results.
  const palette = await openPalette(page)
  await page.getByRole('combobox', { name: 'Search screens, devices and clients' }).fill('a')
  await expect(palette.getByRole('option').first()).toBeVisible()
  await take([{ region: 'palette', selector: 'dialog.command-palette', kind: 'text' }])
  await page.keyboard.press('Escape')
  await expect(palette).toBeHidden()
  return samples
}

test('every text and control colour of the shell meets WCAG contrast in both themes (built CSS)', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  interface Row { pair: string; theme: Theme; foreground: string; background: string; ratio: number; required: number; pass: boolean }
  const rows: Row[] = []
  const record = (pair: string, theme: Theme, foreground: Rgb | null, background: Rgb | null, required: number) => {
    const ratio = foreground && background ? Math.round(contrast(foreground, background) * 100) / 100 : 0
    rows.push({
      pair, theme, foreground: foreground ? hex(foreground) : 'unresolved', background: background ? hex(background) : 'unresolved',
      ratio, required, pass: ratio >= required,
    })
  }

  for (const theme of themes) {
    await page.goto('/')
    await chooseTheme(page, theme)
    const tokens = await resolveTokens(page, [
      'surface-0', 'surface-1', 'surface-2', 'text-primary', 'text-secondary', 'text-muted', 'accent-text', 'good', 'warning', 'critical',
      'control-accent', 'control-critical', 'border-strong', 'accent',
    ])
    const surfaces = ['surface-0', 'surface-1', 'surface-2']
    for (const text of ['text-primary', 'text-secondary', 'text-muted', 'accent-text', 'good', 'warning', 'critical']) {
      for (const surface of surfaces) record(`--${text} on --${surface}`, theme, tokens[text], tokens[surface], 4.5)
    }
    for (const fill of ['control-accent', 'control-critical']) record(`white on --${fill}`, theme, [255, 255, 255], tokens[fill], 4.5)
    for (const boundary of ['border-strong', 'accent']) {
      for (const surface of surfaces) record(`--${boundary} on --${surface} (control boundary / focus ring)`, theme, tokens[boundary], tokens[surface], 3)
    }
    for (const sample of await walkShell(page)) {
      record(`${sample.region}: ${sample.node}`, theme, sample.foreground, sample.background, sample.kind === 'text' ? 4.5 : 3)
    }
  }

  // Many text nodes share a colour pair; keep one row per distinct pair/theme/region node.
  const unique = [...new Map(rows.map((row) => [`${row.theme}|${row.pair}|${row.foreground}|${row.background}`, row])).values()]
  mkdirSync(testInfo.project.outputDir, { recursive: true })
  writeFileSync(join(testInfo.project.outputDir, 'contrast.json'), `${JSON.stringify(unique, null, 2)}\n`)
  expect(unique.filter((row) => !row.pass)).toEqual([])
  expect(unique.filter((row) => row.pair.includes(':')).length).toBeGreaterThan(20)
})

test('no text in the shell is below 12 px: rail, tooltip, top bar, tabs, avatar menu, drawer, palette', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  for (const theme of themes) {
    await page.goto('/')
    await chooseTheme(page, theme)
    const samples = (await walkShell(page)).filter((sample) => sample.kind === 'text')
    const regions = new Set(samples.map((sample) => sample.region))
    for (const region of ['top bar', 'rail tooltip', 'rail expanded', 'avatar menu', 'page tabs', 'palette']) expect(regions).toContain(region)
    expect(samples.filter((sample) => sample.fontSize < 12).map((sample) => `${sample.region}: ${sample.node} ${sample.fontSize}px`)).toEqual([])
  }

  // The drawer, open at 320 px.
  await page.setViewportSize({ width: 320, height: 640 })
  await page.goto('/')
  await page.getByRole('button', { name: 'Open navigation' }).click()
  await expect(page.getByRole('button', { name: 'Close navigation' })).toBeVisible()
  const drawer = await measure(page, [{ region: 'drawer', selector: '.app-rail', kind: 'text' }])
  expect(drawer.length).toBeGreaterThanOrEqual(8)
  expect(drawer.filter((sample) => sample.fontSize < 12).map((sample) => `${sample.node} ${sample.fontSize}px`)).toEqual([])
})

// ---- layout: no horizontal page scroll at 320 px ----

for (const [path, ready] of [['/', 'Dashboard'], ['/devices', 'Devices'], ['/adopt', 'Devices']] as const) {
  test(`320px ${path} has no horizontal page scroll`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 640 })
    await page.goto(path)
    await expect(barTitle(page)).toHaveText(ready)
    await page.waitForLoadState('networkidle')
    const overflow = await page.evaluate(() => {
      const root = document.scrollingElement!
      const main = document.querySelector<HTMLElement>('#main-content')!
      return { document: root.scrollWidth - root.clientWidth, main: main.scrollWidth - main.clientWidth }
    })
    expect(overflow.document).toBeLessThanOrEqual(0)
    expect(overflow.main).toBeLessThanOrEqual(0)
  })

  test(`320px ${path} shows the whole title, not an ellipsis`, async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 640 })
    await page.goto(path)
    const title = barTitle(page)
    await expect(title).toHaveText(ready)
    await page.waitForLoadState('networkidle')
    const fit = await title.evaluate((h1) => ({ width: h1.scrollWidth - h1.clientWidth, height: h1.scrollHeight - h1.clientHeight }))
    expect(fit.width).toBeLessThanOrEqual(0)
    expect(fit.height).toBeLessThanOrEqual(0)
    // The title makes room without shrinking the bar's controls below 44 px.
    for (const control of await page.locator('.app-topbar button, .app-topbar a').all()) {
      if (!(await control.isVisible())) continue
      const box = (await control.boundingBox())!
      const name = (await control.getAttribute('aria-label')) ?? (await control.innerText())
      expect(box.height, name).toBeGreaterThanOrEqual(44)
      expect(box.width, name).toBeGreaterThanOrEqual(44)
    }
  })
}

// ---- the mobile back link: a whole 44 px target on screen, not just a 44 px box ----

/** Where the back link, its focus ring and the bar really are, and whether each corner of the link receives the pointer. */
async function backLinkGeometry(page: Page) {
  return page.evaluate(() => {
    const link = document.querySelector<HTMLElement>('.app-breadcrumb a')!
    const rect = link.getBoundingClientRect()
    const bar = document.querySelector('.app-topbar')!.getBoundingClientRect()
    const style = getComputedStyle(link)
    const ring = style.outlineStyle === 'none' ? 0 : parseFloat(style.outlineWidth) + parseFloat(style.outlineOffset)
    const hit = (x: number, y: number) => document.elementFromPoint(x, y)?.closest('a') === link
    const h1 = document.querySelector<HTMLElement>('.app-topbar h1')!
    return {
      top: rect.top, bottom: rect.bottom, left: rect.left, right: rect.right, width: rect.width, height: rect.height,
      barTop: bar.top, barBottom: bar.bottom,
      focusVisible: link.matches(':focus-visible'),
      ringTop: rect.top - ring, ringBottom: rect.bottom + ring, ringLeft: rect.left - ring, ringRight: rect.right + ring,
      corners: [hit(rect.left + 1, rect.top + 1), hit(rect.right - 1, rect.top + 1), hit(rect.left + 1, rect.bottom - 1), hit(rect.right - 1, rect.bottom - 1)],
      titleCut: { width: h1.scrollWidth - h1.clientWidth, height: h1.scrollHeight - h1.clientHeight },
      titleLines: Math.round(h1.getBoundingClientRect().height / parseFloat(getComputedStyle(h1).lineHeight)),
      viewport: { width: document.documentElement.clientWidth, height: document.documentElement.clientHeight },
    }
  })
}

type BackLinkGeometry = Awaited<ReturnType<typeof backLinkGeometry>>

function expectBackLinkOnScreen(geometry: BackLinkGeometry) {
  expect(geometry.width).toBeGreaterThanOrEqual(44)
  expect(geometry.height).toBeGreaterThanOrEqual(44)
  // All of the target is inside the bar, so inside the viewport, and it is the link that is hit at every corner.
  expect(geometry.barTop).toBe(0)
  expect(geometry.top).toBeGreaterThanOrEqual(geometry.barTop)
  expect(geometry.bottom).toBeLessThanOrEqual(geometry.barBottom)
  expect(geometry.left).toBeGreaterThanOrEqual(0)
  expect(geometry.right).toBeLessThanOrEqual(geometry.viewport.width)
  expect(geometry.corners).toEqual([true, true, true, true])
  expect(geometry.titleCut.width).toBeLessThanOrEqual(0)
  expect(geometry.titleCut.height).toBeLessThanOrEqual(0)
}

for (const width of [320, 390]) {
  test(`${width}px the back link is a whole 44 px target inside the 48 px bar, and its focus ring is all on screen`, async ({ page, browserName }) => {
    await page.setViewportSize({ width, height: 640 })
    for (const [path, title] of [['/settings?section=firmware', 'Firmware']] as const) {
      await page.goto(path)
      await expect(page.locator('.app-topbar h1')).toHaveText(title)
      await page.waitForLoadState('networkidle')
      // Reached with the keyboard, so the ring is drawn: menu button, then the back link.
      await page.getByRole('button', { name: 'Open navigation', exact: true }).focus()
      await page.keyboard.press(tabKey(browserName))
      await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('link')).toBeFocused()
      const geometry = await backLinkGeometry(page)
      expectBackLinkOnScreen(geometry)
      expect(geometry.barBottom, path).toBe(48)
      expect(geometry.focusVisible, path).toBe(true)
      expect(geometry.ringTop, path).toBeGreaterThanOrEqual(0)
      expect(geometry.ringBottom, path).toBeLessThanOrEqual(geometry.barBottom)
      expect(geometry.ringLeft, path).toBeGreaterThanOrEqual(0)
      expect(geometry.ringRight, path).toBeLessThanOrEqual(geometry.viewport.width)
    }

    // With a device panel open the link is still wholly on screen, and still closes the panel.
    await page.goto('/devices')
    await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
    await page.locator('tr[data-row]', { hasText: 'Studio gateway' }).first().click()
    await expect(page.locator('.app-topbar h1')).toHaveText('Studio gateway')
    const open = await backLinkGeometry(page)
    expectBackLinkOnScreen(open)
    // The bar is 48 px while the title fits on one line and grows only when it wraps. Whether "Studio gateway"
    // fits 320 px depends on the system font (it wraps in the fonts a Linux runner has), so the height is held
    // to 48 px only for a one-line title.
    if (open.titleLines === 1) expect(open.barBottom).toBe(48)
    else expect(open.barBottom).toBeGreaterThan(48)
    await page.mouse.click(open.left + 2, open.top + 2)
    await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0)
    await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
  })
}

test('320px a title that wraps to two lines grows the bar and keeps the back link wholly inside it', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 640 })
  await page.goto('/settings?section=firmware')
  const title = page.locator('.app-topbar h1')
  await expect(title).toHaveText('Firmware')
  await page.waitForLoadState('networkidle')
  // A longer name than the demo holds, to force the wrap.
  await title.evaluate((h1) => { h1.textContent = 'Upstairs access point' })
  const geometry = await backLinkGeometry(page)
  expect(geometry.barBottom).toBeGreaterThan(48)
  expectBackLinkOnScreen(geometry)
})

// F7. The bar grows when a narrow title wraps; the device panel (and, as an overlay, its scrim) start at its real
// bottom edge, so "Demo data" stays visible. The name is substituted in the served bundle only, so the page renders it normally.
test.describe('a device panel under a top bar', () => {
  const longName = 'Upstairs studio gateway with a long name'

  async function openStudioGateway(page: Page, width: number, name?: string) {
    if (name) {
      await page.route('**/*.js', async (route) => {
        const response = await route.fetch()
        await route.fulfill({ response, body: (await response.text()).replaceAll('Studio gateway', name) })
      })
    }
    await page.setViewportSize({ width, height: 800 })
    await page.goto('/devices')
    await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
  }

  const edges = (page: Page) => page.evaluate(() => {
    const bar = document.querySelector('.app-topbar')!.getBoundingClientRect()
    const panel = document.querySelector('.property-panel')!.getBoundingClientRect()
    const scrim = document.querySelector('[data-panel-scrim]')?.getBoundingClientRect()
    const label = document.querySelector('.app-demo-label')!
    const box = label.getBoundingClientRect()
    const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2)
    return {
      barBottom: bar.bottom, panelTop: panel.top, scrimTop: scrim?.top ?? null,
      labelBottom: box.bottom, labelVisible: box.width > 0 && box.height > 0,
      labelReached: hit === label || label.contains(hit),
    }
  })

  for (const theme of themes) {
    test(`${theme}: 320px with a long device name the sheet starts at the grown bar's bottom and Demo data stays uncovered`, async ({ page }) => {
      await openStudioGateway(page, 320, longName)
      await chooseTheme(page, theme)
      await page.locator('tr[data-row]', { hasText: longName }).first().click()
      const panel = page.getByRole('dialog', { name: longName })
      await expect(panel).toBeVisible()
      await expect(page.locator('.app-topbar h1')).toHaveText(longName)
      const measured = await edges(page)
      expect(measured.barBottom).toBeGreaterThan(48)
      expect(measured.panelTop).toBeCloseTo(measured.barBottom, 1)
      expect(measured.labelVisible).toBe(true)
      expect(measured.labelBottom).toBeLessThanOrEqual(measured.barBottom)
      expect(measured.labelReached).toBe(true)
      // The panel still closes with Escape.
      await page.keyboard.press('Escape')
      await expect(panel).toHaveCount(0)
    })
  }

  // Docked, overlay with its scrim, and sheet.
  for (const [width, panelRole, scrim] of [[1440, 'complementary', false], [1024, 'dialog', true], [390, 'dialog', false]] as const) {
    test(`${width}px with the demo name the bar stays 48 px and the panel starts at 48 px`, async ({ page }) => {
      await openStudioGateway(page, width)
      await page.locator('tr[data-row]', { hasText: 'Studio gateway' }).first().click()
      await expect(page.getByRole(panelRole, { name: panelRole === 'dialog' ? 'Studio gateway' : 'Details: Studio gateway' })).toBeVisible()
      const measured = await edges(page)
      expect(measured.barBottom).toBe(48)
      expect(measured.panelTop).toBe(48)
      expect(measured.scrimTop).toBe(scrim ? 48 : null)
    })
  }
})

// ---- the command palette: what only a layout engine can check (5.2) ----

test.describe('command palette layout', () => {
  test.use({ viewport: { width: 1280, height: 800 } })

  for (const theme of themes) {
    test(`${theme}: 560 px wide under the search field, 40 px rows, hints, sentence-case labels, scrim, selected row`, async ({ page }) => {
      await page.goto('/')
      await chooseTheme(page, theme)
      const control = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
      const palette = await openPalette(page)
      await page.getByRole('combobox', { name: 'Search screens, devices and clients' }).fill('a')
      await expect(palette.getByRole('option').first()).toBeVisible()

      const [controlBox, paletteBox] = await Promise.all([control.boundingBox(), palette.boundingBox()])
      expect(Math.abs(paletteBox!.width - 560)).toBeLessThanOrEqual(1)
      // Right edges aligned, opening just under the field.
      expect(Math.abs((paletteBox!.x + paletteBox!.width) - (controlBox!.x + controlBox!.width))).toBeLessThanOrEqual(1)
      expect(paletteBox!.y).toBeGreaterThanOrEqual(controlBox!.y + controlBox!.height - 1)
      expect(paletteBox!.y).toBeLessThanOrEqual(controlBox!.y + controlBox!.height + 12)

      const rows = palette.getByRole('option')
      expect(await rows.count()).toBeGreaterThan(2)
      for (const heights of await rows.evaluateAll((items) => items.map((item) => item.getBoundingClientRect().height))) {
        expect(heights).toBeGreaterThanOrEqual(40)
      }
      expect(await rows.first().evaluate((item) => getComputedStyle(item).minHeight)).toBe('40px')

      const hints = palette.locator('.command-palette-hints')
      await expect(hints).toBeVisible()
      await expect(hints).toContainText('move')
      await expect(hints).toContainText('open')
      await expect(hints).toContainText('close')
      expect(await hints.locator('kbd').allTextContents()).toEqual(['↑', '↓', 'Enter', 'Esc'])

      const labels = await palette.locator('.command-palette-group-label').evaluateAll((items) => items.map((item) => ({
        text: item.textContent ?? '', size: getComputedStyle(item).fontSize, transform: getComputedStyle(item).textTransform,
      })))
      expect(labels.length).toBeGreaterThanOrEqual(2)
      for (const label of labels) {
        expect(label.text).toMatch(/^[A-Z][a-z]+$/)
        expect(label.size).toBe('12px')
        expect(label.transform).toBe('none')
      }

      const probe = await page.evaluate(() => {
        const resolve = (property: 'backgroundColor', token: string) => {
          const element = document.createElement('span')
          element.style[property] = `var(--${token})`
          document.body.append(element)
          const value = getComputedStyle(element)[property]
          element.remove()
          return value
        }
        const dialog = document.querySelector<HTMLElement>('dialog.command-palette')!
        const backdrop = getComputedStyle(dialog, '::backdrop')
        const selected = getComputedStyle(dialog.querySelector('[role="option"][aria-selected="true"]')!)
        return {
          scrim: resolve('backgroundColor', 'scrim'), surface2: resolve('backgroundColor', 'surface-2'),
          backdropColour: backdrop.backgroundColor, backdropFilter: backdrop.backdropFilter,
          dialogFilter: getComputedStyle(dialog).backdropFilter,
          selectedBackground: selected.backgroundColor,
          selectedBorders: [selected.borderTopWidth, selected.borderRightWidth, selected.borderBottomWidth, selected.borderLeftWidth],
          selectedShadow: selected.boxShadow,
        }
      })
      expect(probe.backdropColour).toBe(probe.scrim)
      expect(probe.backdropFilter).toBe('none')
      expect(probe.dialogFilter).toBe('none')
      expect(probe.selectedBackground).toBe(probe.surface2)
      expect(probe.selectedBorders).toEqual(['0px', '0px', '0px', '0px'])
      expect(probe.selectedShadow).toBe('none')

      await page.keyboard.press('Escape')
      await expect(palette).toBeHidden()
    })
  }

  test('opens with the keyboard shortcut and closes with Escape; the search field opens it too', async ({ page }) => {
    await page.goto('/')
    await expect(barTitle(page)).toBeVisible()
    const palette = await openPalette(page)
    await expect(page.getByRole('combobox', { name: 'Search screens, devices and clients' })).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
    await page.getByRole('button', { name: 'Search devices, clients and screens', exact: true }).click()
    await expect(palette).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
  })

  test('moving focus to the page heading after navigation draws no outline', async ({ page }) => {
    await page.goto('/')
    await page.getByRole('button', { name: 'Devices', exact: true }).click()
    const heading = page.locator('.app-topbar h1')
    await expect(heading).toHaveText('Devices')
    await expect(heading).toBeFocused()
    const outline = await heading.evaluate((element) => ({ style: getComputedStyle(element).outlineStyle, width: getComputedStyle(element).outlineWidth }))
    expect(outline.style === 'none' || outline.width === '0px').toBe(true)
  })

  // Before Phase 1a, Policy rendered its h1 only after the site loaded, so the focus fallback took <main>
  // during "Loading…" and ringed the whole region. The heading is now the shell's, mounted before any data.
  test('Policy, loaded directly and reached from the rail by keyboard, focuses the bar heading and rings nothing', async ({ page }) => {
    const ringed = () => page.evaluate(() => {
      const active = document.activeElement as HTMLElement | null
      const style = active ? getComputedStyle(active) : null
      return { tag: active?.tagName ?? '', ring: style != null && style.outlineStyle !== 'none' && style.outlineWidth !== '0px' }
    })
    await page.goto('/policy')
    const heading = page.locator('.app-topbar h1')
    await expect(heading).toHaveText('Policy')
    await expect(heading).toBeFocused()
    expect(await ringed()).toEqual({ tag: 'H1', ring: false })

    await page.goto('/')
    const rail = page.getByRole('navigation').getByRole('button', { name: 'Policy', exact: true })
    await rail.focus()
    await page.keyboard.press('Enter')
    await expect(heading).toHaveText('Policy')
    await expect(heading).toBeFocused()
    expect(await ringed()).toEqual({ tag: 'H1', ring: false })
    await expect(page.locator('#main-content')).not.toBeFocused()
  })
})

test('below 720 px the palette is a full-width sheet at the top', async ({ page }) => {
  await page.setViewportSize({ width: 719, height: 800 })
  await page.goto('/')
  await expect(barTitle(page)).toBeVisible()
  const palette = await openPalette(page)
  const box = (await palette.boundingBox())!
  expect(box.x).toBe(0)
  expect(box.y).toBe(0)
  expect(Math.round(box.width)).toBe(719)
  await page.keyboard.press('Escape')
  await expect(palette).toBeHidden()
})

// ---- the shell's behaviour ----

test('the rail is one tab stop; Up, Down, Home and End move through eight destinations and wrap', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/')
  const items = page.locator('[data-rail-item]')
  expect(await items.evaluateAll((list) => list.map((item) => item.getAttribute('aria-label'))))
    .toEqual(['Dashboard', 'Devices', 'Clients', 'Topology', 'Radios', 'Policy', 'Insights', 'Settings'])
  await expect(page.locator('[data-rail-item][tabindex="0"]')).toHaveCount(1)
  const current = page.locator('[data-rail-item][aria-current="page"]')
  await expect(current).toHaveAttribute('data-rail-item', 'dashboard')
  await expect(current).toHaveAttribute('tabindex', '0')

  await current.focus()
  await page.keyboard.press('ArrowDown')
  await expect(items.nth(1)).toBeFocused()
  await expect(items.nth(1)).toHaveAttribute('tabindex', '0')
  await expect(page.locator('[data-rail-item][tabindex="0"]')).toHaveCount(1)
  await page.keyboard.press('ArrowUp')
  await page.keyboard.press('ArrowUp')
  await expect(items.nth(7)).toBeFocused()
  await page.keyboard.press('Home')
  await expect(items.first()).toBeFocused()
  await page.keyboard.press('End')
  await expect(items.last()).toBeFocused()
  await page.keyboard.press('ArrowDown')
  await expect(items.first()).toBeFocused()

  // Tab leaves the rail instead of walking its items.
  await items.nth(3).focus()
  await page.keyboard.press('Tab')
  expect(await page.evaluate(() => document.activeElement?.hasAttribute('data-rail-item'))).toBe(false)
})

test('a collapsed rail icon names itself in a tooltip on hover and on keyboard focus, which goes away on leave', async ({ page }) => {
  // Replaces the old title="<name>" check on every rail button: the tooltip is
  // the only visible name of an icon, so its text must be that name.
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/')
  const items = page.locator('[data-rail-item]')
  const tooltip = page.locator('.app-tooltip')
  await expect(tooltip).toHaveCount(0)
  await page.getByRole('button', { name: 'Devices', exact: true }).hover()
  await expect(tooltip).toHaveText('Devices')
  await page.mouse.move(700, 400)
  await expect(tooltip).toHaveCount(0)
  await page.locator('[data-rail-item][aria-current="page"]').focus()
  await page.keyboard.press('ArrowDown')
  await expect(items.nth(1)).toBeFocused()
  await expect(tooltip).toHaveText('Devices')
  await page.keyboard.press('ArrowDown')
  await expect(tooltip).toHaveText('Clients')
  await page.keyboard.press('End')
  await expect(tooltip).toHaveText('Settings')
  // Expanded, the labels are text beside the icons and no tooltip repeats them.
  await page.getByRole('button', { name: 'Expand navigation' }).click()
  await page.getByRole('button', { name: 'Devices', exact: true }).hover()
  await expect(page.getByRole('navigation', { name: 'Main navigation' }).getByText('Devices', { exact: true })).toBeVisible()
  await expect(tooltip).toHaveCount(0)
})

test('/insights redirects to /statistics; the four Insights tabs each have a URL, a panel and arrow-key movement', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/insights')
  await expect(page).toHaveURL(/\/statistics$/)
  const tablist = page.getByRole('tablist', { name: 'Insights sections' })
  await expect(tablist).toBeVisible()
  const tab = (name: string) => tablist.getByRole('tab', { name, exact: true })
  expect(await tablist.getByRole('tab').allTextContents()).toEqual(['Statistics', 'Reports', 'Alerts', 'Logs'])
  await expect(tab('Statistics')).toHaveAttribute('aria-selected', 'true')
  // Alerts and Logs hold their own section tabs and panel inside this one.
  const panel = page.locator('#insights-panel')
  await expect(panel).toHaveAttribute('aria-labelledby', await tab('Statistics').getAttribute('id') as string)
  await expect(tab('Statistics')).toHaveAttribute('aria-controls', 'insights-panel')

  for (const name of ['Reports', 'Alerts', 'Logs', 'Statistics']) {
    await tab(name).click()
    await expect(page).toHaveURL(new RegExp(`/${name.toLowerCase()}$`))
    await expect(tab(name)).toHaveAttribute('aria-selected', 'true')
    await expect(panel).toHaveAttribute('aria-labelledby', await tab(name).getAttribute('id') as string)
    await expect(page.locator('.app-topbar h1')).toHaveText('Insights')
    await expect(page.locator('[data-rail-item="insights"]')).toHaveAttribute('aria-current', 'page')
  }

  await tab('Statistics').focus()
  const press = async (key: string, url: string, focused: string) => {
    await page.keyboard.press(key)
    await expect(page).toHaveURL(new RegExp(`/${url}$`))
    await expect(tab(focused)).toBeFocused()
  }
  await press('ArrowRight', 'reports', 'Reports')
  await press('ArrowRight', 'alerts', 'Alerts')
  await press('End', 'logs', 'Logs')
  await press('ArrowRight', 'statistics', 'Statistics')
  await press('ArrowLeft', 'logs', 'Logs')
  await press('Home', 'statistics', 'Statistics')
  // One tab stop: only the selected tab can be tabbed to.
  expect(await tablist.getByRole('tab').evaluateAll((list) => list.map((item) => item.getAttribute('tabindex')))).toEqual(['0', '-1', '-1', '-1'])
})

test('/adopt opens the adoption sheet over Devices; closing it goes to /devices and the focus returns', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/adopt')
  const sheet = page.getByRole('dialog', { name: 'Adopt a device' })
  await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0)
  await expect(sheet).toBeVisible()
  await expect(sheet.getByRole('heading', { name: 'Adopt a device' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(sheet).toHaveCount(0)
  await expect(page).toHaveURL(/\/devices$/)
  await expect(page.locator('.app-topbar h1')).toBeFocused()
})

test('the Adopt a device button opens the sheet, Escape closes it with its own history entry, and focus returns to the button', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/devices?status=online')
  const open = page.locator('#main-content').getByRole('button', { name: 'Adopt a device' })
  // By keyboard: a click does not focus a button in WebKit, so there would be no focus to return.
  await open.focus()
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(/\/adopt$/)
  const sheet = page.getByRole('dialog', { name: 'Adopt a device' })
  await expect(sheet).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(sheet).toHaveCount(0)
  await expect(page).toHaveURL(/\/devices\?status=online$/)
  await expect(open).toBeFocused()
})

test('an open device titles the bar "Devices / <name>" and the link closes it; no Workspace level', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/devices')
  await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0)
  await page.locator('tr[data-row]', { hasText: 'Studio gateway' }).first().click()
  const crumb = page.getByRole('navigation', { name: 'Breadcrumb' })
  await expect(crumb.getByRole('link', { name: 'Devices', exact: true })).toHaveAttribute('href', '/devices')
  await expect(page.locator('.app-topbar h1')).toHaveText('Studio gateway')
  await expect(page.locator('h1')).toHaveCount(1)
  await expect(crumb).not.toContainText('Workspace')
  await crumb.getByRole('link', { name: 'Devices', exact: true }).click()
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0)
  await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
  await expect(page.locator('.app-topbar h1')).toBeFocused()
  await expect(page.locator('.app-topbar h1')).toHaveCSS('outline-style', 'none')
})

test('a Settings tab titles the bar "Settings / <section>" and the link goes back to Settings', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/settings?section=firmware')
  const crumb = page.getByRole('navigation', { name: 'Breadcrumb' })
  await expect(page.locator('.app-topbar h1')).toHaveText('Firmware')
  await expect(crumb.getByRole('link', { name: 'Settings', exact: true })).toHaveAttribute('href', '/settings')
  await expect(page.locator('h1')).toHaveCount(1)
  await crumb.getByRole('link', { name: 'Settings', exact: true }).click()
  await expect(page).toHaveURL(/\/settings$/)
  await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toHaveCount(0)
  await expect(page.locator('.app-topbar h1')).toHaveText('Settings')
  await expect(page.locator('.app-topbar h1')).toBeFocused()
})

test.describe('the search field in the top bar', () => {
  test.use({ viewport: { width: 1280, height: 800 } })

  test('opens on focus and on click; Escape closes it and the returned focus does not reopen it', async ({ page }) => {
    await page.goto('/')
    const field = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
    const palette = page.locator('dialog.command-palette')
    await expect(barTitle(page)).toBeVisible()

    await field.focus()
    await expect(palette).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
    await expect(field).toBeFocused()
    await page.waitForTimeout(300)
    await expect(palette).toBeHidden()

    // Leaving the field and coming back opens it again; so does a click.
    await page.getByRole('heading', { level: 1 }).focus()
    await field.focus()
    await expect(palette).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
    await field.click()
    await expect(palette).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()

    // The shortcut still opens it from anywhere.
    await page.getByRole('heading', { level: 1 }).focus()
    await openPalette(page)
  })

  test('reaching it with Tab opens the palette', async ({ page, browserName }) => {
    // Devices, not the dashboard: there the h1 is in the top bar, ahead of the search field in Tab order.
    await page.goto('/devices')
    const field = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
    await expect(page.locator('.app-topbar h1')).toBeVisible()
    await page.locator('.app-topbar h1').focus()
    for (let step = 0; step < 6 && !(await field.evaluate((node) => node === document.activeElement)); step++) await page.keyboard.press(tabKey(browserName))
    await expect(page.locator('dialog.command-palette')).toBeVisible()
  })

  test('below 720 px it is a 44 px icon button that focus alone does not open', async ({ page }) => {
    await page.setViewportSize({ width: 719, height: 800 })
    await page.goto('/')
    const field = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
    await expect(barTitle(page)).toBeVisible()
    const box = (await field.boundingBox())!
    expect(box.width).toBeGreaterThanOrEqual(44)
    expect(box.height).toBeGreaterThanOrEqual(44)
    await field.focus()
    await expect(page.locator('dialog.command-palette')).toBeHidden()
    await field.click()
    await expect(page.locator('dialog.command-palette')).toBeVisible()
  })
})

// The shell and the search field change form at one width: mobile to 719 px, desktop from 720 px (4.11).
test.describe('the 720 px breakpoint', () => {
  for (const [width, desktop] of [[719, false], [720, true], [721, true]] as const) {
    test(`${width}px is ${desktop ? 'desktop: rail, 320 px search field that opens on focus' : 'mobile: menu button, 44 px search button that focus does not open'}`, async ({ page }) => {
      await page.setViewportSize({ width, height: 800 })
      await page.goto('/')
      await expect(barTitle(page)).toBeVisible()
      const rail = page.getByRole('navigation', { name: 'Main navigation' })
      const menu = page.getByRole('button', { name: 'Open navigation', exact: true })
      const field = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
      const palette = page.locator('dialog.command-palette')
      const box = (await field.boundingBox())!
      if (desktop) {
        await expect(rail).toBeVisible()
        await expect(menu).toBeHidden()
        expect(box.width).toBe(320)
        expect(box.height).toBe(32)
        await expect(field).toContainText('Search devices, clients and screens')
        await expect(page.locator('#main-content')).toHaveCSS('padding-left', '24px')
        await field.focus()
        await expect(palette).toBeVisible()
      } else {
        await expect(rail).toBeHidden()
        await expect(menu).toBeVisible()
        expect(box.width).toBe(44)
        expect(box.height).toBe(44)
        await expect(page.locator('.app-palette-control-text')).toBeHidden()
        await expect(page.locator('#main-content')).toHaveCSS('padding-left', '16px')
        await field.focus()
        await page.waitForTimeout(300)
        await expect(palette).toBeHidden()
        await field.click()
        await expect(palette).toBeVisible()
      }
    })
  }

  test('an open drawer stays open at 719 px and closes when the window reaches 720 px', async ({ page }) => {
    await page.setViewportSize({ width: 500, height: 800 })
    await page.goto('/')
    const menu = page.locator('.app-menu-button')
    await menu.click()
    await expect(menu).toHaveAttribute('aria-expanded', 'true')
    await page.setViewportSize({ width: 719, height: 800 })
    await page.waitForTimeout(300)
    await expect(menu).toHaveAttribute('aria-expanded', 'true')
    await expect(page.getByRole('button', { name: 'Close navigation' })).toBeVisible()
    await page.setViewportSize({ width: 720, height: 800 })
    await expect(menu).toHaveAttribute('aria-expanded', 'false')
    await expect(page.getByRole('navigation', { name: 'Main navigation' })).toBeVisible()
    await expect(page.locator('.app-nav-scrim')).toBeHidden()
  })
})

// Every pre-redesign URL opens its screen inside the new shell with exactly one
// h1, in the top bar, and no page error (the afterEach above).
const oldUrls: Array<[string, string]> = [
  ['/', 'Dashboard'], ['/devices', 'Devices'], ['/clients', 'Clients'], ['/topology', 'Topology'], ['/radios', 'Radios'],
  ['/policy', 'Policy'], ['/adopt', 'Devices'], ['/statistics', 'Insights'], ['/reports', 'Insights'],
  ['/alerts', 'Insights'], ['/logs', 'Insights'], ['/settings', 'Settings'],
  // Old: every Settings URL titled the bar "Settings". New: a section other than the first is the current level of "Settings / <section>".
  // Diagnostics (owner/admin) and Backup & Restore (owner) do not exist for this viewer session, so those URLs land on Network.
  ['/settings?section=network', 'Settings'], ['/settings?section=updates', 'Updates'], ['/settings?section=firmware', 'Firmware'],
  ['/settings?section=integrations', 'Integrations'], ['/settings?section=diagnostics', 'Settings'], ['/settings?section=backups', 'Settings'],
  ['/firmware', 'Firmware'], ['/integrations', 'Integrations'], ['/accounts', 'My account'],
]
for (const [path, heading] of oldUrls) {
  test(`old URL ${path} opens "${heading}" in the new shell`, async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 })
    await page.goto(path)
    await expect(barTitle(page)).toHaveText(heading)
    await expect(page.locator('h1')).toHaveCount(1)
    await expect(page.locator('.app-shell .app-rail')).toBeVisible()
    await expect(page.locator('#main-content')).toBeVisible()
    await expect(page).toHaveTitle(/oonfeeWRT/)
  })
}

test.describe('avatar menu', () => {
  test.use({ viewport: { width: 1280, height: 800 } })

  test('opens Accounts, stores and applies System, Light and Dark, and Escape returns focus to the avatar', async ({ page }) => {
    await page.emulateMedia({ colorScheme: 'dark' })
    await page.goto('/')
    await expect(barTitle(page)).toHaveText('Dashboard')
    const avatar = page.getByRole('button', { name: /^Account menu:/ })
    await avatar.click()
    const menu = page.getByRole('dialog', { name: 'Account', exact: true })
    await expect(avatar).toHaveAttribute('aria-expanded', 'true')
    await expect(menu.getByRole('radio', { name: 'System', exact: true })).toBeChecked()

    await menu.getByRole('radio', { name: 'Light', exact: true }).check()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
    expect(await page.evaluate(() => localStorage.getItem('oonfeewrt:theme'))).toBe('light')
    await menu.getByRole('radio', { name: 'Dark', exact: true }).check()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
    expect(await page.evaluate(() => localStorage.getItem('oonfeewrt:theme'))).toBe('dark')
    await menu.getByRole('radio', { name: 'Light', exact: true }).check()
    await page.reload()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')

    await avatar.click()
    await menu.getByRole('radio', { name: 'System', exact: true }).check()
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')

    await page.keyboard.press('Escape')
    await expect(menu).toHaveCount(0)
    await expect(avatar).toBeFocused()

    await avatar.click()
    await menu.getByRole('link', { name: 'My account', exact: true }).click()
    await expect(page).toHaveURL(/\/accounts$/)
    await expect(page.locator('.app-topbar h1')).toHaveText('My account')
  })
})

test.describe('mobile drawer at 320 px', () => {
  test.use({ viewport: { width: 320, height: 640 } })

  test('opens with focus inside; Escape and the scrim close it and return focus to the menu button', async ({ page }) => {
    await page.goto('/')
    await expect(barTitle(page)).toBeVisible()
    const open = page.getByRole('button', { name: 'Open navigation' })
    const nav = page.getByRole('navigation', { name: 'Main navigation' })
    await open.click()
    await expect(open).toHaveAttribute('aria-expanded', 'true')
    await expect(nav.getByRole('button', { name: 'Dashboard', exact: true })).toBeFocused()
    expect(await page.evaluate(() => document.activeElement?.closest('nav')?.getAttribute('aria-label'))).toBe('Main navigation')

    await page.keyboard.press('Escape')
    await expect(open).toHaveAttribute('aria-expanded', 'false')
    await expect(open).toBeFocused()

    await open.click()
    await expect(open).toHaveAttribute('aria-expanded', 'true')
    const drawer = (await nav.boundingBox())!
    await page.mouse.click(Math.min(319, drawer.x + drawer.width + 8), 400)
    await expect(open).toHaveAttribute('aria-expanded', 'false')
    await expect(open).toBeFocused()
  })
})

// Restores the old 44 px minimum for the drawer's controls (desktop.spec.ts asserted
// it at 320 px). In the new shell the rail items are 40 px and become 44 px only
// on a coarse pointer (design direction 4.1, 4.12), so it is checked under touch.
test.describe('touch targets on a coarse pointer', () => {
  test.use({ viewport: { width: 320, height: 640 }, hasTouch: true, isMobile: true })

  test('the menu button, drawer destinations, close button, avatar and search are at least 44 px', async ({ page }) => {
    await page.goto('/')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    const open = page.getByRole('button', { name: 'Open navigation', exact: true })
    const nav = page.getByRole('navigation', { name: 'Main navigation' })
    const sizes = async (controls: Locator[]) => {
      for (const control of controls) {
        const box = await control.boundingBox()
        expect(box).not.toBeNull()
        expect(box!.height).toBeGreaterThanOrEqual(44)
        expect(box!.width).toBeGreaterThanOrEqual(44)
      }
    }
    await sizes([open, page.getByRole('button', { name: /^Account menu:/ }), page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })])
    await open.tap()
    await expect(open).toHaveAttribute('aria-expanded', 'true')
    await sizes([
      nav.getByRole('button', { name: 'Dashboard', exact: true }),
      nav.getByRole('button', { name: 'Insights', exact: true }),
      nav.getByRole('button', { name: 'Settings', exact: true }),
      nav.getByRole('button', { name: 'Close navigation', exact: true }),
    ])
  })

  test('the panel Close button is a 44 px target inside the panel header', async ({ page }) => {
    await page.goto('/devices')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
    await page.locator('tr[data-row]', { hasText: 'Studio gateway' }).first().tap()
    const panel = page.getByRole('dialog', { name: 'Studio gateway' })
    const close = panel.getByRole('button', { name: 'Close', exact: true })
    await expect(close).toBeVisible()
    // The panel slides in; measure where it comes to rest.
    await panel.evaluate((node) => Promise.all(node.getAnimations({ subtree: true }).map((animation) => animation.finished)))
    const target = await close.evaluate((button) => {
      const rect = button.getBoundingClientRect()
      const header = button.closest('.property-panel-header')!.getBoundingClientRect()
      // 2 px in from each corner: the 4 px rounded corner is outside the button for hit testing, as it should be.
      const hit = (x: number, y: number) => document.elementFromPoint(x, y) === button
      return {
        width: rect.width, height: rect.height,
        insideHeader: rect.top >= header.top && rect.bottom <= header.bottom && rect.left >= header.left && rect.right <= header.right,
        corners: [hit(rect.left + 2, rect.top + 2), hit(rect.right - 2, rect.top + 2), hit(rect.left + 2, rect.bottom - 2), hit(rect.right - 2, rect.bottom - 2)],
      }
    })
    expect(target.width).toBeGreaterThanOrEqual(44)
    expect(target.height).toBeGreaterThanOrEqual(44)
    expect(target.insideHeader).toBe(true)
    expect(target.corners).toEqual([true, true, true, true])
    // The far corner of the target, not only the glyph, closes the panel.
    const box = (await close.boundingBox())!
    await page.touchscreen.tap(box.x + 3, box.y + box.height - 3)
    await expect(panel).toHaveCount(0)
  })

  test('an Unknown inside a phone row fact, the CPU state word beside it, or standing for a missing band split, is a whole 44 px target', async ({ page }) => {
    // The trigger sits in a wrapper inside the clipped grid cell; the cell must let its target out. (The "Band
    // unknown" label inside a populated split is checked on the controller fixtures in desktop.spec.ts.)
    const reach = (trigger: import('@playwright/test').Locator) => trigger.evaluate((button) => {
      const rect = button.getBoundingClientRect()
      const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2
      const hit = (dx: number, dy: number) => document.elementFromPoint(x + dx, y + dy)?.closest('button') === button
      return [hit(-20, -20), hit(20, -20), hit(-20, 20), hit(20, 20)]
    })
    await page.goto('/devices')
    expect(await page.evaluate(() => matchMedia('(pointer: coarse)').matches)).toBe(true)
    const lounge = page.locator('tr[data-row]', { hasText: 'Lounge access point' })
    const count = lounge.getByRole('button', { name: 'Unknown: the poll could not count associated stations' })
    await expect(count).toBeVisible()
    expect(await reach(count)).toEqual([true, true, true, true])
    const cpu = lounge.getByRole('button', { name: /^unavailable: / })
    await expect(cpu).toBeVisible()
    expect(await reach(cpu)).toEqual([true, true, true, true])

    await page.setViewportSize({ width: 1440, height: 900 })
    await page.evaluate(() => localStorage.setItem('oonfee.columns.devices', JSON.stringify({ hidden: [], order: [], shown: ['bands'] })))
    await page.reload()
    const split = page.locator('tr[data-row]', { hasText: 'Lounge access point' }).locator('.band-counts, .dg-cell')
      .getByRole('button', { name: /^Unknown: The last check couldn't count or assign clients to radios/ })
    await expect(split).toBeVisible()
    expect(await reach(split)).toEqual([true, true, true, true])
  })
})

// F3. A modal device panel (720-1279 px, and the sheet below) starts below the top bar on purpose, so the
// avatar menu, the search palette and (below 720 px) the navigation drawer can open over it. Each of them
// takes Escape and Tab first; the panel keeps its Escape and its Tab trap for when none is open ("Escape
// closes the innermost open thing only"). From 1280 px the panel is docked and not modal.
test.describe('a top-bar disclosure opened over a device panel', () => {
  async function openPanel(page: Page, width: number) {
    await page.setViewportSize({ width, height: 800 })
    await page.goto('/devices')
    await expect(page.locator('.app-topbar h1')).toHaveText('Devices')
    await page.locator('tr[data-row]', { hasText: 'Studio gateway' }).first().click()
    const panel = page.getByRole('dialog', { name: 'Studio gateway' })
    await expect(panel).toBeVisible()
    return panel
  }

  test('the avatar menu takes Escape and Tab: Escape closes only the menu and returns focus to the avatar, a second Escape closes the panel', async ({ page, browserName }) => {
    const panel = await openPanel(page, 1024)
    const avatar = page.getByRole('button', { name: /^Account menu:/ })
    const menu = page.getByRole('dialog', { name: 'Account', exact: true })
    await avatar.focus()
    await page.keyboard.press('Enter')
    await expect(menu).toBeVisible()
    await expect(avatar).toBeFocused()

    // Tab walks the menu's items; the panel's trap does not take focus or close the menu.
    await page.keyboard.press(tabKey(browserName))
    await expect(menu.getByRole('link', { name: 'My account', exact: true })).toBeFocused()
    await page.keyboard.press(tabKey(browserName))
    await expect(menu.getByRole('group', { name: 'Theme' }).getByRole('radio', { checked: true })).toBeFocused()
    await expect(menu).toBeVisible()
    await page.keyboard.press(tabKey(browserName, true))
    await expect(menu.getByRole('link', { name: 'My account', exact: true })).toBeFocused()
    await page.keyboard.press(tabKey(browserName))
    await expect(menu.getByRole('group', { name: 'Theme' }).getByRole('radio', { checked: true })).toBeFocused()

    await page.keyboard.press('Escape')
    await expect(menu).toHaveCount(0)
    await expect(panel).toBeVisible()
    await expect(avatar).toBeFocused()

    // The menu is closed: the panel's trap is back and the next Tab goes into the panel.
    await page.keyboard.press(tabKey(browserName))
    await expect(panel.locator(':focus')).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
  })

  test('the search palette keeps Escape and Tab: Escape closes only the palette, a second Escape closes the panel', async ({ page }) => {
    const panel = await openPanel(page, 1024)
    // Ctrl+K stands down while a modal panel is open (by design); the search field in the top bar still works.
    await page.getByRole('button', { name: 'Search devices, clients and screens', exact: true }).click()
    const palette = page.locator('dialog.command-palette')
    await expect(palette).toBeVisible()
    await page.keyboard.press('Tab')
    await page.keyboard.press('Tab')
    await expect(palette.locator(':focus')).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(palette).toBeHidden()
    await expect(panel).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
  })

  // F6. Search opened over the panel (by its top-bar field) owns the chord: the same chord closes it, the panel stays.
  for (const width of [1024, 390, 320]) {
    test(`${width}px the platform chord closes the palette opened over the panel, which stays open; with the palette closed the chord stays suppressed`, async ({ page }) => {
      const panel = await openPanel(page, width)
      const field = page.getByRole('button', { name: 'Search devices, clients and screens', exact: true })
      const palette = page.locator('dialog.command-palette')
      // By keyboard, so focus has somewhere to return (a click does not focus a button in WebKit).
      // From 720 px focus alone opens the palette; below that Enter does.
      await field.focus()
      if (width < 720) await page.keyboard.press('Enter')
      await expect(palette).toBeVisible()
      await expect(page.getByRole('combobox', { name: 'Search screens, devices and clients' })).toBeFocused()

      await page.keyboard.press('ControlOrMeta+K')
      await expect(palette).toBeHidden()
      await expect(panel).toBeVisible()
      await expect(field).toBeFocused()

      // Closed again, with the panel owning the page: the chord does not open it.
      await page.keyboard.press('ControlOrMeta+K')
      await expect(palette).toBeHidden()
      await expect(panel).toBeVisible()

      // The panel still takes its own Escape.
      await page.keyboard.press('Escape')
      await expect(panel).toHaveCount(0)
    })
  }

  test('below 720 px the navigation drawer takes Escape and Tab: Escape closes only the drawer, a second Escape closes the panel', async ({ page }) => {
    const panel = await openPanel(page, 390)
    const open = page.getByRole('button', { name: 'Open navigation', exact: true })
    const nav = page.getByRole('navigation', { name: 'Main navigation' })
    await open.click()
    await expect(open).toHaveAttribute('aria-expanded', 'true')
    await expect(nav.locator(':focus')).toHaveCount(1)
    await page.keyboard.press('Tab')
    await expect(nav.locator(':focus')).toHaveCount(1)
    await page.keyboard.press('Escape')
    await expect(open).toHaveAttribute('aria-expanded', 'false')
    await expect(panel).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(panel).toHaveCount(0)
  })
})
