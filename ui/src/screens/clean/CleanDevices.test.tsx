import { StrictMode } from 'react'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Client, ClientPage, Dashboard, Device } from '../../lib/api'
import { live } from '../../lib/live'
import { CleanDevices } from './CleanDevices'

const apiMocks = vi.hoisted(() => ({ clients: vi.fn(), focus: vi.fn() }))
vi.mock('../../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})

// The real panel holds a live focus lease and fetches detail; a probe lets the
// test observe exactly when it is mounted and with which props.
const panelMounts = vi.hoisted(() => ({ mounted: vi.fn(), unmounted: vi.fn() }))
vi.mock('../Devices', async (importOriginal) => {
  const { useEffect } = await import('react')
  const original = await importOriginal<typeof import('../Devices')>()
  return {
    ...original,
    DeviceDetailPanel: ({ id, onClose, onRemoved }: { id: number; onClose: () => void; onRemoved: () => void }) => {
      useEffect(() => {
        panelMounts.mounted(id)
        return () => panelMounts.unmounted(id)
      }, [id])
      return <div role="dialog" aria-label={`probe ${id}`}>
        <button type="button" onClick={onClose}>probe close</button>
        <button type="button" onClick={onRemoved}>probe remove</button>
      </div>
    },
  }
})

const base: Device = {
  id: 1, mac: '02:00:00:00:00:01', name: 'Gateway', host: '192.0.2.1', role: 'gateway',
  adopted: true, adopted_at: 1, class: null, firmware: 'OpenWrt', last_seen: Math.floor(Date.now() / 1000) - 30,
  poll_state: 'ready', status: 'online',
}
const device = (over: Partial<Device>): Device => ({ ...base, ...over })

const online = device({ id: 1, name: 'Healthy gateway' })
const offline = device({ id: 2, mac: '02:00:00:00:00:02', name: 'Dead AP', host: '192.0.2.2', status: 'offline' })
const pending = device({ id: 3, mac: '02:00:00:00:00:03', name: 'Fresh switch', host: '192.0.2.3', status: 'pending', last_seen: null })
const unknown = device({ id: 4, mac: '02:00:00:00:00:04', name: '', host: '192.0.2.4', status: 'unknown' })
const modeError = device({ id: 5, mac: '02:00:00:00:00:05', name: 'Odd router', host: '192.0.2.5', management_mode_error: 'mode is corrupt' })

const section = (name: string) => screen.getByRole('region', { name: new RegExp(`^${name}`) })
const rowNames = (el: HTMLElement) => within(el).queryAllByRole('button').map((b) => b.textContent ?? '')
const rowFor = (name: RegExp) => within(section('All devices')).getByRole('button', { name })
const cell = (row: HTMLElement, col: string) => row.querySelector(`[data-col="${col}"]`)?.textContent ?? null

const wirelessClient = (over: Partial<Client>): Client => ({
  mac: '02:00:00:00:01:01', name: 'Phone', first_seen: 1, last_seen: null, blocked: false,
  connection: 'wireless', online: true, scope: 'local', device_id: 1, ...over,
})
const clientPage = (clients: Client[], over: Partial<ClientPage> = {}): ClientPage => ({
  clients, total: clients.length, limit: 500, offset: 0,
  facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '', ...over,
})
function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

beforeEach(() => {
  // Synchronous tests never see a client count unless they ask for one.
  apiMocks.clients.mockReturnValue(new Promise(() => {}))
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.clearAllMocks()
})

describe('CleanDevices', () => {
  it('lists every non-online or mode-error device under Needs attention and keeps the full inventory below', () => {
    render(<CleanDevices devices={[online, offline, pending, unknown, modeError]} />)
    const attention = section('Needs attention')
    const all = section('All devices')
    const attentionText = rowNames(attention)
    expect(attentionText).toHaveLength(4)
    expect(attentionText.some((t) => t.includes('Healthy gateway'))).toBe(false)
    for (const name of ['Dead AP', 'Fresh switch', 'Odd router', '02:00:00:00:00:04']) {
      expect(attentionText.some((t) => t.includes(name))).toBe(true)
    }
    expect(rowNames(all)).toHaveLength(5)
    expect(rowNames(all).some((t) => t.includes('Healthy gateway'))).toBe(true)
  })

  it('counts each status and reports devices never polled and invalid management mode in the row', () => {
    render(<CleanDevices devices={[online, offline, pending, unknown, modeError]} />)
    const counts = screen.getByLabelText('Device status counts').textContent ?? ''
    expect(counts).toMatch(/online 2/)
    expect(counts).toMatch(/offline 1/)
    expect(counts).toMatch(/pending 1/)
    expect(counts).toMatch(/unknown 1/)

    const pendingRow = rowNames(section('All devices')).find((t) => t.includes('Fresh switch'))!
    expect(pendingRow).toContain('Not polled yet')
    expect(pendingRow).not.toContain('never')
    const errorRow = rowNames(section('All devices')).find((t) => t.includes('Odd router'))!
    expect(errorRow).toContain('Invalid management mode')
    const healthyRow = rowNames(section('All devices')).find((t) => t.includes('Healthy gateway'))!
    expect(healthyRow).not.toContain('Invalid management mode')
    expect(healthyRow).toMatch(/Seen \d+ s ago/)
  })

  it('shows an all-clear in Needs attention when every device is healthy', () => {
    render(<CleanDevices devices={[online]} />)
    expect(rowNames(section('Needs attention'))).toHaveLength(0)
    expect(rowNames(section('All devices'))).toHaveLength(1)
  })

  it('searches name, MAC and address case-insensitively across both sections', () => {
    render(<CleanDevices devices={[online, offline, pending]} />)
    const search = screen.getByRole('searchbox', { name: 'Search devices' })
    fireEvent.change(search, { target: { value: 'DEAD' } })
    expect(rowNames(section('All devices'))).toHaveLength(1)
    fireEvent.change(search, { target: { value: '02:00:00:00:00:03' } })
    expect(rowNames(section('All devices'))[0]).toContain('Fresh switch')
    fireEvent.change(search, { target: { value: '192.0.2.1' } })
    expect(rowNames(section('All devices'))[0]).toContain('Healthy gateway')
    expect(rowNames(section('Needs attention'))).toHaveLength(0)
    fireEvent.change(search, { target: { value: 'no such device' } })
    expect(screen.queryByRole('region', { name: /All devices/ })).toBeNull()
    expect(screen.getByText(/No devices match/)).toBeTruthy()
    // The search stays usable so the filter can be cleared.
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search devices' }), { target: { value: '' } })
    expect(rowNames(section('All devices'))).toHaveLength(3)
  })

  it('mounts the detail panel only after a row is opened, for that device, and returns focus on close', () => {
    render(<CleanDevices devices={[online, offline]} />)
    expect(panelMounts.mounted).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).toBeNull()

    const row = within(section('All devices')).getByRole('button', { name: /Dead AP/ })
    fireEvent.click(row)
    expect(panelMounts.mounted).toHaveBeenCalledTimes(1)
    expect(panelMounts.mounted).toHaveBeenCalledWith(2)
    expect(screen.getByRole('dialog', { name: 'probe 2' })).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'probe close' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(panelMounts.unmounted).toHaveBeenCalledWith(2)
    expect(document.activeElement).toBe(row)
  })

  it('closes the panel and asks for a refresh when the device is removed', () => {
    const onChanged = vi.fn()
    render(<CleanDevices devices={[online]} onChanged={onChanged} />)
    fireEvent.click(within(section('All devices')).getByRole('button', { name: /Healthy gateway/ }))
    fireEvent.click(screen.getByRole('button', { name: 'probe remove' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(onChanged).toHaveBeenCalledTimes(1)
  })

  it('offers adoption only when the host can adopt', () => {
    const onAdopt = vi.fn()
    const view = render(<CleanDevices devices={[online]} />)
    expect(screen.queryByRole('button', { name: 'Adopt a device' })).toBeNull()
    view.rerender(<CleanDevices devices={[online]} onAdopt={onAdopt} />)
    fireEvent.click(screen.getByRole('button', { name: 'Adopt a device' }))
    expect(onAdopt).toHaveBeenCalledTimes(1)
  })

  it('keeps the last inventory visible under a stale-inventory banner when a refresh failed', () => {
    render(<CleanDevices devices={[offline]} devicesError="Controller unreachable" />)
    expect(screen.getByText(/Showing the last successful inventory.*Controller unreachable/)).toBeTruthy()
    expect(rowNames(section('All devices'))).toHaveLength(1)
  })

  it('does not present unresolved counts as zero while loading, and reports an unavailable inventory', () => {
    const view = render(<CleanDevices devices={[]} devicesLoaded={false} />)
    expect(screen.getByText('Loading devices…')).toBeTruthy()
    expect(screen.getByLabelText('Device status counts').textContent).not.toMatch(/\b0\b/)
    expect(screen.queryByText(/No devices yet/)).toBeNull()

    view.rerender(<CleanDevices devices={[]} devicesLoaded={false} devicesError="Controller unreachable" />)
    expect(screen.queryByText('Loading devices…')).toBeNull()
    expect(screen.getByText(/Device inventory is unavailable.*Controller unreachable/)).toBeTruthy()
    expect(screen.queryByText(/No devices yet/)).toBeNull()
  })

  it('distinguishes an empty inventory from an empty last-known inventory', () => {
    const view = render(<CleanDevices devices={[]} />)
    expect(screen.getByText(/No devices yet/)).toBeTruthy()
    view.rerender(<CleanDevices devices={[]} devicesError="Controller unreachable" />)
    expect(screen.getByText(/No devices were present in the last successful inventory/)).toBeTruthy()
  })

  it('shows functions with the legacy role fallback, and firmware only when it is reported', () => {
    const legacyAP = device({ id: 11, mac: '02:00:00:00:00:11', name: 'Legacy AP', role: 'ap', firmware: '' })
    const explicit = device({ id: 12, mac: '02:00:00:00:00:12', name: 'Explicit switch', role: 'gateway', functions: ['switch'], firmware: 'OpenWrt 25.12.0' })
    const invalid = device({ id: 13, mac: '02:00:00:00:00:13', name: 'Broken record', functions: [] })
    render(<CleanDevices devices={[online, legacyAP, explicit, invalid]} />)

    expect(cell(rowFor(/Healthy gateway/), 'functions')).toBe('Gateway · AP · Switch')
    expect(cell(rowFor(/Healthy gateway/), 'firmware')).toBe('OpenWrt')
    expect(cell(rowFor(/Legacy AP/), 'functions')).toBe('AP · Switch')
    expect(cell(rowFor(/Legacy AP/), 'firmware')).toBeNull()
    // Explicit functions win over the role; an empty list is an invalid record, not a guess.
    expect(cell(rowFor(/Explicit switch/), 'functions')).toBe('Switch')
    expect(cell(rowFor(/Explicit switch/), 'firmware')).toBe('OpenWrt 25.12.0')
    expect(cell(rowFor(/Broken record/), 'functions')).toBe('None — invalid record')
  })

  it('puts the invalid-management-mode flag beside the name and the last-seen text in its own cell', () => {
    render(<CleanDevices devices={[modeError, pending]} />)
    const flagged = rowFor(/Odd router/)
    expect(flagged.querySelector('.clean-row-main .clean-flag')?.textContent).toBe('Invalid management mode')
    expect(flagged.querySelector('.clean-row-meta .clean-flag')).toBeNull()
    expect(cell(rowFor(/Fresh switch/), 'seen')).toBe('Not polled yet')
    expect(cell(flagged, 'seen')).toMatch(/^Seen \d+ s ago$/)
  })

  describe('dashboard gateway facts (uplinks)', () => {
    const gateway = device({ id: 20, mac: '02:00:00:00:00:20', name: 'Edge router', host: '192.0.2.20' })
    const uplink = (over: Partial<Dashboard['gateway_uplinks'][number]>): Dashboard['gateway_uplinks'][number] =>
      ({ device_id: 20, name: 'Edge router', state: 'up', ...over })
    const attentionRow = (name: RegExp) => within(section('Needs attention')).getByRole('button', { name })

    it('lists an online gateway with no WAN route under Needs attention with a flag', () => {
      render(<CleanDevices devices={[online, gateway]} uplinks={[uplink({ state: 'missing' })]} />)
      expect(section('Needs attention').textContent).toContain('Needs attention (1)')
      expect(rowNames(section('Needs attention'))).toHaveLength(1)
      expect(attentionRow(/Edge router/).querySelector('.clean-row-main .clean-flag')?.textContent).toBe('No active WAN route')
      expect(rowFor(/Healthy gateway/).querySelector('.clean-flag')).toBeNull()
    })

    it('lists a function_error gateway with the reason as the flag title', () => {
      render(<CleanDevices devices={[gateway]} uplinks={[uplink({ state: 'unknown', function_error: 'no functions stored' })]} />)
      const flag = attentionRow(/Edge router/).querySelector('.clean-row-main .clean-flag')
      expect(flag?.textContent).toBe('Invalid gateway configuration')
      expect(flag?.getAttribute('title')).toBe('no functions stored')
      // An invalid row is never also reported as a missing route.
      expect(attentionRow(/Edge router/).textContent).not.toContain('No active WAN route')
    })

    it('shows one flag when the uplink only repeats the device management-mode error, and both when it adds a reason', () => {
      const view = render(<CleanDevices devices={[modeError]} uplinks={[uplink({ device_id: 5, management_mode_error: 'mode is corrupt' })]} />)
      let flags = [...attentionRow(/Odd router/).querySelectorAll('.clean-flag')].map((f) => f.textContent)
      expect(flags).toEqual(['Invalid management mode'])

      view.rerender(<CleanDevices devices={[modeError]} uplinks={[uplink({ device_id: 5, management_mode_error: 'mode is corrupt', function_error: 'bad functions' })]} />)
      const row = attentionRow(/Odd router/)
      flags = [...row.querySelectorAll('.clean-flag')].map((f) => f.textContent)
      expect(flags).toEqual(['Invalid management mode', 'Invalid gateway configuration'])
      expect(row.querySelectorAll('.clean-flag')[1].getAttribute('title')).toBe('mode is corrupt; bad functions')
    })

    it('behaves exactly as before without uplinks', () => {
      for (const props of [{}, { uplinks: undefined }, { uplinks: null }]) {
        render(<CleanDevices devices={[online, gateway, modeError]} {...props} />)
        expect(rowNames(section('Needs attention'))).toHaveLength(1)
        expect(section('Needs attention').textContent).toContain('Needs attention (1)')
        // The one mode-error row appears in both sections; nothing else is flagged.
        expect([...document.querySelectorAll('.clean-flag')].map((f) => f.textContent)).toEqual(['Invalid management mode', 'Invalid management mode'])
        cleanup()
      }
    })

    it('adds nothing for up, unknown or monitor-only uplinks', () => {
      render(<CleanDevices devices={[online, gateway]} uplinks={[
        uplink({ state: 'up' }),
        uplink({ device_id: 1, state: 'unknown' }),
        uplink({ device_id: 20, state: 'missing', management_mode: 'monitor_only' }),
      ]} />)
      expect(rowNames(section('Needs attention'))).toHaveLength(0)
      expect(section('Needs attention').textContent).toContain('Needs attention (0)')
      expect(document.querySelector('.clean-flag')).toBeNull()
      expect(rowNames(section('All devices'))).toHaveLength(2)
    })

    it('still lists a reported gateway that the inventory does not contain, so the dashboard item is visible here', () => {
      render(<CleanDevices devices={[online]} uplinks={[uplink({ device_id: 999, name: 'Gone', state: 'missing' })]} />)
      const attention = section('Needs attention')
      expect(attention.textContent).toContain('Needs attention (1)')
      expect(attention.textContent).toContain('Gone')
      expect(attention.textContent).toContain('No active WAN route')
      expect(attention.textContent).not.toContain('Nothing needs attention')
      expect(rowNames(section('All devices'))).toHaveLength(1)
    })

    it('lists a reported gateway even when the inventory is empty', () => {
      render(<CleanDevices devices={[]} uplinks={[uplink({ device_id: 999, name: 'Gone', state: 'unknown', function_error: 'no functions stored' })]} />)
      expect(section('Needs attention').textContent).toContain('Invalid gateway configuration')
    })
  })

  describe('wireless client count', () => {
    const ap = device({ id: 1, name: 'Upstairs AP' })
    const other = device({ id: 2, mac: '02:00:00:00:00:02', name: 'Garage AP', host: '192.0.2.2' })
    const idle = device({ id: 3, mac: '02:00:00:00:00:03', name: 'Idle AP', host: '192.0.2.3' })
    const mountDevices = async () => {
      render(<CleanDevices devices={[ap, other, idle]} />)
      await act(async () => {})
    }

    it('counts online wireless clients per device when the load covers the whole set, never rendering zero', async () => {
      apiMocks.clients.mockResolvedValue(clientPage([
        wirelessClient({ mac: '02:00:00:00:01:01', device_id: 1 }),
        wirelessClient({ mac: '02:00:00:00:01:02', device_id: 1 }),
        wirelessClient({ mac: '02:00:00:00:01:03', device_id: 2 }),
      ]))
      await mountDevices()
      expect(apiMocks.clients).toHaveBeenCalledWith({ limit: 500, offset: 0, presence: 'online', connection: 'wireless', scope: '' })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('2 wireless clients')
      expect(cell(rowFor(/Garage AP/), 'clients')).toBe('1 wireless client')
      expect(cell(rowFor(/Idle AP/), 'clients')).toBeNull()
      expect(screen.queryByText(/\b0 wireless client/)).toBeNull()

      // The row still opens the same detail panel.
      fireEvent.click(rowFor(/Garage AP/))
      expect(screen.getByRole('dialog', { name: 'probe 2' })).toBeTruthy()
    })

    it('does not count rows without a device or whose association is ambiguous', async () => {
      apiMocks.clients.mockResolvedValue(clientPage([
        wirelessClient({ mac: '02:00:00:00:01:01', device_id: 1 }),
        wirelessClient({ mac: '02:00:00:00:01:02', device_id: 1, association_ambiguous: true }),
        wirelessClient({ mac: '02:00:00:00:01:03', device_id: undefined }),
        wirelessClient({ mac: '02:00:00:00:01:04', device_id: 2, association_ambiguous: true }),
      ]))
      await mountDevices()
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('1 wireless client')
      expect(cell(rowFor(/Garage AP/), 'clients')).toBeNull()
    })

    it('shows no count when the page holds fewer rows than the total', async () => {
      apiMocks.clients.mockResolvedValue(clientPage([wirelessClient({ device_id: 1 })], { total: 600 }))
      await mountDevices()
      expect(document.querySelector('[data-col="clients"]')).toBeNull()
      expect(rowNames(section('All devices'))).toHaveLength(3)
    })

    it('shows no count, and still lists every device, when the clients request fails', async () => {
      apiMocks.clients.mockRejectedValue(new Error('controller unreachable'))
      await mountDevices()
      expect(document.querySelector('[data-col="clients"]')).toBeNull()
      expect(screen.queryByRole('alert')).toBeNull()
      expect(rowNames(section('All devices'))).toHaveLength(3)
    })

    it('drops the count when a later refresh fails and restores it when a refresh succeeds', async () => {
      vi.useFakeTimers()
      apiMocks.clients
        .mockResolvedValueOnce(clientPage([wirelessClient({ device_id: 1 })]))
        .mockRejectedValueOnce(new Error('timed out'))
        .mockResolvedValueOnce(clientPage([wirelessClient({ device_id: 1 }), wirelessClient({ mac: '02:00:00:00:01:02', device_id: 1 })]))
      await mountDevices()
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('1 wireless client')

      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBeNull()

      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('2 wireless clients')
    })

    it('never lets an older response replace a newer one, whichever finishes first', async () => {
      vi.useFakeTimers()
      const first = deferred<ClientPage>()
      const second = deferred<ClientPage>()
      apiMocks.clients.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
      await mountDevices()
      await act(async () => { vi.advanceTimersByTime(30_000) })
      expect(apiMocks.clients).toHaveBeenCalledTimes(2)

      await act(async () => { second.resolve(clientPage([wirelessClient({ device_id: 1 })])) })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('1 wireless client')
      await act(async () => {
        first.resolve(clientPage([wirelessClient({ device_id: 1 }), wirelessClient({ mac: '02:00:00:00:01:02', device_id: 1 })]))
      })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('1 wireless client')
    })

    it('never applies a response requested by an effect run that was cleaned up', async () => {
      const abandoned = deferred<ClientPage>()
      const current = deferred<ClientPage>()
      apiMocks.clients.mockReturnValueOnce(abandoned.promise).mockReturnValueOnce(current.promise)
      render(<StrictMode><CleanDevices devices={[ap]} /></StrictMode>)
      await act(async () => {})
      expect(apiMocks.clients).toHaveBeenCalledTimes(2)

      await act(async () => { abandoned.resolve(clientPage([wirelessClient({ device_id: 1 })])) })
      expect(document.querySelector('[data-col="clients"]')).toBeNull()
      await act(async () => { current.resolve(clientPage([wirelessClient({ device_id: 1 }), wirelessClient({ mac: '02:00:00:00:01:02', device_id: 1 })])) })
      expect(cell(rowFor(/Upstairs AP/), 'clients')).toBe('2 wireless clients')
    })

    it('reads clients only: no live watch and no device focus', async () => {
      const watch = vi.spyOn(live, 'watch')
      apiMocks.clients.mockResolvedValue(clientPage([wirelessClient({ device_id: 1 })]))
      await mountDevices()
      expect(apiMocks.clients).toHaveBeenCalledTimes(1)
      expect(watch).not.toHaveBeenCalled()
      expect(apiMocks.focus).not.toHaveBeenCalled()
    })
  })
})

describe('CleanDevices open request', () => {
  const all = [online, offline]

  it('has the panel in the first render when the request is present at mount, and reports it once', () => {
    const handled = vi.fn()
    render(<CleanDevices devices={all} openDeviceID={2} onOpenDeviceHandled={handled} />)
    expect(screen.getByRole('dialog', { name: 'probe 2' })).toBeTruthy()
    expect(panelMounts.mounted).toHaveBeenCalledTimes(1)
    expect(panelMounts.mounted).toHaveBeenCalledWith(2)
    expect(handled).toHaveBeenCalledTimes(1)
  })

  it('reports the request once under StrictMode, which runs mount effects twice', () => {
    const handled = vi.fn()
    render(<StrictMode><CleanDevices devices={all} openDeviceID={2} onOpenDeviceHandled={handled} /></StrictMode>)
    expect(screen.getByRole('dialog', { name: 'probe 2' })).toBeTruthy()
    expect(handled).toHaveBeenCalledTimes(1)
  })

  it('opens, and switches, when the request changes later; the same id again is not re-reported', () => {
    const handled = vi.fn()
    const view = render(<CleanDevices devices={all} onOpenDeviceHandled={handled} />)
    expect(screen.queryByRole('dialog')).toBeNull()
    view.rerender(<CleanDevices devices={all} openDeviceID={1} onOpenDeviceHandled={handled} />)
    expect(screen.getByRole('dialog', { name: 'probe 1' })).toBeTruthy()
    expect(handled).toHaveBeenCalledTimes(1)
    view.rerender(<CleanDevices devices={all} openDeviceID={1} onOpenDeviceHandled={() => handled()} />)
    expect(handled).toHaveBeenCalledTimes(1)
    view.rerender(<CleanDevices devices={all} openDeviceID={2} onOpenDeviceHandled={handled} />)
    expect(screen.getByRole('dialog', { name: 'probe 2' })).toBeTruthy()
    expect(screen.getAllByRole('dialog')).toHaveLength(1)
    expect(handled).toHaveBeenCalledTimes(2)
  })

  it('does nothing for null, and opens the same device again once the request was cleared', () => {
    const handled = vi.fn()
    const view = render(<CleanDevices devices={all} openDeviceID={null} onOpenDeviceHandled={handled} />)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(handled).not.toHaveBeenCalled()
    view.rerender(<CleanDevices devices={all} openDeviceID={1} onOpenDeviceHandled={handled} />)
    fireEvent.click(screen.getByRole('button', { name: 'probe close' }))
    view.rerender(<CleanDevices devices={all} openDeviceID={null} onOpenDeviceHandled={handled} />)
    view.rerender(<CleanDevices devices={all} openDeviceID={1} onOpenDeviceHandled={handled} />)
    expect(screen.getByRole('dialog', { name: 'probe 1' })).toBeTruthy()
    expect(handled).toHaveBeenCalledTimes(2)
  })

  it('passes an id the inventory does not list through unchanged', () => {
    render(<CleanDevices devices={all} openDeviceID={404} />)
    expect(panelMounts.mounted).toHaveBeenCalledWith(404)
  })

  it('does not leave focus on the body when a requested panel closes: the device row if listed, else the heading', () => {
    render(<h1>Devices</h1>) // the shell provides the real page heading
    const view = render(<CleanDevices devices={all} openDeviceID={2} />)
    fireEvent.click(screen.getByRole('button', { name: 'probe close' }))
    const focused = document.activeElement as HTMLElement
    expect(focused.tagName).toBe('BUTTON')
    expect(focused.textContent).toContain('Dead AP')
    expect(focused.closest('.clean-list')).not.toBeNull()
    view.unmount()

    render(<CleanDevices devices={all} openDeviceID={404} />)
    fireEvent.click(screen.getByRole('button', { name: 'probe close' }))
    expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Devices' }))
    expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
  })

  it('falls back to the heading when the removed device was the one opened by a click', () => {
    render(<h1>Devices</h1>) // the shell provides the real page heading
    const view = render(<CleanDevices devices={all} />)
    fireEvent.click(within(section('All devices')).getByRole('button', { name: /Dead AP/ }))
    view.rerender(<CleanDevices devices={[online]} />)
    fireEvent.click(screen.getByRole('button', { name: 'probe remove' }))
    expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Devices' }))
  })

  it('adds no attributes to the page heading when nothing was requested', () => {
    render(<h1>Devices</h1>) // the shell provides the real page heading
    render(<CleanDevices devices={all} />)
    const row = within(section('All devices')).getByRole('button', { name: /Dead AP/ })
    fireEvent.click(row)
    fireEvent.click(screen.getByRole('button', { name: 'probe close' }))
    expect(document.activeElement).toBe(row)
    expect(screen.getByRole('heading', { level: 1 }).hasAttribute('tabindex')).toBe(false)
  })
})
