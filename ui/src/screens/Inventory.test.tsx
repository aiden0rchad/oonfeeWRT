import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { renderToString } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Device, Client, ClientPage } from '../lib/api'
import { live } from '../lib/live'
import { Devices } from './Devices'
import { Clients } from './Clients'

const apiMocks = vi.hoisted(() => ({
  clients: vi.fn(), devices: vi.fn(), device: vi.fn(), deviceSeries: vi.fn(), overhead: vi.fn(), clientObservability: vi.fn(),
}))
vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

const gateway: Device = {
  id: 1, mac: '02:00:00:00:00:01', name: 'Office gateway', host: '192.0.2.1', role: 'gateway',
  functions: ['gateway', 'ap', 'switch'], adopted: true, adopted_at: 1, class: null,
  firmware: 'OpenWrt 24.10.2', last_seen: 1, poll_state: 'ready', status: 'online',
}
const accessPoint: Device = {
  ...gateway, id: 2, mac: '02:00:00:00:00:02', name: 'Studio access point', host: '192.0.2.2',
  functions: ['ap'], role: 'ap', management_mode: 'monitor_only', status: 'offline', firmware: '', last_seen: null,
}

beforeEach(() => {
  vi.clearAllMocks()
  apiMocks.devices.mockResolvedValue({ devices: [gateway, accessPoint] })
})

describe('Device inventory presentation', () => {
  it('opens with illustrated cards and only known device facts', () => {
    render(<Devices devices={[gateway, accessPoint]} />)
    expect(screen.getByRole('button', { name: 'Cards' }).getAttribute('aria-pressed')).toBe('true')
    const card = screen.getByRole('button', { name: 'Open device Studio access point' })
    expect(within(card).getByText('Monitor only')).toBeTruthy()
    expect(within(card).getByText('Not read yet')).toBeTruthy()
    expect(within(card).getByText('Not polled yet')).toBeTruthy()
    expect(within(card).getByText('offline')).toBeTruthy()
    expect(card.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true')
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('combines full-inventory search and status filtering, with a clear reset', () => {
    render(<Devices devices={[gateway, accessPoint]} />)
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search devices' }), { target: { value: '24.10' } })
    expect(screen.getByRole('status').textContent).toBe('Showing 1 of 2 devices')
    expect(screen.queryByRole('button', { name: 'Open device Studio access point' })).toBeNull()
    fireEvent.change(screen.getByRole('combobox', { name: 'Status' }), { target: { value: 'offline' } })
    expect(screen.getByText('No devices match your search and status filters.')).toBeTruthy()
    expect(screen.queryByText('No devices yet. Adopt one to get started.')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }))
    expect(screen.getByRole('button', { name: 'Open device Office gateway' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Open device Studio access point' })).toBeTruthy()
  })

  it('matches function and address facts without classifying from names', () => {
    render(<Devices devices={[gateway, accessPoint]} />)
    const search = screen.getByRole('searchbox', { name: 'Search devices' })
    fireEvent.change(search, { target: { value: '192.0.2.2' } })
    expect(screen.getByRole('status').textContent).toBe('Showing 1 of 2 devices')
    fireEvent.change(search, { target: { value: 'switch' } })
    expect(screen.getByRole('button', { name: 'Open device Office gateway' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Open device Studio access point' })).toBeNull()
  })

  it('persists list presentation and keeps the filtered table row count truthful', () => {
    const first = render(<Devices devices={[gateway, accessPoint]} />)
    fireEvent.click(screen.getByRole('button', { name: 'List' }))
    expect(localStorage.getItem('oonfeewrt:devices:view')).toBe('list')
    fireEvent.change(screen.getByRole('combobox', { name: 'Status' }), { target: { value: 'online' } })
    expect(screen.getByRole('table', { name: 'Managed devices' }).getAttribute('aria-rowcount')).toBe('2')
    expect(screen.getByText(/Customize columns/)).toBeTruthy()
    first.unmount()
    render(<Devices devices={[gateway, accessPoint]} />)
    expect(screen.getByRole('button', { name: 'List' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('table', { name: 'Managed devices' })).toBeTruthy()
  })

  it('defaults safely when the saved preference is invalid or storage is unavailable', () => {
    localStorage.setItem('oonfeewrt:devices:view', 'unexpected')
    const first = render(<Devices devices={[]} />)
    expect(screen.getByRole('button', { name: 'Cards' }).getAttribute('aria-pressed')).toBe('true')
    first.unmount()
    const read = vi.spyOn(localStorage, 'getItem').mockImplementation(() => { throw new Error('disabled') })
    const write = vi.spyOn(localStorage, 'setItem').mockImplementation(() => { throw new Error('disabled') })
    try {
      render(<Devices devices={[gateway]} />)
      fireEvent.click(screen.getByRole('button', { name: 'List' }))
      expect(screen.getByRole('table', { name: 'Managed devices' })).toBeTruthy()
    } finally { read.mockRestore(); write.mockRestore() }
  })

  it('does not turn unresolved summary counts into zero and explains retained data', () => {
    const view = render(<Devices devices={[]} devicesLoaded={false} />)
    const summary = screen.getByLabelText('Device inventory summary')
    expect(summary.querySelectorAll('strong')).toHaveLength(4)
    expect([...summary.querySelectorAll('strong')].every((node) => node.textContent === '—')).toBe(true)
    view.rerender(<Devices devices={[gateway]} devicesLoaded devicesError="Controller unreachable" />)
    expect(screen.getByText(/Showing the last successful inventory/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Open device Office gateway' })).toBeTruthy()
  })
})

describe('Client inventory presentation', () => {
  it('distinguishes server-wide matching totals from measured rows on the current page', async () => {
    const page: ClientPage = {
      clients: [{ mac: '02:00:00:00:10:01', name: 'Kitchen sensor', ipv4: '192.0.2.10', first_seen: 1, last_seen: 2,
        online: true, blocked: false, connection: 'unknown', scope: 'local' }],
      total: 850, limit: 500, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: 'No RF readings', scope_note: '',
    }
    apiMocks.clients.mockResolvedValue(page)
    render(<Clients />)
    await waitFor(() => expect(screen.getByText('Kitchen sensor')).toBeTruthy())
    const summary = screen.getByLabelText('Client inventory summary')
    expect(within(summary).getByText('Matching clients').parentElement?.textContent).toContain('850')
    expect(within(summary).getByText('On this page').parentElement?.textContent).toContain('1')
    expect(within(summary).getByText('Signal readings').parentElement?.textContent).toContain('0')
    expect(within(screen.getByRole('table', { name: 'Client devices' })).queryByText('wired')).toBeNull()
    expect(screen.getByRole('button', { name: 'Open observability for Kitchen sensor' })).toBeTruthy()
    expect(apiMocks.clients).toHaveBeenCalledWith({ limit: 500, offset: 0, presence: 'online', connection: '', scope: 'local' })
  })
})

// A request from outside (the command palette) to open one item. The real
// panels are used; their data requests stay pending, which is a real state
// ("Loading…") and keeps the panels mounted without any data to fake.
describe('Opening an item on request', () => {
  const found: Client = {
    mac: '02:00:00:00:10:01', name: 'Kitchen sensor', ipv4: '192.0.2.10', first_seen: 1, last_seen: 2,
    online: true, blocked: false, connection: 'wireless', scope: 'local', device_id: 2, signal: -61,
  }
  const absent: Client = { ...found, mac: '02:00:00:00:10:99', name: 'Left the page', device_id: 1 }
  const clientPage = (clients: Client[]): ClientPage => ({
    clients, total: clients.length, limit: 500, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
  })
  const deviceDialog = () => screen.queryByRole('dialog', { name: 'Device' })
  const observabilityTitle = (text: string) => screen.queryByText(`Client observability · ${text}`)

  beforeEach(() => {
    apiMocks.device.mockReturnValue(new Promise(() => {}))
    apiMocks.deviceSeries.mockReturnValue(new Promise(() => {}))
    apiMocks.overhead.mockReturnValue(new Promise(() => {}))
    apiMocks.clientObservability.mockReturnValue(new Promise(() => {}))
    apiMocks.clients.mockResolvedValue(clientPage([found]))
    vi.spyOn(live, 'watch').mockReturnValue(() => {})
    vi.spyOn(live, 'on').mockReturnValue(() => {})
  })
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  describe('Devices', () => {
    it('renders the panel in the very first render when the request is present at mount, and reports it once', () => {
      expect(renderToString(<Devices devices={[gateway, accessPoint]} openDeviceID={2} />)).toContain('role="dialog"')
      const handled = vi.fn()
      render(<Devices devices={[gateway, accessPoint]} openDeviceID={2} onOpenDeviceHandled={handled} />)
      expect(deviceDialog()).toBeTruthy()
      expect(apiMocks.device).toHaveBeenCalledTimes(1)
      expect(apiMocks.device).toHaveBeenCalledWith(2)
      expect(handled).toHaveBeenCalledTimes(1)
    })

    it('opens, and switches, when the request changes later; a repeat of the same id is not re-reported', () => {
      const handled = vi.fn()
      const view = render(<Devices devices={[gateway, accessPoint]} onOpenDeviceHandled={handled} />)
      expect(deviceDialog()).toBeNull()
      view.rerender(<Devices devices={[gateway, accessPoint]} openDeviceID={1} onOpenDeviceHandled={handled} />)
      expect(apiMocks.device).toHaveBeenLastCalledWith(1)
      expect(handled).toHaveBeenCalledTimes(1)
      view.rerender(<Devices devices={[gateway, accessPoint]} openDeviceID={1} onOpenDeviceHandled={() => handled()} />)
      expect(handled).toHaveBeenCalledTimes(1)
      view.rerender(<Devices devices={[gateway, accessPoint]} openDeviceID={2} onOpenDeviceHandled={handled} />)
      expect(apiMocks.device).toHaveBeenLastCalledWith(2)
      expect(handled).toHaveBeenCalledTimes(2)
      expect(screen.getAllByRole('dialog')).toHaveLength(1)
    })

    it('opens the same device again once the caller has cleared the request, and does nothing for null', () => {
      const handled = vi.fn()
      const view = render(<Devices devices={[gateway]} openDeviceID={null} onOpenDeviceHandled={handled} />)
      expect(deviceDialog()).toBeNull()
      expect(handled).not.toHaveBeenCalled()
      view.rerender(<Devices devices={[gateway]} openDeviceID={1} onOpenDeviceHandled={handled} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(deviceDialog()).toBeNull()
      view.rerender(<Devices devices={[gateway]} openDeviceID={null} onOpenDeviceHandled={handled} />)
      view.rerender(<Devices devices={[gateway]} openDeviceID={1} onOpenDeviceHandled={handled} />)
      expect(deviceDialog()).toBeTruthy()
      expect(handled).toHaveBeenCalledTimes(2)
    })

    it('passes an id the inventory does not list through unchanged', () => {
      render(<Devices devices={[gateway]} openDeviceID={404} />)
      expect(apiMocks.device).toHaveBeenCalledWith(404)
      expect(deviceDialog()).toBeTruthy()
    })

    it('does not leave focus on the body when a requested panel closes: the device button if listed, else the heading', () => {
      render(<h1>Devices</h1>) // the shell provides the real page heading
      const view = render(<Devices devices={[gateway, accessPoint]} openDeviceID={2} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Open device Studio access point' }))
      view.unmount()

      render(<Devices devices={[gateway]} openDeviceID={404} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Devices' }))
      expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
    })

    it('leaves a panel opened by a click to hand focus back itself, and adds no attributes without a request', () => {
      render(<h1>Devices</h1>) // the shell provides the real page heading
      render(<Devices devices={[gateway]} />)
      const card = screen.getByRole('button', { name: 'Open device Office gateway' })
      card.focus()
      fireEvent.click(card)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(card)
      expect(screen.getByRole('heading', { level: 1 }).hasAttribute('tabindex')).toBe(false)
    })
  })

  describe('Clients', () => {
    it('opens the observability panel for the request at mount, even before its page has loaded, and reports it once', async () => {
      const handled = vi.fn()
      render(<Clients openClient={absent} onOpenClientHandled={handled} />)
      expect(observabilityTitle('Left the page')).toBeTruthy()
      expect(apiMocks.clientObservability).toHaveBeenCalledTimes(1)
      expect(apiMocks.clientObservability.mock.calls[0][0]).toBe(absent.mac)
      expect(handled).toHaveBeenCalledTimes(1)
      // The page that then loads does not list it: it stays, as any client that left the page does.
      await waitFor(() => expect(screen.getByText('Kitchen sensor')).toBeTruthy())
      expect(observabilityTitle('Left the page')).toBeTruthy()
      expect(handled).toHaveBeenCalledTimes(1)
    })

    it('follows the loaded page when the requested client is on it, matching MAC case-insensitively', async () => {
      render(<Clients openClient={{ ...found, mac: found.mac.toUpperCase(), name: 'Stale name' }} />)
      expect(observabilityTitle('Stale name')).toBeTruthy()
      await waitFor(() => expect(observabilityTitle('Kitchen sensor')).toBeTruthy())
    })

    it('opens, and switches, when the request changes later', async () => {
      const handled = vi.fn()
      const view = render(<Clients onOpenClientHandled={handled} />)
      await waitFor(() => expect(screen.getByText('Kitchen sensor')).toBeTruthy())
      expect(screen.queryByRole('button', { name: 'Close client observability' })).toBeNull()
      view.rerender(<Clients openClient={found} onOpenClientHandled={handled} />)
      expect(observabilityTitle('Kitchen sensor')).toBeTruthy()
      expect(handled).toHaveBeenCalledTimes(1)
      view.rerender(<Clients openClient={absent} onOpenClientHandled={handled} />)
      expect(observabilityTitle('Left the page')).toBeTruthy()
      expect(observabilityTitle('Kitchen sensor')).toBeNull()
      expect(handled).toHaveBeenCalledTimes(2)
    })

    it('does not leave focus on the body when a requested panel closes: the client button if listed, else the heading', async () => {
      render(<h1>Client Devices</h1>) // the shell provides the real page heading
      const view = render(<Clients openClient={found} />)
      await waitFor(() => expect(screen.getByRole('button', { name: 'Open observability for Kitchen sensor' })).toBeTruthy())
      fireEvent.click(screen.getByRole('button', { name: 'Close client observability' }))
      expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Open observability for Kitchen sensor' }))
      view.unmount()

      render(<Clients openClient={absent} />)
      await waitFor(() => expect(screen.getByText('Kitchen sensor')).toBeTruthy())
      fireEvent.click(screen.getByRole('button', { name: 'Close client observability' }))
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Client Devices' }))
      expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
    })
  })
})
