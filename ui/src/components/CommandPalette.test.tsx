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
    usePaletteShortcut(() => setOpen((value) => !value), enabled)
    return <>
      <input aria-label="A text field" />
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
})

describe('PaletteTrigger', () => {
  afterEach(() => vi.restoreAllMocks())

  it('is a button named Search that shows the shortcut and opens the palette', () => {
    vi.spyOn(window.navigator, 'platform', 'get').mockReturnValue('Linux x86_64')
    const onOpen = vi.fn()
    render(<PaletteTrigger onOpen={onOpen} />)
    const button = screen.getByRole('button', { name: 'Search' })
    expect(button.getAttribute('aria-keyshortcuts')).toBe('Control+K')
    expect(button.textContent).toContain('Ctrl K')
    fireEvent.click(button)
    expect(onOpen).toHaveBeenCalledTimes(1)
  })
})
