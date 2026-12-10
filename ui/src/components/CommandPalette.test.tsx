import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Client, ClientPage, Device } from '../lib/api'
import type { PaletteEntry, PaletteTarget } from '../lib/paletteSearch'
import { CommandPalette, PaletteTrigger, paletteShortcutLabel, usePaletteShortcut } from './CommandPalette'

const apiMocks = vi.hoisted(() => ({ clients: vi.fn() }))
vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

const screens: PaletteEntry[] = ['Dashboard', 'Devices', 'Client Devices', 'Settings'].map((label) => ({
  key: `screen:${label}`, group: 'screens', label, detail: 'Workspace', terms: [], target: { type: 'screen', screen: label.toLowerCase() },
}))
const device = (id: number, name: string, status: Device['status'] = 'online'): Device => ({
  id, mac: `02:00:00:00:00:0${id}`, name, host: `192.0.2.${id}`, role: 'ap', adopted: true, adopted_at: 1, class: null,
  firmware: '24.10', last_seen: 1, poll_state: 'ok', status,
})
const client = (mac: string, name: string, over: Partial<Client> = {}): Client => ({
  mac, name, first_seen: 1, last_seen: 2, blocked: false, connection: 'unknown', online: true, scope: 'local', ...over,
})
const page = (clients: Client[], total = clients.length): ClientPage => ({
  clients, total, limit: 5000, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
})
const devices = [device(1, 'Office gateway'), device(2, 'Studio access point', 'offline')]
const laptop = client('02:aa:bb:cc:dd:01', 'Design laptop', { ipv4: '192.0.2.40' })
const studioTV = client('02:aa:bb:cc:dd:02', 'Studio display', { online: false })

const input = () => screen.getByRole('combobox', { name: 'Search screens, devices and clients' }) as HTMLInputElement
const optionNames = () => screen.queryAllByRole('option').map((row) => row.querySelector('.command-palette-option-label')?.textContent)
const selected = () => screen.getByRole('option', { selected: true }).querySelector('.command-palette-option-label')?.textContent
const type = (value: string) => fireEvent.change(input(), { target: { value } })
const settle = () => act(async () => {})

function mount(over: { onSelect?: (target: PaletteTarget) => void; onClose?: () => void } = {}) {
  const onSelect = over.onSelect ?? vi.fn()
  const onClose = over.onClose ?? vi.fn()
  const view = render(<CommandPalette open onClose={onClose} screens={screens} devices={devices} onSelect={onSelect} />)
  return { view, onSelect, onClose }
}

describe('CommandPalette', () => {
  beforeEach(() => {
    apiMocks.clients.mockReset()
    apiMocks.clients.mockResolvedValue(page([laptop, studioTV]))
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('renders nothing to search while closed and asks for no clients', () => {
    const view = render(<CommandPalette open={false} onClose={vi.fn()} screens={screens} devices={devices} onSelect={vi.fn()} />)
    expect(view.container.querySelector('dialog')?.hasAttribute('open')).toBe(false)
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(apiMocks.clients).not.toHaveBeenCalled()
  })

  it('draws a paused device with the paused mark, never as online or offline', async () => {
    render(<CommandPalette open onClose={vi.fn()} screens={screens} devices={[device(3, 'Lab access point', 'paused'), ...devices]} onSelect={vi.fn()} />)
    await settle()
    type('access point')
    const mark = (name: string) => screen.getAllByRole('option').find((row) => row.textContent?.includes(name))!
      .querySelector('.command-palette-presence')!
    expect(mark('Lab access point').getAttribute('data-paused')).toBe('true')
    expect(mark('Lab access point').hasAttribute('data-online')).toBe(false)
    expect(mark('Studio access point').getAttribute('data-online')).toBe('false')
    expect(mark('Studio access point').hasAttribute('data-paused')).toBe(false)
  })

  it('opens on the screens, focuses the field, and asks for the clients seen in the last day once', async () => {
    const { view } = mount()
    await settle()
    expect(view.container.querySelector('dialog')?.hasAttribute('open')).toBe(true)
    expect(document.activeElement).toBe(input())
    expect(optionNames()).toEqual(['Dashboard', 'Devices', 'Client Devices', 'Settings'])
    expect(apiMocks.clients).toHaveBeenCalledTimes(1)
    expect(apiMocks.clients).toHaveBeenCalledWith({ limit: 5000 })
  })

  it('groups what matches under Screens, Devices and Clients and marks the matched text', async () => {
    mount()
    await settle()
    type('stud')
    expect(screen.queryByRole('group', { name: 'Screens' })).toBeNull()
    expect(within(screen.getByRole('group', { name: 'Devices' })).getAllByRole('option')).toHaveLength(1)
    expect(within(screen.getByRole('group', { name: 'Clients' })).getAllByRole('option')).toHaveLength(1)
    expect(optionNames()).toEqual(['Studio access point', 'Studio display'])
    expect(screen.getAllByRole('option')[0].querySelector('mark')?.textContent).toBe('Stud')
    type('de')
    expect(screen.getByRole('group', { name: 'Screens' })).toBeTruthy()
    expect(optionNames()).toEqual(['Devices', 'Client Devices', 'Design laptop'])
    type('no such thing')
    expect(screen.queryAllByRole('option')).toHaveLength(0)
    expect(screen.getByText('No matches for “no such thing”')).toBeTruthy()
    expect(input().getAttribute('aria-expanded')).toBe('false')
  })

  it('marks the match in the detail line as well as in the name', async () => {
    apiMocks.clients.mockResolvedValue(page([client('02:aa:bb:cc:dd:03', 'Camera one', { ipv4: '192.0.2.50', group: 'cameras' })]))
    mount()
    await settle()
    const marks = () => screen.getAllByRole('option')[0].querySelectorAll('mark')
    // In both the name and the detail line.
    type('cam')
    expect(optionNames()).toEqual(['Camera one'])
    const option = screen.getByRole('option')
    expect(option.querySelector('.command-palette-option-label mark')?.textContent).toBe('Cam')
    expect(option.querySelector('.command-palette-option-detail')?.textContent).toBe('192.0.2.50 · cameras · Online')
    expect(option.querySelector('.command-palette-option-detail mark')?.textContent).toBe('cam')
    // Only in the detail line: the name has no mark, the address does.
    type('192.0.2.50')
    expect(option.querySelector('.command-palette-option-label mark')).toBeNull()
    expect(option.querySelector('.command-palette-option-detail mark')?.textContent).toBe('192.0.2.50')
    expect(marks()).toHaveLength(1)
    // Only in the name.
    type('one')
    expect(option.querySelector('.command-palette-option-label mark')?.textContent).toBe('one')
    expect(option.querySelector('.command-palette-option-detail mark')).toBeNull()
    // The text around a mark is kept whole.
    expect(option.querySelector('.command-palette-option-label')?.textContent).toBe('Camera one')
  })

  it('is a modal dialog with a combobox that controls a named listbox, and shows the key hints', async () => {
    const showModal = vi.fn(function (this: HTMLDialogElement) { this.setAttribute('open', '') })
    Object.defineProperty(HTMLDialogElement.prototype, 'showModal', { configurable: true, writable: true, value: showModal })
    try {
      const { view } = mount()
      await settle()
      expect(showModal).toHaveBeenCalledTimes(1)
      expect(screen.getByRole('dialog', { name: 'Search' })).toBe(view.container.querySelector('dialog'))
      const list = screen.getByRole('listbox', { name: 'Search results' })
      expect(input().getAttribute('aria-controls')).toBe(list.id)
      expect(input().getAttribute('aria-autocomplete')).toBe('list')
      expect(view.container.querySelector('.command-palette-hints')?.textContent).toBe('↑↓ moveEnter openEsc close')
    } finally {
      delete (HTMLDialogElement.prototype as { showModal?: unknown }).showModal
    }
  })

  it('lists the groups in the order Screens, Devices, Clients', async () => {
    mount()
    await settle()
    type('e')
    expect(screen.getAllByRole('group').map((group) => group.getAttribute('aria-labelledby')).map((id) => document.getElementById(id!)?.textContent))
      .toEqual(['Screens', 'Devices', 'Clients'])
  })

  describe('anchoring under the search field', () => {
    const dialog = (view: { container: HTMLElement }) => view.container.querySelector('dialog')!
    const field = (rect: Partial<DOMRect>) => {
      const anchor = document.createElement('div')
      anchor.setAttribute('data-palette-anchor', '')
      anchor.getBoundingClientRect = () => ({ top: 8, bottom: 40, left: 680, right: 1000, width: 320, height: 32, x: 680, y: 8, toJSON: () => ({}), ...rect })
      document.body.append(anchor)
      return anchor
    }
    beforeEach(() => { Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1280 }) })
    afterEach(() => {
      document.querySelectorAll('[data-palette-anchor]').forEach((node) => node.remove())
      delete (document.documentElement as { clientWidth?: unknown }).clientWidth
    })

    it('opens under the field with the right edges aligned, and follows it when the window resizes', async () => {
      const anchor = field({})
      const { view } = mount()
      await settle()
      expect(dialog(view).hasAttribute('data-anchored')).toBe(true)
      expect(dialog(view).style.getPropertyValue('--palette-top')).toBe('44px')
      expect(dialog(view).style.getPropertyValue('--palette-right')).toBe('280px')
      anchor.getBoundingClientRect = () => ({ top: 8, bottom: 40, left: 360, right: 680, width: 320, height: 32, x: 360, y: 8, toJSON: () => ({}) })
      act(() => { window.dispatchEvent(new Event('resize')) })
      expect(dialog(view).style.getPropertyValue('--palette-right')).toBe('600px')
    })

    it('measures again each time it opens', async () => {
      const anchor = field({})
      const props = { onClose: vi.fn(), screens, devices, onSelect: vi.fn() }
      const view = render(<CommandPalette open {...props} />)
      await settle()
      view.rerender(<CommandPalette open={false} {...props} />)
      anchor.getBoundingClientRect = () => ({ top: 20, bottom: 52, left: 680, right: 1000, width: 320, height: 32, x: 680, y: 20, toJSON: () => ({}) })
      view.rerender(<CommandPalette open {...props} />)
      await settle()
      expect(dialog(view).style.getPropertyValue('--palette-top')).toBe('56px')
    })

    it('keeps its own position when there is no field, or the field is not laid out', async () => {
      const first = mount()
      await settle()
      expect(dialog(first.view).hasAttribute('data-anchored')).toBe(false)
      first.view.unmount()
      field({ width: 0, height: 0 })
      const second = mount()
      await settle()
      expect(dialog(second.view).hasAttribute('data-anchored')).toBe(false)
    })
  })

  it('says how many more a capped group holds', async () => {
    apiMocks.clients.mockResolvedValue(page(Array.from({ length: 11 }, (_, index) => client(`02:00:00:00:01:${String(index).padStart(2, '0')}`, `Sensor ${index}`))))
    mount()
    await settle()
    type('sensor')
    expect(screen.getAllByRole('option')).toHaveLength(8)
    expect(screen.getByText('3 more — keep typing')).toBeTruthy()
  })

  it('moves the highlight with the arrows, wrapping at both ends, and points the field at it', async () => {
    mount()
    await settle()
    expect(selected()).toBe('Dashboard')
    fireEvent.keyDown(input(), { key: 'ArrowUp' })
    expect(selected()).toBe('Settings')
    fireEvent.keyDown(input(), { key: 'ArrowDown' })
    expect(selected()).toBe('Dashboard')
    fireEvent.keyDown(input(), { key: 'ArrowDown' })
    expect(selected()).toBe('Devices')
    expect(input().getAttribute('aria-activedescendant')).toBe(screen.getByRole('option', { selected: true }).id)
    expect(document.activeElement).toBe(input())
    // Typing starts again from the best match.
    type('s')
    expect(selected()).toBe('Settings')
  })

  it('Enter opens the highlighted result after the dialog has closed, and reports one close', async () => {
    const order: string[] = []
    const dialogOpenAtSelect: boolean[] = []
    const onClose = vi.fn(() => order.push('close'))
    const { view, onSelect } = mount({
      onClose,
      onSelect: vi.fn(() => {
        order.push('select')
        dialogOpenAtSelect.push(view.container.querySelector('dialog')!.hasAttribute('open'))
      }),
    })
    await settle()
    type('office')
    fireEvent.keyDown(input(), { key: 'Enter' })
    expect(onSelect).toHaveBeenCalledWith({ type: 'device', id: 1 })
    expect(order).toEqual(['close', 'select'])
    expect(dialogOpenAtSelect).toEqual([false])
  })

  it('leaves Enter, Escape and the arrows to an input method while it is composing', async () => {
    const { onSelect, onClose } = mount()
    await settle()
    type('office')
    for (const key of ['Enter', 'Escape', 'ArrowDown']) {
      fireEvent.keyDown(input(), { key, isComposing: true })
      fireEvent.keyDown(input(), { key, keyCode: 229 })
    }
    expect(onSelect).not.toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
    expect(selected()).toBe('Office gateway')
    fireEvent.keyDown(input(), { key: 'Enter' })
    expect(onSelect).toHaveBeenCalledWith({ type: 'device', id: 1 })
  })

  it('a click opens that result, carrying the client row for a client', async () => {
    const { onSelect } = mount()
    await settle()
    type('laptop')
    fireEvent.click(screen.getByRole('option'))
    expect(onSelect).toHaveBeenCalledWith({ type: 'client', client: laptop })
  })

  it('Escape closes without choosing, and no key typed in the palette reaches the page', async () => {
    const seen: string[] = []
    const pageHandler = (event: KeyboardEvent) => seen.push(event.key)
    window.addEventListener('keydown', pageHandler)
    document.addEventListener('keydown', pageHandler)
    try {
      const { onClose, onSelect } = mount()
      await settle()
      fireEvent.keyDown(input(), { key: 'a' })
      fireEvent.keyDown(input(), { key: 'ArrowDown' })
      fireEvent.keyDown(screen.getByRole('button', { name: 'Close search' }), { key: 'Tab' })
      expect(fireEvent.keyDown(input(), { key: 'Escape' })).toBe(false)
      expect(onClose).toHaveBeenCalledTimes(1)
      expect(onSelect).not.toHaveBeenCalled()
      expect(seen).toEqual([])
    } finally {
      window.removeEventListener('keydown', pageHandler)
      document.removeEventListener('keydown', pageHandler)
    }
  })

  it('closes on the dialog cancel request, the close button and a press on the backdrop, but not on a press inside', async () => {
    const { view, onClose } = mount()
    await settle()
    const dialog = view.container.querySelector('dialog')!
    fireEvent(dialog, new Event('cancel', { bubbles: true, cancelable: true }))
    expect(onClose).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Close search' }))
    expect(onClose).toHaveBeenCalledTimes(2)
    fireEvent.mouseDown(input())
    expect(onClose).toHaveBeenCalledTimes(2)
    fireEvent.mouseDown(dialog)
    expect(onClose).toHaveBeenCalledTimes(3)
  })

  it('keeps Tab between the field and the close button', async () => {
    mount()
    await settle()
    const close = screen.getByRole('button', { name: 'Close search' })
    fireEvent.keyDown(input(), { key: 'Tab' })
    expect(document.activeElement).toBe(close)
    fireEvent.keyDown(close, { key: 'Tab', shiftKey: true })
    expect(document.activeElement).toBe(input())
  })

  it('keeps screens and devices usable while clients load, and after they fail to', async () => {
    let fail!: (reason: Error) => void
    apiMocks.clients.mockReturnValue(new Promise((_, reject) => { fail = reject }))
    mount()
    await settle()
    expect(screen.getByRole('status').textContent).toBe('Loading clients…')
    type('office')
    expect(optionNames()).toEqual(['Office gateway'])
    await act(async () => fail(new Error('controller offline')))
    expect(screen.getByRole('alert').textContent).toBe('Clients could not load: controller offline')
    expect(screen.queryByText('Loading clients…')).toBeNull()
    expect(optionNames()).toEqual(['Office gateway'])
  })

  it('says so when the inventory holds more clients than one page can search', async () => {
    apiMocks.clients.mockResolvedValue(page([laptop], 7200))
    mount()
    await settle()
    expect(screen.getByText('Only the first 1 of 7,200 clients are searchable here.')).toBeTruthy()
  })

  it('reuses the client list for 30 seconds, then shows the old list at once while it refreshes', async () => {
    vi.useFakeTimers()
    const props = { onClose: vi.fn(), screens, devices, onSelect: vi.fn() }
    const view = render(<CommandPalette open {...props} />)
    await settle()
    view.rerender(<CommandPalette open={false} {...props} />)
    vi.advanceTimersByTime(29_000)
    view.rerender(<CommandPalette open {...props} />)
    await settle()
    expect(apiMocks.clients).toHaveBeenCalledTimes(1)

    view.rerender(<CommandPalette open={false} {...props} />)
    vi.advanceTimersByTime(2_000)
    let answer!: (next: ClientPage) => void
    apiMocks.clients.mockReturnValue(new Promise((resolve) => { answer = resolve }))
    view.rerender(<CommandPalette open {...props} />)
    await settle()
    expect(apiMocks.clients).toHaveBeenCalledTimes(2)
    type('laptop')
    expect(optionNames()).toEqual(['Design laptop'])
    expect(screen.queryByText('Loading clients…')).toBeNull()
    await act(async () => answer(page([client('02:aa:bb:cc:dd:09', 'Spare laptop')])))
    expect(optionNames()).toEqual(['Spare laptop'])
  })

  it('is not closed by the close event of an earlier closing once it is open again', async () => {
    const props = { screens, devices, onSelect: vi.fn() }
    const onClose = vi.fn()
    const view = render(<CommandPalette open onClose={onClose} {...props} />)
    await settle()
    const dialog = view.container.querySelector('dialog')!
    view.rerender(<CommandPalette open={false} onClose={onClose} {...props} />)
    onClose.mockClear()
    view.rerender(<CommandPalette open onClose={onClose} {...props} />)
    fireEvent(dialog, new Event('close'))
    expect(onClose).not.toHaveBeenCalled()
    // Closed by the browser itself, with the caller still believing it open.
    dialog.removeAttribute('open')
    fireEvent(dialog, new Event('close'))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('starts from an empty field each time it opens', async () => {
    const props = { onClose: vi.fn(), screens, devices, onSelect: vi.fn() }
    const view = render(<CommandPalette open {...props} />)
    await settle()
    type('office')
    view.rerender(<CommandPalette open={false} {...props} />)
    view.rerender(<CommandPalette open {...props} />)
    await settle()
    expect(input().value).toBe('')
    expect(selected()).toBe('Dashboard')
  })
})

describe('palette shortcut', () => {
  const platform = (value: string) => vi.spyOn(window.navigator, 'platform', 'get').mockReturnValue(value)
  function Host({ enabled = true }: { enabled?: boolean }) {
    const [open, setOpen] = useState(false)
    usePaletteShortcut(() => setOpen((value) => !value), enabled, open)
    return <>
      <input aria-label="A text field" />
      <button onClick={() => setOpen(true)}>Open search</button>
      <output>{open ? 'open' : 'closed'}</output>
      <CommandPalette open={open} onClose={() => setOpen(false)} screens={screens} devices={[]} onSelect={vi.fn()} />
    </>
  }
  const state = () => document.querySelector('output')?.textContent
  const press = (target: Element | Document, init: KeyboardEventInit) => fireEvent.keyDown(target, { key: 'k', ...init })

  beforeEach(() => {
    apiMocks.clients.mockReset()
    apiMocks.clients.mockResolvedValue(page([]))
  })
  afterEach(() => vi.restoreAllMocks())

  it('is Ctrl+K off Apple platforms, from inside a text field too, and claims the key', async () => {
    platform('Win32')
    render(<Host />)
    expect(paletteShortcutLabel()).toBe('Ctrl K')
    press(document.body, { metaKey: true })
    expect(state()).toBe('closed')
    const field = screen.getByRole('textbox', { name: 'A text field' })
    expect(press(field, { ctrlKey: true })).toBe(false)
    await settle()
    expect(state()).toBe('open')
  })

  it('is Cmd+K on Apple platforms, where Ctrl+K stays the text field\'s own key', async () => {
    platform('MacIntel')
    render(<Host />)
    expect(paletteShortcutLabel()).toBe('⌘K')
    expect(press(document.body, { ctrlKey: true })).toBe(true)
    expect(state()).toBe('closed')
    press(document.body, { metaKey: true, key: 'K' })
    await settle()
    expect(state()).toBe('open')
  })

  it('ignores the chord with Shift or Alt, held-down repeats, and everything while disabled', () => {
    platform('Win32')
    const view = render(<Host />)
    press(document.body, { ctrlKey: true, shiftKey: true })
    press(document.body, { ctrlKey: true, altKey: true })
    press(document.body, { ctrlKey: true, repeat: true })
    expect(state()).toBe('closed')
    view.rerender(<Host enabled={false} />)
    press(document.body, { ctrlKey: true })
    expect(state()).toBe('closed')
  })

  it('closes the open palette exactly once when pressed from its field', async () => {
    platform('Win32')
    render(<Host />)
    press(document.body, { ctrlKey: true })
    await settle()
    press(input(), { ctrlKey: true })
    await settle()
    expect(state()).toBe('closed')
  })

  it('leaves the key alone while another modal owns the page', async () => {
    platform('Win32')
    const view = render(<>
      <div role="dialog" aria-modal="true" aria-label="Existing editor"><button>Close editor</button></div>
      <Host />
    </>)
    expect(press(document.body, { ctrlKey: true })).toBe(true)
    expect(state()).toBe('closed')
    // A panel that is not modal does not hold it back.
    view.rerender(<>
      <div role="dialog" aria-modal="false" aria-label="Side panel"><button>Close panel</button></div>
      <Host />
    </>)
    press(document.body, { ctrlKey: true })
    await settle()
    expect(state()).toBe('open')
  })

  it('closes an open palette with the chord although another modal is open, then suppresses the chord again', async () => {
    platform('Win32')
    render(<>
      <div role="dialog" aria-modal="true" aria-label="Existing editor"><button>Close editor</button></div>
      <Host />
    </>)
    // Closed: the other modal still holds the chord back.
    expect(press(document.body, { ctrlKey: true })).toBe(true)
    expect(state()).toBe('closed')
    // Opened some other way (the top-bar field), the palette owns the chord.
    fireEvent.click(screen.getByRole('button', { name: 'Open search' }))
    await settle()
    expect(state()).toBe('open')
    expect(document.querySelector('dialog.command-palette')?.hasAttribute('open')).toBe(true)
    expect(press(input(), { ctrlKey: true })).toBe(false)
    await settle()
    expect(state()).toBe('closed')
    expect(document.querySelector('dialog.command-palette')?.hasAttribute('open')).toBe(false)
    // Closed again: suppressed again, and the other modal is untouched.
    expect(press(document.body, { ctrlKey: true })).toBe(true)
    expect(state()).toBe('closed')
    expect(screen.getByRole('dialog', { name: 'Existing editor' })).toBeTruthy()
  })
})

describe('PaletteTrigger', () => {
  beforeEach(() => {
    apiMocks.clients.mockReset()
    apiMocks.clients.mockResolvedValue(page([laptop, studioTV]))
  })
  afterEach(() => vi.restoreAllMocks())

  /** The trigger beside the palette, as App mounts them. */
  function Beside({ onOpened }: { onOpened?: () => void }) {
    const [open, setOpen] = useState(false)
    return <>
      <PaletteTrigger open={open} onOpen={() => { onOpened?.(); setOpen(true) }} />
      <CommandPalette open={open} onClose={() => setOpen(false)} screens={screens} devices={devices} onSelect={vi.fn()} />
    </>
  }
  const trigger = () => screen.getByRole('button', { name: 'Search devices, clients and screens' })
  const isOpen = () => document.querySelector('dialog')?.hasAttribute('open')

  it('is a button named by its visible label, announcing Control+K, that opens the palette on activation', async () => {
    vi.spyOn(window.navigator, 'platform', 'get').mockReturnValue('Linux x86_64')
    render(<Beside />)
    const button = trigger()
    expect(button.getAttribute('aria-keyshortcuts')).toBe('Control+K')
    // The label a sighted user reads is the accessible name (WCAG 2.5.3).
    expect(within(button).getByText('Search devices, clients and screens')).toBeTruthy()
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(isOpen()).toBe(false)
    fireEvent.click(button)
    await settle()
    expect(isOpen()).toBe(true)
    expect(input()).toBeTruthy()
  })

  it('announces Meta+K on Apple platforms', () => {
    vi.spyOn(window.navigator, 'platform', 'get').mockReturnValue('MacIntel')
    render(<PaletteTrigger open={false} onOpen={vi.fn()} />)
    expect(trigger().getAttribute('aria-keyshortcuts')).toBe('Meta+K')
  })

  // Design 4.1: focusing the field opens the palette.
  it('opens when focus lands on it', () => {
    const onOpen = vi.fn()
    render(<PaletteTrigger open={false} onOpen={onOpen} />)
    act(() => trigger().focus())
    expect(onOpen).toHaveBeenCalledTimes(1)
  })

  it('does not reopen when the palette closes with Escape and focus returns to it', async () => {
    const onOpened = vi.fn()
    render(<Beside onOpened={onOpened} />)
    act(() => trigger().focus())
    await settle()
    expect(isOpen()).toBe(true)
    expect(onOpened).toHaveBeenCalledTimes(1)

    // Escape closes; the dialog gives focus back to the field in the same task.
    act(() => {
      fireEvent.keyDown(input(), { key: 'Escape' })
    })
    act(() => trigger().focus())
    await settle()
    expect(isOpen()).toBe(false)
    expect(onOpened).toHaveBeenCalledTimes(1)

    // Still ignored while focus stays on the field; leaving and coming back opens it.
    await settle()
    expect(isOpen()).toBe(false)
    act(() => trigger().blur())
    act(() => trigger().focus())
    await settle()
    expect(isOpen()).toBe(true)
    expect(onOpened).toHaveBeenCalledTimes(2)
  })

  it('opens on focus again after a close that left focus elsewhere', async () => {
    const onOpened = vi.fn()
    render(<Beside onOpened={onOpened} />)
    act(() => trigger().focus())
    await settle()
    act(() => {
      fireEvent.keyDown(input(), { key: 'Escape' })
    })
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 5)) })
    expect(isOpen()).toBe(false)
    act(() => trigger().focus())
    await settle()
    expect(isOpen()).toBe(true)
    expect(onOpened).toHaveBeenCalledTimes(2)
  })

  it('still opens on a click after an Escape close left focus on it', async () => {
    const onOpened = vi.fn()
    render(<Beside onOpened={onOpened} />)
    act(() => trigger().focus())
    await settle()
    act(() => {
      fireEvent.keyDown(input(), { key: 'Escape' })
    })
    act(() => trigger().focus())
    await settle()
    expect(isOpen()).toBe(false)
    fireEvent.click(trigger())
    await settle()
    expect(isOpen()).toBe(true)
    expect(onOpened).toHaveBeenCalledTimes(2)
  })

  it('is an icon button below 720 px: focus alone does not open it, a click does', () => {
    vi.spyOn(window, 'matchMedia').mockImplementation((query: string) => ({ matches: query === '(max-width: 719.98px)' }) as MediaQueryList)
    const onOpen = vi.fn()
    render(<PaletteTrigger open={false} onOpen={onOpen} />)
    act(() => trigger().focus())
    expect(onOpen).not.toHaveBeenCalled()
    fireEvent.click(trigger())
    expect(onOpen).toHaveBeenCalledTimes(1)
  })
})
