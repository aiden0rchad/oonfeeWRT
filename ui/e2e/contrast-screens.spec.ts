import { expect, test, type Page } from '@playwright/test'

// Contrast of real screen states, read from the BUILT demo bundle (its CSS is
// the shipped CSS). shell.spec.ts checks the token pairs and the shell; this
// file checks combinations a token table cannot see, such as the fill of a
// selected option. The built demo is served on port 4174 (playwright.config.ts).
test.use({ baseURL: 'http://127.0.0.1:4174' })

type Theme = 'light' | 'dark'
const themes: Theme[] = ['dark', 'light']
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

/** Switches the theme through the real avatar menu, as a person does. */
async function chooseTheme(page: Page, theme: Theme) {
  await page.getByRole('button', { name: /^Account menu:/ }).click()
  const menu = page.getByRole('dialog', { name: 'Account', exact: true })
  await menu.getByRole('radio', { name: theme === 'light' ? 'Light' : 'Dark', exact: true }).check()
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
  await expect(page.locator('html')).toHaveAttribute('data-theme', theme)
}

interface TextSample { selected: boolean; node: string; foreground: Rgb | null; background: Rgb | null }

/** Every visible text node inside the Adopt function options, with the colours the browser really paints. */
async function adoptOptionText(page: Page): Promise<TextSample[]> {
  return page.evaluate(() => {
    const numbers = (value: string) => (value.match(/[\d.]+/g) ?? []).map(Number)
    type Colour = [number, number, number]
    const blend = (top: number[], below: Colour): Colour =>
      [0, 1, 2].map((index) => top[index] * (top[3] ?? 1) + below[index] * (1 - (top[3] ?? 1))) as Colour
    const backgroundOf = (element: Element): Colour | null => {
      const layers: number[][] = []
      for (let current: Element | null = element; current; current = current.parentElement) {
        const colour = numbers(getComputedStyle(current).backgroundColor)
        if (colour.length < 3 || (colour[3] ?? 1) === 0) continue
        layers.push(colour)
        if ((colour[3] ?? 1) >= 1) break
      }
      const bottom = layers.pop()
      if (!bottom || (bottom[3] ?? 1) < 1) return null
      return layers.reverse().reduce<Colour>((below, layer) => blend(layer, below), [bottom[0], bottom[1], bottom[2]])
    }
    const out: Array<{ selected: boolean; node: string; foreground: Colour | null; background: Colour | null }> = []
    for (const option of document.querySelectorAll('.adopt-choices .adopt-choice')) {
      const selected = (option.querySelector('input') as HTMLInputElement).checked
      const walker = document.createTreeWalker(option, NodeFilter.SHOW_TEXT)
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const text = (node.textContent ?? '').trim()
        const element = node.parentElement
        if (!text || !element) continue
        const background = backgroundOf(element)
        const colour = numbers(getComputedStyle(element).color)
        out.push({
          selected, node: text.slice(0, 40),
          foreground: colour.length >= 3 && background ? blend(colour, background) : null, background,
        })
      }
    }
    return out
  })
}

test('Adopt: text on a selected and on an unselected function option meets 4.5:1 in both themes (built CSS)', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  const failures: string[] = []
  for (const theme of themes) {
    await page.goto('/adopt')
    await expect(page.getByRole('dialog', { name: 'Adopt a device' })).toBeVisible()
    await chooseTheme(page, theme)
    const options = page.locator('.adopt-choices', { hasText: 'Device functions' }).locator('.adopt-choice')
    expect(await options.count()).toBeGreaterThan(1)
    // The default selection is one function; select one more so two options are in the selected state.
    const boxes = options.locator('input[type="checkbox"]')
    for (let index = 0; index < 2; index += 1) await boxes.nth(index).check()
    await expect(page.locator('.adopt-choices input[type="checkbox"]:checked')).not.toHaveCount(0)

    const samples = await adoptOptionText(page)
    expect(samples.some((sample) => sample.selected)).toBe(true)
    expect(samples.some((sample) => !sample.selected)).toBe(true)
    for (const sample of samples) {
      const ratio = sample.foreground && sample.background ? contrast(sample.foreground, sample.background) : 0
      if (ratio < 4.5) {
        failures.push(`${theme} ${sample.selected ? 'selected' : 'unselected'} "${sample.node}": ${ratio.toFixed(2)}:1`)
      }
    }
  }
  expect(failures).toEqual([])
})
