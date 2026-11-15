import { StrictMode } from 'react'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Client, ClientPage } from '../../lib/api'
import { live } from '../../lib/live'
import { CleanClients } from './CleanClients'

const apiMocks = vi.hoisted(() => ({ clients: vi.fn(), devices: vi.fn(), clientObservability: vi.fn() }))
vi.mock('../../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

const client = (over: Partial<Client>): Client => ({
  mac: 'aa:bb:cc:dd:ee:ff', name: 'Laptop', first_seen: 1, last_seen: null, blocked: false,
  connection: 'unknown', online: true, scope: 'local', ...over,
})
const page = (clients: Client[], over: Partial<ClientPage> = {}): ClientPage => ({
  clients, total: clients.length, limit: 100, offset: 0,
  facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '', ...over,
})

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const names = () => within(screen.getByRole('region', { name: 'Online clients' }))
  .queryAllByRole('listitem').map((li) => li.textContent ?? '')

beforeEach(() => {
  vi.useFakeTimers()
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.clearAllMocks()
})

async function mount(onShowFull = vi.fn()) {
  render(<CleanClients onShowFull={onShowFull} />)
  await act(async () => {})
  return onShowFull
}

describe('CleanClients', () => {
  it('asks for one page of online clients on this network', async () => {
    apiMocks.clients.mockResolvedValue(page([client({})]))
    await mount()
    expect(apiMocks.clients).toHaveBeenCalledWith({ limit: 100, offset: 0, presence: 'online', connection: '', scope: 'local' })
    expect(apiMocks.devices).not.toHaveBeenCalled()
  })

  it('never lets an older response replace a newer one, whichever finishes first', async () => {
    const first = deferred<ClientPage>()
    const second = deferred<ClientPage>()
    apiMocks.clients.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    await mount()
    expect(apiMocks.clients).toHaveBeenCalledTimes(1)

    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(apiMocks.clients).toHaveBeenCalledTimes(2)

    await act(async () => { second.resolve(page([client({ name: 'Newer reading' })])) })
    expect(names()).toHaveLength(1)
    expect(names()[0]).toContain('Newer reading')

    await act(async () => { first.resolve(page([client({ name: 'Older reading' })])) })
    expect(names()).toHaveLength(1)
    expect(names()[0]).toContain('Newer reading')
    expect(screen.queryByText('Older reading')).toBeNull()
  })

  it('never applies a response requested by an effect run that was cleaned up', async () => {
    const abandoned = deferred<ClientPage>()
    const current = deferred<ClientPage>()
    apiMocks.clients.mockReturnValueOnce(abandoned.promise).mockReturnValueOnce(current.promise)
    render(<StrictMode><CleanClients onShowFull={vi.fn()} /></StrictMode>)
    await act(async () => {})
    expect(apiMocks.clients).toHaveBeenCalledTimes(2)

    await act(async () => { abandoned.resolve(page([client({ name: 'Abandoned reading' })])) })
    expect(screen.queryByText('Abandoned reading')).toBeNull()

    await act(async () => { current.resolve(page([client({ name: 'Current reading' })])) })
    expect(names()[0]).toContain('Current reading')
  })

  it('does not let a slow failure from an older request hide a newer page', async () => {
    const first = deferred<ClientPage>()
    const second = deferred<ClientPage>()
    apiMocks.clients.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    await mount()
    await act(async () => { vi.advanceTimersByTime(30_000) })
    await act(async () => { second.resolve(page([client({ name: 'Newer reading' })])) })
    await act(async () => { first.reject(new Error('timed out')) })
    expect(screen.queryByRole('alert')).toBeNull()
    expect(names()[0]).toContain('Newer reading')
  })

  it('keeps the last good page under an error banner, and clears it when a refresh succeeds', async () => {
    apiMocks.clients
      .mockResolvedValueOnce(page([client({ name: 'Kept laptop' })]))
      .mockRejectedValueOnce(new Error('controller unreachable'))
      .mockResolvedValueOnce(page([client({ name: 'Recovered laptop' })]))
    await mount()
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(within(screen.getByRole('alert')).getByText('controller unreachable')).toBeTruthy()
    expect(names()[0]).toContain('Kept laptop')

    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(screen.queryByRole('alert')).toBeNull()
    expect(names()[0]).toContain('Recovered laptop')
  })

  it('says so when the first load fails, without calling it empty', async () => {
    apiMocks.clients.mockRejectedValue(new Error('controller unreachable'))
    await mount()
    expect(screen.getByRole('alert').textContent).toContain('controller unreachable')
    expect(screen.getByText('Clients could not load.')).toBeTruthy()
    expect(screen.queryByText(/No online clients/)).toBeNull()
  })

  it('shows a loading state before the first response and an empty state for an empty page', async () => {
    const first = deferred<ClientPage>()
    apiMocks.clients.mockReturnValue(first.promise)
    await mount()
    expect(screen.getByText('Loading clients…')).toBeTruthy()
    expect(screen.queryByText(/Showing/)).toBeNull()
    await act(async () => { first.resolve(page([])) })
    expect(screen.queryByText('Loading clients…')).toBeNull()
    expect(screen.getByText(/No online clients/)).toBeTruthy()
  })

  it('describes exactly the listed online set: total, wireless and unknown from the facets, with the offline remainder as a footer hint', async () => {
    apiMocks.clients.mockResolvedValue(page([client({})], {
      total: 850,
      facets: {
        presence: [{ value: 'online', count: 850 }, { value: 'offline', count: 12 }],
        connection: [{ value: 'wireless', count: 40 }, { value: 'unknown', count: 810 }],
        scope: [],
      },
    }))
    await mount()
    const counts = screen.getByLabelText('Client counts').textContent ?? ''
    expect(counts).toBe('850 online · 40 wireless · 810 connection unknown')
    expect(screen.getByRole('status').textContent).toBe('Showing 1 of 850')
    expect(screen.getByText('12 offline clients not listed')).toBeTruthy()
    expect(screen.getByLabelText('Client counts').textContent).not.toContain('offline')
  })

  it('reports a single offline client in the singular, and no hint when none are offline or the facet is absent', async () => {
    const facets = (offline: number) => ({
      presence: [{ value: 'online', count: 1 }, { value: 'offline', count: offline }], connection: [], scope: [],
    })
    apiMocks.clients.mockResolvedValue(page([client({})], { facets: facets(1) }))
    await mount()
    expect(screen.getByText('1 offline client not listed')).toBeTruthy()
    cleanup()

    apiMocks.clients.mockResolvedValue(page([client({})], { facets: facets(0) }))
    await mount()
    expect(screen.queryByText(/not listed/)).toBeNull()
    cleanup()

    apiMocks.clients.mockResolvedValue(page([client({})]))
    await mount()
    expect(screen.queryByText(/not listed/)).toBeNull()
  })

  it('lists as many rows as the online total when the total fits in the page', async () => {
    const rows = [client({ mac: '02:00:00:00:00:c1', name: 'One', connection: 'wireless' }), client({ mac: '02:00:00:00:00:c2', name: 'Two' })]
    apiMocks.clients.mockResolvedValue(page(rows, {
      facets: { presence: [], connection: [{ value: 'wireless', count: 1 }, { value: 'unknown', count: 1 }], scope: [] },
    }))
    await mount()
    expect(names()).toHaveLength(2)
    expect(screen.getByLabelText('Client counts').textContent).toBe('2 online · 1 wireless · 1 connection unknown')
    expect(screen.getByRole('status').textContent).toBe('Showing 2 of 2')
  })

  it('omits a connection part whose facet is absent rather than printing zero, and shows a dash before the first page', async () => {
    const first = deferred<ClientPage>()
    apiMocks.clients.mockReturnValue(first.promise)
    await mount()
    expect(screen.getByLabelText('Client counts').textContent).toBe('— online')
    await act(async () => {
      first.resolve(page([client({})], { facets: { presence: [], connection: [{ value: 'unknown', count: 1 }], scope: [] } }))
    })
    expect(screen.getByLabelText('Client counts').textContent).toBe('1 online · 1 connection unknown')
  })

  it('shows the server note and scope note as one plain line, not as banners', async () => {
    apiMocks.clients.mockResolvedValue(page([client({})], { note: 'No RF readings yet', scope_note: 'Some clients have no address' }))
    const { container } = render(<CleanClients onShowFull={vi.fn()} />)
    await act(async () => {})
    const notes = container.querySelectorAll('.clean-note')
    expect(notes).toHaveLength(1)
    expect(Array.from(notes[0].querySelectorAll('span')).map((s) => s.textContent)).toEqual(['No RF readings yet', 'Some clients have no address'])
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('renders one span per note that is present, and no line when neither is sent', async () => {
    apiMocks.clients.mockResolvedValue(page([client({})], { scope_note: 'Only the scope note' }))
    const { container } = render(<CleanClients onShowFull={vi.fn()} />)
    await act(async () => {})
    expect(Array.from(container.querySelectorAll('.clean-note span')).map((s) => s.textContent)).toEqual(['Only the scope note'])
    cleanup()

    apiMocks.clients.mockResolvedValue(page([client({})]))
    const second = render(<CleanClients onShowFull={vi.fn()} />)
    await act(async () => {})
    expect(second.container.querySelector('.clean-note')).toBeNull()
  })

  it('shows signal only when measured, never infers a cable, and marks blocked clients', async () => {
    apiMocks.clients.mockResolvedValue(page([
      client({ mac: '02:00:00:00:00:a1', name: 'Phone', connection: 'wireless', signal: -57, ipv4: '198.51.100.7' }),
      client({ mac: '02:00:00:00:00:a2', name: 'Printer', connection: 'unknown', blocked: true }),
    ]))
    await mount()
    const [phone, printer] = names()
    expect(phone).toContain('−57 dBm')
    expect(phone).toContain('wireless')
    expect(phone).toContain('198.51.100.7')
    expect(phone).not.toContain('blocked')
    expect(printer).not.toContain('dBm')
    expect(printer).not.toMatch(/\b0\b/)
    expect(printer).not.toContain('wired')
    expect(printer).toContain('blocked')
    expect(printer).toContain('connection unknown')
    expect(screen.getAllByText(/dBm/)).toHaveLength(1)
  })

  it('falls back to the MAC for an unnamed client', async () => {
    apiMocks.clients.mockResolvedValue(page([client({ name: '', mac: '02:00:00:00:00:b1' })]))
    await mount()
    expect(names()[0]).toContain('02:00:00:00:00:b1')
  })

  it('hands over to the Full view from "Show all filters"', async () => {
    apiMocks.clients.mockResolvedValue(page([client({})]))
    const onShowFull = await mount()
    expect(onShowFull).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Show all filters' }))
    expect(onShowFull).toHaveBeenCalledTimes(1)
  })

  it('offers the way to Full even while loading or failed', async () => {
    apiMocks.clients.mockRejectedValue(new Error('down'))
    const onShowFull = await mount()
    fireEvent.click(screen.getByRole('button', { name: 'Show all filters' }))
    expect(onShowFull).toHaveBeenCalledTimes(1)
  })
})

describe('CleanClients observability panel', () => {
  const laptop = client({ mac: '02:00:00:00:00:a1', name: 'Laptop', connection: 'wireless', signal: -50, device_id: 3 })
  const phone = client({ mac: '02:00:00:00:00:a2', name: 'Phone' })
  const gone = client({ mac: '02:00:00:00:00:ff', name: 'Left the page', connection: 'wireless', signal: -40, device_id: 9 })
  const rowFor = (name: string) => screen.getByRole('button', { name: `Open observability for ${name}` })
  const panel = () => screen.queryByRole('region', { name: 'Client observability' })
  const title = (name: string) => screen.queryByText(`Client observability · ${name}`)
  const closeButton = () => screen.getByRole('button', { name: 'Close client observability' })
  const settle = () => act(async () => { vi.advanceTimersByTime(20) })

  beforeEach(() => {
    // Never answers: the panel stays in its real "loading" state without faked data.
    apiMocks.clients.mockReset()
    apiMocks.clientObservability.mockReset()
    apiMocks.clientObservability.mockReturnValue(new Promise(() => {}))
    apiMocks.clients.mockResolvedValue(page([laptop, phone]))
    vi.spyOn(live, 'watch').mockReturnValue(() => {})
  })
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('makes every row a button named for the client, shows no panel until one is opened, and keeps the row text', async () => {
    await mount()
    expect(panel()).toBeNull()
    expect(screen.getAllByRole('button', { name: /^Open observability for / }).map((b) => b.getAttribute('aria-label')))
      .toEqual(['Open observability for Laptop', 'Open observability for Phone'])
    expect(names()[0]).toContain('−50 dBm')
    expect(apiMocks.clientObservability).not.toHaveBeenCalled()
  })

  it('names an unnamed client by its MAC', async () => {
    apiMocks.clients.mockResolvedValue(page([client({ name: '', mac: '02:00:00:00:00:b1' })]))
    await mount()
    expect(rowFor('02:00:00:00:00:b1')).toBeTruthy()
  })

  it('opens ClientObservability for the clicked client, and another row switches it to that client', async () => {
    await mount()
    fireEvent.click(rowFor('Laptop'))
    expect(panel()).toBeTruthy()
    expect(title('Laptop')).toBeTruthy()
    expect(apiMocks.clientObservability).toHaveBeenCalledTimes(1)
    expect(apiMocks.clientObservability.mock.calls[0][0]).toBe(laptop.mac)
    // The list stays usable beside the open panel.
    expect(names()).toHaveLength(2)

    fireEvent.click(rowFor('Phone'))
    expect(title('Phone')).toBeTruthy()
    expect(title('Laptop')).toBeNull()
    expect(apiMocks.clientObservability.mock.calls.at(-1)![0]).toBe(phone.mac)
  })

  it('returns focus to the row that opened it when the panel closes', async () => {
    await mount()
    const row = rowFor('Laptop')
    row.focus()
    fireEvent.click(row)
    await settle()
    expect(document.activeElement).toBe(closeButton())
    fireEvent.click(closeButton())
    expect(panel()).toBeNull()
    expect(document.activeElement).toBe(row)
  })

  it('also returns focus to the row when the browser did not focus the button on click, and on Escape', async () => {
    await mount()
    const row = rowFor('Phone')
    fireEvent.click(row)
    expect(document.activeElement).toBe(document.body)
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(panel()).toBeNull()
    expect(document.activeElement).toBe(row)
  })

  it('keeps the open client in step with each refresh, and keeps showing it when it leaves the page', async () => {
    apiMocks.clients
      .mockResolvedValueOnce(page([laptop, phone]))
      .mockResolvedValueOnce(page([{ ...laptop, name: 'Laptop (renamed)' }, phone]))
      .mockResolvedValueOnce(page([phone]))
    await mount()
    fireEvent.click(rowFor('Laptop'))

    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(title('Laptop (renamed)')).toBeTruthy()
    expect(apiMocks.clientObservability).toHaveBeenCalledTimes(1)

    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(screen.queryByRole('button', { name: 'Open observability for Laptop (renamed)' })).toBeNull()
    expect(title('Laptop (renamed)')).toBeTruthy()
    expect(apiMocks.clientObservability).toHaveBeenCalledTimes(1)
  })

  it('falls back to the heading when the opener row left the page and the panel closes', async () => {
    render(<h1>Client Devices</h1>) // the shell provides the real page heading
    apiMocks.clients
      .mockResolvedValueOnce(page([laptop, phone]))
      .mockResolvedValueOnce(page([phone]))
    await mount()
    fireEvent.click(rowFor('Laptop'))
    await act(async () => { vi.advanceTimersByTime(30_000) })
    fireEvent.click(closeButton())
    expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Client Devices' }))
    expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
  })

  describe('open request', () => {
    it('has the panel in the first render when the request is present at mount, and reports it once', async () => {
      apiMocks.clients.mockReturnValue(new Promise(() => {}))
      const handled = vi.fn()
      render(<CleanClients onShowFull={vi.fn()} openClient={gone} onOpenClientHandled={handled} />)
      expect(title('Left the page')).toBeTruthy()
      expect(apiMocks.clientObservability).toHaveBeenCalledTimes(1)
      expect(apiMocks.clientObservability.mock.calls[0][0]).toBe(gone.mac)
      expect(handled).toHaveBeenCalledTimes(1)
    })

    it('reports the request once under StrictMode, which runs mount effects twice', async () => {
      const handled = vi.fn()
      render(<StrictMode><CleanClients onShowFull={vi.fn()} openClient={laptop} onOpenClientHandled={handled} /></StrictMode>)
      await act(async () => {})
      expect(title('Laptop')).toBeTruthy()
      expect(handled).toHaveBeenCalledTimes(1)
    })

    it('keeps a requested client that is not on the loaded page, and follows it when it is, matching MAC case-insensitively', async () => {
      const view = render(<CleanClients onShowFull={vi.fn()} openClient={gone} />)
      await act(async () => {})
      expect(title('Left the page')).toBeTruthy()
      view.unmount()

      render(<CleanClients onShowFull={vi.fn()} openClient={{ ...laptop, mac: laptop.mac.toUpperCase(), name: 'Stale name' }} />)
      expect(title('Stale name')).toBeTruthy()
      await act(async () => {})
      expect(title('Laptop')).toBeTruthy()
    })

    it('opens, and switches, when the request changes later; null does nothing', async () => {
      const handled = vi.fn()
      const view = render(<CleanClients onShowFull={vi.fn()} openClient={null} onOpenClientHandled={handled} />)
      await act(async () => {})
      expect(panel()).toBeNull()
      expect(handled).not.toHaveBeenCalled()
      view.rerender(<CleanClients onShowFull={vi.fn()} openClient={laptop} onOpenClientHandled={handled} />)
      expect(title('Laptop')).toBeTruthy()
      expect(handled).toHaveBeenCalledTimes(1)
      view.rerender(<CleanClients onShowFull={vi.fn()} openClient={phone} onOpenClientHandled={handled} />)
      expect(title('Phone')).toBeTruthy()
      expect(title('Laptop')).toBeNull()
      expect(handled).toHaveBeenCalledTimes(2)
    })

    it('does not leave focus on the body when a requested panel closes: the client row if listed, else the heading', async () => {
      render(<h1>Client Devices</h1>) // the shell provides the real page heading
      const view = render(<CleanClients onShowFull={vi.fn()} openClient={laptop} />)
      await act(async () => {})
      fireEvent.click(closeButton())
      expect(document.activeElement).toBe(rowFor('Laptop'))
      view.unmount()

      render(<CleanClients onShowFull={vi.fn()} openClient={gone} />)
      await act(async () => {})
      fireEvent.click(closeButton())
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Client Devices' }))
      expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
    })
  })
})
