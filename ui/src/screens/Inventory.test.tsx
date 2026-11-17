import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { renderToString } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../lib/api'
import type { Device, DeviceTrend, DeviceTrends, Client, ClientPage } from '../lib/api'
import { live } from '../lib/live'
import { Devices } from './Devices'
import { Clients } from './Clients'

const apiMocks = vi.hoisted(() => ({
  clients: vi.fn(), devices: vi.fn(), device: vi.fn(), deviceSeries: vi.fn(), overhead: vi.fn(), clientObservability: vi.fn(), deviceTrends: vi.fn(),
  stats: vi.fn(), lldpCapability: vi.fn(), saveClientPolicy: vi.fn(),
}))
vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...apiMocks } }
})
// Removal is its own flow with its own tests; here only its outcome reaches the list.
vi.mock('./Unadopt', () => ({
  Unadopt: ({ onDone }: { onDone: () => void }): ReactNode => <button type="button" onClick={onDone}>probe removed</button>,
}))

const gateway: Device = {
  id: 1, mac: '02:00:00:00:00:01', name: 'Office gateway', host: '192.0.2.1', role: 'gateway',
  functions: ['gateway', 'ap', 'switch'], adopted: true, adopted_at: 1, class: null,
  firmware: 'OpenWrt 24.10.2', last_seen: 1, poll_state: 'ready', status: 'online',
  vitals: { as_of: Math.floor(Date.now() / 1000), uptime_s: 3_560_400, load1: 0.42, mem_pct: 38, clients: 3 },
}
const accessPoint: Device = {
  ...gateway, id: 2, mac: '02:00:00:00:00:02', name: 'Studio access point', host: '192.0.2.2',
  functions: ['ap'], role: 'ap', management_mode: 'monitor_only', status: 'offline', firmware: '', last_seen: null,
  vitals: { as_of: Math.floor(Date.now() / 1000) - 3 * 3600, uptime_s: 100, load1: 1.5, mem_pct: null, clients: 0 },
}
const pendingSwitch: Device = {
  ...gateway, id: 3, mac: '02:00:00:00:00:03', name: 'Hall switch', host: '192.0.2.3',
  functions: ['switch'], role: 'switch', status: 'pending', firmware: '', last_seen: null, vitals: null,
}
/** An older server: the device carries no `vitals` key at all. */
const olderServer: Device = {
  ...gateway, id: 4, mac: '02:00:00:00:00:04', name: 'Old server device', host: '192.0.2.4', status: 'online', vitals: undefined,
}

const detailOf = (device: Device) => ({
  ...device, capabilities: null, interfaces: [], radios: [], stations: [], broadcast_known: true, broadcasting: [],
})
/** A device the inventory does not list, but the controller can still describe. */
const unlisted: Device = { ...gateway, id: 404, mac: '02:00:00:00:04:04', name: 'Unlisted device', host: '192.0.2.44' }
/** The panel's own requests answer with the detail of the device asked for, so an opened panel is named after that device. */
const answerDeviceRequests = () => {
  apiMocks.device.mockImplementation((id: number) => {
    const match = [gateway, accessPoint, unlisted].find((device) => device.id === id)
    return match ? Promise.resolve(detailOf(match)) : Promise.reject(new Error(`no device ${id}`))
  })
  apiMocks.deviceSeries.mockResolvedValue({ series: {} })
  apiMocks.lldpCapability.mockRejectedValue(new Error('not probed'))
  apiMocks.stats.mockReturnValue(new Promise(() => {}))
}

/**
 * A small stand-in for the shell: it owns the inventory, reloads it when the
 * list asks for that (Retry, a removed device) and shows where Adopt leads.
 */
function InventoryHost() {
  const [inventory, setInventory] = useState<{ devices: Device[]; loaded: boolean; error: string }>({ devices: [], loaded: false, error: '' })
  const [view, setView] = useState<'devices' | 'adopt'>('devices')
  const load = useCallback(async () => {
    try {
      const next = await api.devices()
      setInventory({ devices: next.devices, loaded: true, error: '' })
    } catch (error) {
      setInventory((previous) => ({ ...previous, error: error instanceof Error ? error.message : String(error) }))
    }
  }, [])
  useEffect(() => { void load() }, [load])
  if (view === 'adopt') return <p>Adopt screen</p>
  return (
    <Devices devices={inventory.devices} devicesLoaded={inventory.loaded} devicesError={inventory.error}
      onChanged={load} onAdopt={() => setView('adopt')} />
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  window.history.replaceState(null, '', '/')
  localStorage.clear()
  apiMocks.devices.mockReset() // drops queued one-time answers a failed test left behind
  apiMocks.devices.mockResolvedValue({ devices: [gateway, accessPoint] })
  apiMocks.deviceTrends.mockReturnValue(new Promise(() => {}))
  // An opened panel keeps its requests pending: a real state that needs no data.
  apiMocks.device.mockReturnValue(new Promise(() => {}))
  apiMocks.deviceSeries.mockReturnValue(new Promise(() => {}))
  apiMocks.overhead.mockReturnValue(new Promise(() => {}))
  vi.spyOn(live, 'watch').mockReturnValue(() => {})
  vi.spyOn(live, 'on').mockReturnValue(() => {})
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('Device inventory table', () => {
  const row = (name: string) => screen.getByText(name).closest('tr') as HTMLElement
  const names = () => within(screen.getByRole('table', { name: 'Managed devices' }))
    .getAllByText(/^(Office gateway|Studio access point|Hall switch)$/).map((node) => node.textContent)

  it('is the only view: one table, one summary line of the states that have devices, no cards or toggle', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    expect(screen.getByRole('table', { name: 'Managed devices' })).toBeTruthy()
    expect(screen.getByText('3 devices · 1 online · 1 offline · 1 pending')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Cards' })).toBeNull()
    expect(screen.queryByLabelText('Device inventory summary')).toBeNull()
  })

  it('prints no numbers in the summary while the inventory has not loaded', () => {
    render(<Devices devices={[]} devicesLoaded={false} />)
    expect(screen.getByText('Loading devices…')).toBeTruthy()
    expect(screen.queryByText(/devices ·/)).toBeNull()
    expect(screen.queryByText(/^\d+ devices?$/)).toBeNull()
  })

  it('shows each vital as measured, and an unknown one as its reason, never as zero', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch, olderServer]} />)
    const online = within(row('Office gateway'))
    expect(online.getByText('3')).toBeTruthy() // clients
    expect(online.getByText('0.42')).toBeTruthy() // load
    expect(online.getByText('38%')).toBeTruthy() // memory
    expect(online.getByText('41 d 5 h')).toBeTruthy() // uptime
    // The access point reported no memory and is not online: its numbers are old and say so.
    const offline = within(row('Studio access point'))
    expect(offline.getByRole('button', { name: 'Unknown: the device did not report its memory total' })).toBeTruthy()
    expect(offline.getByText('polled 3 h ago')).toBeTruthy()
    // Never polled since the controller started, and an older server that sends no vitals at all.
    const never = within(row('Hall switch'))
    expect(never.getAllByRole('button', { name: 'Unknown: this device has not been polled successfully since the controller started' })).toHaveLength(4)
    const older = within(row('Old server device'))
    expect(older.getAllByRole('button', { name: 'Unknown: this controller version does not report device vitals' })).toHaveLength(4)
    expect(never.queryByText('0')).toBeNull()
    expect(older.queryByText('0')).toBeNull()
  })

  it('shows an unreported load average or uptime as its reason, and a measured zero as zero', () => {
    const silent: Device = {
      ...gateway, id: 7, mac: '02:00:00:00:00:07', name: 'Silent',
      vitals: { ...gateway.vitals!, uptime_s: null, load1: null },
    }
    const justBooted: Device = {
      ...gateway, id: 8, mac: '02:00:00:00:00:08', name: 'Just booted',
      vitals: { ...gateway.vitals!, uptime_s: 0, load1: 0 },
    }
    render(<Devices devices={[silent, justBooted]} />)
    const unreported = within(row('Silent'))
    expect(unreported.getByRole('button', { name: 'Unknown: the device did not report its load average' })).toBeTruthy()
    expect(unreported.getByRole('button', { name: 'Unknown: the device did not report its uptime' })).toBeTruthy()
    expect(unreported.queryByText('0.00')).toBeNull()
    expect(unreported.queryByText('0 s')).toBeNull()
    const measured = within(row('Just booted'))
    expect(measured.getByText('0.00')).toBeTruthy()
    expect(measured.getByText('0 s')).toBeTruthy()
  })

  it('keeps a management-mode error visible beside the name', () => {
    render(<Devices devices={[{ ...gateway, management_mode_error: 'unknown mode "x"' }]} />)
    expect(within(row('Office gateway')).getByText('Blocked · invalid mode').getAttribute('title')).toBe('unknown mode "x"')
  })

  it('hides Firmware, Address and Last seen until they are turned on, and remembers it', async () => {
    const first = render(<Devices devices={[gateway]} />)
    expect(screen.queryByRole('columnheader', { name: /Firmware/ })).toBeNull()
    expect(screen.queryByText('OpenWrt 24.10.2')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Firmware' }))
    expect(screen.getByText('OpenWrt 24.10.2')).toBeTruthy()
    first.unmount()
    render(<Devices devices={[gateway]} />)
    expect(screen.getByText('OpenWrt 24.10.2')).toBeTruthy()
    expect(screen.queryByText('192.0.2.1')).toBeNull()
  })

  it('searches name, address, firmware and role in the whole inventory', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    const search = screen.getByRole('searchbox', { name: 'Search devices' })
    fireEvent.change(search, { target: { value: '24.10' } })
    expect(names()).toEqual(['Office gateway'])
    fireEvent.change(search, { target: { value: '192.0.2.2' } })
    expect(names()).toEqual(['Studio access point'])
    fireEvent.change(search, { target: { value: 'switch' } })
    expect(names()).toEqual(['Office gateway', 'Hall switch'])
    fireEvent.change(search, { target: { value: 'nothing like this' } })
    expect(screen.getByText('No devices match these filters.')).toBeTruthy()
  })

  it('draws the state once: no Status column, one state word per row', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    expect(screen.queryByRole('columnheader', { name: 'Status' })).toBeNull()
    for (const [name, word] of [['Office gateway', 'online'], ['Studio access point', 'offline'], ['Hall switch', 'pending']]) {
      expect(within(row(name)).getAllByText(/^(online|offline|pending)$/).map((node) => node.textContent)).toEqual([word])
    }
  })

  it('lets a status saved by an earlier build load without a ghost column', () => {
    for (const stored of [
      JSON.stringify(['status']),
      JSON.stringify({ hidden: ['status'], order: ['status', 'clients'], shown: ['status'], widths: { status: 120 } }),
    ]) {
      localStorage.setItem('oonfee.columns.devices', stored)
      const view = render(<Devices devices={[gateway]} />)
      expect(screen.getAllByRole('columnheader').map((th) => th.textContent?.trim())).toContain('Clients')
      fireEvent.click(screen.getByRole('button', { name: 'Columns' }))
      expect(screen.queryByRole('checkbox', { name: 'Status' })).toBeNull()
      view.unmount()
    }
  })

  it('says how old a not-online row\u2019s figures are in text, not only in a tooltip', () => {
    render(<Devices devices={[gateway, accessPoint]} />)
    const cell = (name: string, column: string) => row(name).querySelector(`td[data-col="${column}"]`)?.textContent
    expect(cell('Studio access point', 'clients')).toBe('0, last polled 3 h ago')
    expect(cell('Studio access point', 'load')).toBe('1.50, last polled 3 h ago')
    expect(cell('Office gateway', 'clients')).toBe('3')
  })

  it('names a device with the access-point function "Access point" and still finds it by "ap"', () => {
    const ap = (id: number, name: string): Device => ({
      ...gateway, id, mac: `02:00:00:00:00:1${id}`, name, host: `192.0.2.1${id}`, firmware: '', functions: ['ap'], role: 'ap',
    })
    const router: Device = { ...gateway, id: 9, mac: '02:00:00:00:00:19', name: 'Core', host: '192.0.2.19', firmware: '', functions: ['gateway', 'switch'], role: 'gateway' }
    render(<Devices devices={[router, ap(1, 'Lounge'), ap(2, 'Workroom')]} />)
    expect(within(row('Lounge')).getByText('Access point')).toBeTruthy()
    expect(within(row('Core')).getByText('Gateway · Switch')).toBeTruthy()
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search devices' }), { target: { value: 'AP' } })
    expect(screen.queryByText('Core')).toBeNull()
    expect(screen.getByText('Lounge')).toBeTruthy()
    expect(screen.getByText('Workroom')).toBeTruthy()
  })

  describe('on a phone', () => {
    afterEach(() => vi.unstubAllGlobals())
    const phone = () => vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width'), media: query, addEventListener: () => {}, removeEventListener: () => {},
    }))
    /**
     * The row's parts, found anywhere in it, must read in the order given. The
     * name cell also carries the state as assistive text, so the visible
     * occurrence is the last one in the row.
     */
    const readsInOrder = (name: string, parts: string[]) => {
      const nodes = parts.map((text) => within(row(name)).getAllByText(text).at(-1)!)
      nodes.slice(1).forEach((node, i) => {
        expect(nodes[i].compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      })
    }

    it('lists the name, then the state, then role and clients', () => {
      phone()
      render(<Devices devices={[gateway]} />)
      readsInOrder('Office gateway', ['Office gateway', 'online', 'Gateway · Access point · Switch', '3 clients'])
    })

    it('says how old the figures are instead of a client count while the device is not online', () => {
      phone()
      render(<Devices devices={[accessPoint, pendingSwitch]} />)
      readsInOrder('Studio access point', ['Studio access point', 'offline', 'Access point', 'polled 3 h ago'])
      expect(within(row('Studio access point')).queryByText(/clients/)).toBeNull()
      // Never polled: the reason, not a count and not "never".
      expect(within(row('Hall switch')).getByRole('button', { name: 'Unknown: this device has not been polled successfully since the controller started' })).toBeTruthy()
      expect(within(row('Hall switch')).queryByText(/polled \d|clients/)).toBeNull()
    })
  })

  it('searches by MAC and ignores case', () => {
    const lower: Device = { ...gateway, id: 7, mac: 'aa:bb:cc:dd:ee:07', name: 'Lower mac', host: '192.0.2.7', firmware: '' }
    render(<Devices devices={[gateway, accessPoint, lower]} />)
    const search = screen.getByRole('searchbox', { name: 'Search devices' })
    fireEvent.change(search, { target: { value: 'AA:BB:CC' } })
    expect(screen.getByText('Lower mac')).toBeTruthy()
    expect(screen.queryByText('Office gateway')).toBeNull()
    fireEvent.change(search, { target: { value: '00:00:00:02' } })
    expect(names()).toEqual(['Studio access point'])
    fireEvent.change(search, { target: { value: 'STUDIO ACCESS' } })
    expect(names()).toEqual(['Studio access point'])
    fireEvent.change(search, { target: { value: 'openwrt 24.10' } })
    expect(names()).toEqual(['Office gateway'])
  })

  it('keeps the status filter in the URL, restores it from a link, and clears it', () => {
    const first = render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    fireEvent.click(screen.getByRole('button', { name: /^offline/ }))
    expect(window.location.search).toBe('?status=offline')
    expect(names()).toEqual(['Studio access point'])
    first.unmount()
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    expect(names()).toEqual(['Studio access point'])
    fireEvent.click(screen.getByRole('button', { name: 'Remove filter Status: offline' }))
    expect(window.location.search).toBe('')
    expect(names()).toHaveLength(3)
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Add filter' }))
  })

  it('sorts on a vital with the unknowns together at one end, and never sorts the trend', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    expect(screen.getByRole('columnheader', { name: 'Trend, 24 h' }).hasAttribute('aria-sort')).toBe(false)
    fireEvent.click(within(screen.getByRole('columnheader', { name: 'Load' })).getByRole('button'))
    expect(names()).toEqual(['Hall switch', 'Office gateway', 'Studio access point'])
    fireEvent.click(within(screen.getByRole('columnheader', { name: 'Load' })).getByRole('button'))
    expect(names()).toEqual(['Studio access point', 'Office gateway', 'Hall switch'])
  })

  it('opens the panel of the row chosen by a click, by Enter or by Space', async () => {
    answerDeviceRequests()
    render(<Devices devices={[gateway, accessPoint]} />)
    expect(screen.queryByRole('dialog')).toBeNull()
    const close = () => {
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(screen.queryByRole('dialog')).toBeNull()
    }
    fireEvent.click(screen.getByText('Office gateway'))
    expect(await screen.findByRole('dialog', { name: 'Office gateway' })).toBeTruthy()
    close()
    fireEvent.keyDown(row('Studio access point'), { key: 'Enter' })
    expect(await screen.findByRole('dialog', { name: 'Studio access point' })).toBeTruthy()
    close()
    fireEvent.keyDown(row('Office gateway'), { key: ' ' })
    expect(await screen.findByRole('dialog', { name: 'Office gateway' })).toBeTruthy()
  })

  it('says what happened when the first inventory load fails, and Retry loads the inventory', async () => {
    apiMocks.devices.mockRejectedValueOnce(new Error('Controller unreachable')).mockResolvedValueOnce({ devices: [gateway] })
    render(<InventoryHost />)
    expect(await screen.findByText('Controller unreachable')).toBeTruthy()
    expect(screen.getByText('Couldn’t load devices.')).toBeTruthy()
    expect(screen.queryByText('Office gateway')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('Office gateway')).toBeTruthy()
    expect(screen.queryByText('Couldn’t load devices.')).toBeNull()
    expect(screen.queryByText('Controller unreachable')).toBeNull()
  })

  it('keeps the old rows and prints a real clock time when a refresh fails', () => {
    // Noon, so two minutes ago is a time of today whatever time the suite runs.
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 10, 15, 12, 0, 0))
    const loadedAt = Math.floor(Date.now() / 1000) - 120
    render(<Devices devices={[gateway]} devicesLoaded devicesLoadedAt={loadedAt} devicesError="Controller unreachable" />)
    expect(screen.getByText('Couldn’t refresh. Showing data from 11:58.')).toBeTruthy()
    expect(screen.getByText('Office gateway')).toBeTruthy()
  })

  it('marks an inventory older than twice the refresh interval as stale, and not before', () => {
    const nowSeconds = Math.floor(Date.now() / 1000)
    const view = render(<Devices devices={[gateway]} devicesLoaded devicesLoadedAt={nowSeconds - 50} />)
    expect(screen.queryByText(/^Updated /)).toBeNull()
    view.rerender(<Devices devices={[gateway]} devicesLoaded devicesLoadedAt={nowSeconds - 5 * 60} />)
    expect(screen.getByText('Updated 5 min ago')).toBeTruthy()
  })

  it('counts the matching devices out of the whole inventory while a search or filter narrows it', () => {
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    const table = () => screen.getByRole('table', { name: 'Managed devices' })
    expect(screen.getByText('3 devices · 1 online · 1 offline · 1 pending')).toBeTruthy()
    expect(table().getAttribute('aria-rowcount')).toBe('4')
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search devices' }), { target: { value: 'studio' } })
    expect(screen.getByText('1 of 3 devices · 1 offline')).toBeTruthy()
    expect(table().getAttribute('aria-rowcount')).toBe('2')
    // Choosing a state offers the number of matches the search leaves in it.
    fireEvent.click(screen.getByRole('button', { name: 'Add filter' }))
    expect(screen.getByRole('button', { name: /^offline\s*1/ })).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^online/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: /^offline/ }))
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search devices' }), { target: { value: '' } })
    expect(screen.getByText('1 of 3 devices · 1 offline')).toBeTruthy()
    expect(table().getAttribute('aria-rowcount')).toBe('2')
  })

  it('never reads an empty inventory as "no devices" when its refresh failed', () => {
    const view = render(<Devices devices={[]} devicesLoaded />)
    expect(screen.getByText('No devices have been adopted.')).toBeTruthy()
    view.rerender(<Devices devices={[]} devicesLoaded devicesError="Controller unreachable" />)
    expect(screen.queryByText('No devices have been adopted.')).toBeNull()
    expect(screen.getByText('Couldn’t load devices.')).toBeTruthy()
    expect(screen.getByText('Controller unreachable')).toBeTruthy()
  })

  it('closes the panel and drops the opened device from the list when it is removed', async () => {
    answerDeviceRequests()
    apiMocks.overhead.mockRejectedValue(new Error('none'))
    apiMocks.devices.mockResolvedValueOnce({ devices: [gateway, accessPoint] }).mockResolvedValueOnce({ devices: [accessPoint] })
    render(<InventoryHost />)
    fireEvent.click(await screen.findByText('Office gateway'))
    fireEvent.click(await screen.findByRole('tab', { name: 'Manage' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove from controller' }))
    fireEvent.click(screen.getByRole('button', { name: 'probe removed' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    await waitFor(() => expect(screen.queryByText('Office gateway')).toBeNull())
    expect(screen.getByText('Studio access point')).toBeTruthy()
  })

  it('still opens devices from the list after the panel was closed mid-removal', async () => {
    answerDeviceRequests()
    apiMocks.overhead.mockRejectedValue(new Error('none'))
    render(<InventoryHost />)
    fireEvent.click(await screen.findByText('Office gateway'))
    fireEvent.click(await screen.findByRole('tab', { name: 'Manage' }))
    fireEvent.click(screen.getByRole('button', { name: 'Remove from controller' }))
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Close' })).toBeNull())
    fireEvent.click(screen.getByText('Studio access point'))
    expect(await screen.findByRole('heading', { name: /Studio access point/ })).toBeTruthy()
  })

  it('offers Adopt once: in the toolbar while there are devices, in the empty state when there are none', async () => {
    const first = render(<InventoryHost />)
    expect(await screen.findByText('Office gateway')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Adopt a device' })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Adopt a device' }))
    expect(screen.getByText('Adopt screen')).toBeTruthy()
    first.unmount()

    apiMocks.devices.mockResolvedValue({ devices: [] })
    render(<InventoryHost />)
    expect(await screen.findByText('No devices have been adopted.')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Adopt a device' })).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: 'Adopt a device' }))
    expect(screen.getByText('Adopt screen')).toBeTruthy()
  })

  it('has no Adopt button when the host cannot adopt', () => {
    render(<Devices devices={[gateway]} />)
    expect(screen.queryByRole('button', { name: 'Adopt a device' })).toBeNull()
  })
})

describe('Device trends', () => {
  const trendNone: DeviceTrend = { device_id: 2, kind: null, key: null, values: [], reason: 'a switch carries no measured series', as_of: null }
  const wan: DeviceTrend = { device_id: 1, kind: 'iface_rx_bps', key: 'wan', unit: 'bytes/s', values: [1_000_000, null, 2_000_000], as_of: 1 }
  const payload = (devices: DeviceTrend[]): DeviceTrends => ({ from: 0, to: 900_000, bucket_ms: 300_000, resolution: '5m', devices })

  it('gives each row its own text alternative: the range over the observed samples, the reason, or a missing entry', async () => {
    apiMocks.deviceTrends.mockResolvedValue(payload([wan, { ...trendNone, device_id: 3 }]))
    render(<Devices devices={[gateway, accessPoint, pendingSwitch]} />)
    const rowOf = (name: string) => screen.getByText(name).closest('tr') as HTMLElement
    const chart = await within(rowOf('Office gateway')).findByRole('img', { name: /Download rate on the WAN of Office gateway, last 24 hours/ })
    expect(chart.getAttribute('aria-label')).toMatch(/between 8\s+Mbps and 16\s+Mbps over 2 samples$/)
    // The painted gap (the missing sample draws nothing) is proved on pixels in e2e/desktop.spec.ts.
    // A device with no series draws nothing and keeps the reason; one the response omits says so.
    expect(screen.getAllByRole('img')).toHaveLength(1)
    expect(within(rowOf('Hall switch')).getByText(/a switch carries no measured series/)).toBeTruthy()
    expect(within(rowOf('Studio access point')).getByRole('button', { name: /no entry for this device/ })).toBeTruthy()
  })

  it('says a series holds no observation instead of drawing a flat line', async () => {
    apiMocks.deviceTrends.mockResolvedValue(payload([{ ...wan, values: [null, null, null] }]))
    render(<Devices devices={[gateway]} />)
    expect(await screen.findByRole('button', { name: 'Unknown: no samples in the last 24 hours' })).toBeTruthy()
    expect(screen.queryByRole('img')).toBeNull()
  })

  it('does not blank or fail the table when the request fails; the column says why', async () => {
    apiMocks.deviceTrends.mockRejectedValue(new Error('upstream gone'))
    render(<Devices devices={[gateway]} />)
    expect(await screen.findByRole('button', { name: 'Unknown: the 24 h trends could not be loaded: upstream gone' })).toBeTruthy()
    expect(screen.getByText('Office gateway')).toBeTruthy()
    expect(screen.getByText('41 d 5 h')).toBeTruthy()
  })

  it('keeps the drawn trend while a refresh is pending, redraws every five minutes, and ignores a result that arrives after a newer request', async () => {
    vi.useFakeTimers()
    try {
      const answers: Array<(trends: DeviceTrends) => void> = []
      apiMocks.deviceTrends.mockImplementation(() => new Promise<DeviceTrends>((resolve) => { answers.push(resolve) }))
      const drawn = (megabytes: [number, number]) => payload([{ ...wan, values: megabytes.map((value) => value * 1_000_000) }])
      const settle = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
      const label = () => screen.queryByRole('img')?.getAttribute('aria-label') ?? ''
      const FIVE = 5 * 60_000

      render(<Devices devices={[gateway]} />)
      await settle()
      expect(label()).toBe('')
      await act(async () => { answers[0](drawn([1, 2])) })
      expect(label()).toMatch(/between 8\s+Mbps and 16\s+Mbps/)

      // Before five minutes nothing changes; at five minutes the next request is out, and the old drawing stays until it answers.
      await settle(FIVE)
      expect(label()).toMatch(/between 8\s+Mbps and 16\s+Mbps/)
      await act(async () => { answers[1](drawn([5, 6])) })
      expect(label()).toMatch(/between 40\s+Mbps and 48\s+Mbps/)

      // A request that is still unanswered when the next one starts is abandoned: its late answer does not replace newer output.
      await settle(FIVE)
      await settle(FIVE)
      await act(async () => { answers[3](drawn([9, 10])) })
      expect(label()).toMatch(/between 72\s+Mbps and 80\s+Mbps/)
      await act(async () => { answers[2](drawn([3, 4])) })
      expect(label()).toMatch(/between 72\s+Mbps and 80\s+Mbps/)
    } finally { vi.useRealTimers() }
  })
})

describe('Client table', () => {
  it('counts the whole table, and says unknown (never weak) for a client no managed access point reports, and nothing for one that is offline', async () => {
    const base = { first_seen: 1, last_seen: 2, blocked: false, scope: 'local' as const }
    const page: ClientPage = {
      clients: [
        { ...base, mac: '02:00:00:00:10:01', name: 'Kitchen sensor', ipv4: '192.0.2.10', online: true, connection: 'unknown' },
        { ...base, mac: '02:00:00:00:10:02', name: 'Old phone', ipv4: '192.0.2.11', online: false, connection: 'unknown' },
        { ...base, mac: '02:00:00:00:10:03', name: 'Laptop', ipv4: '192.0.2.12', online: true, connection: 'wireless', signal: -91, device_id: 2 },
      ],
      total: 850, limit: 500, offset: 0, facets: { presence: [], connection: [], scope: [] }, note: 'No RF readings', scope_note: '',
    }
    apiMocks.clients.mockResolvedValue(page)
    render(<Clients />)
    const table = await screen.findByRole('table', { name: 'Client devices' })
    await waitFor(() => expect(within(table).getByText('Kitchen sensor')).toBeTruthy())
    expect(screen.getByText('850 clients')).toBeTruthy()
    const header = within(table).getAllByRole('columnheader').map((th) => th.textContent)
    const signal = header.indexOf('Signal')
    const cell = (name: string) => within(table).getByText(name).closest('tr')!.querySelectorAll('td')[signal]
    expect(within(cell('Kitchen sensor')).getByRole('button', { name: /^Unknown: no access point this controller manages/ })).toBeTruthy()
    expect(cell('Kitchen sensor').querySelector('.inventory-signal-bars')).toBeNull()
    expect(cell('Old phone').textContent).toBe('')
    // A real reading, however weak, is the figure with its bars.
    expect(cell('Laptop').textContent).toMatch(/^−91\sdBm$/)
    expect(within(table).queryByText('wired')).toBeNull()
    expect(header).toContain('First seen')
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
  const deviceDialog = () => screen.queryByRole('dialog')
  const clientDialog = (name: string) => screen.queryByRole('dialog', { name })
  const clientTable = () => screen.findByRole('table', { name: 'Client devices' })
  const rowOf = async (name: string) => within(await clientTable()).getByText(name).closest('tr') as HTMLElement

  /** A stand-in for the command palette: it asks for an item, and clears the request when the screen reports it taken. */
  function DevicePaletteHost({ initial = null, clears = true }: { initial?: number | null; clears?: boolean }) {
    const [request, setRequest] = useState<number | null>(initial)
    const [, setUnrelated] = useState(0)
    return (
      <>
        <button type="button" onClick={() => setRequest(1)}>Palette: Office gateway</button>
        <button type="button" onClick={() => setRequest(2)}>Palette: Studio access point</button>
        <button type="button" onClick={() => setRequest(404)}>Palette: unlisted device</button>
        <button type="button" onClick={() => setUnrelated((n) => n + 1)}>Unrelated update</button>
        <Devices devices={[gateway, accessPoint]} openDeviceID={request} onOpenDeviceHandled={clears ? () => setRequest(null) : undefined} />
      </>
    )
  }
  function ClientPaletteHost({ initial = null }: { initial?: Client | null }) {
    const [request, setRequest] = useState<Client | null>(initial)
    return (
      <>
        <button type="button" onClick={() => setRequest(found)}>Palette: Kitchen sensor</button>
        <button type="button" onClick={() => setRequest(absent)}>Palette: Left the page</button>
        <Clients openClient={request} onOpenClientHandled={() => setRequest(null)} />
      </>
    )
  }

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
    const dialogNamed = (name: string) => screen.findByRole('dialog', { name })
    const closePanel = () => fireEvent.click(screen.getByRole('button', { name: 'Close' }))

    it('renders the panel in the very first render when the request is present at mount, named after the requested row while it loads', async () => {
      answerDeviceRequests()
      const markup = document.body.appendChild(document.createElement('div'))
      try {
        markup.innerHTML = renderToString(<Devices devices={[gateway, accessPoint]} openDeviceID={2} />)
        expect(within(markup).getByRole('dialog', { name: 'Studio access point' })).toBeTruthy()
      } finally {
        markup.remove()
      }
      render(<DevicePaletteHost initial={2} />)
      expect(screen.getByRole('dialog', { name: 'Studio access point' })).toBeTruthy()
      expect(await screen.findByRole('tab', { name: 'Overview' })).toBeTruthy()
    })

    it('opens, and switches, when the request changes later', async () => {
      answerDeviceRequests()
      render(<DevicePaletteHost />)
      expect(deviceDialog()).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Office gateway' }))
      expect(await dialogNamed('Office gateway')).toBeTruthy()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Studio access point' }))
      expect(await dialogNamed('Studio access point')).toBeTruthy()
      expect(screen.queryByRole('dialog', { name: 'Office gateway' })).toBeNull()
      expect(screen.getAllByRole('dialog')).toHaveLength(1)
    })

    it('opens the same device again once the caller has cleared the request', async () => {
      answerDeviceRequests()
      render(<DevicePaletteHost />)
      expect(deviceDialog()).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Office gateway' }))
      expect(await dialogNamed('Office gateway')).toBeTruthy()
      closePanel()
      expect(screen.queryByRole('dialog')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Office gateway' }))
      expect(await dialogNamed('Office gateway')).toBeTruthy()
    })

    it('does not reopen a closed panel when the caller still holds the same request', async () => {
      answerDeviceRequests()
      render(<DevicePaletteHost initial={1} clears={false} />)
      expect(await dialogNamed('Office gateway')).toBeTruthy()
      closePanel()
      fireEvent.click(screen.getByRole('button', { name: 'Unrelated update' }))
      await act(async () => {})
      expect(screen.queryByRole('dialog')).toBeNull()
    })

    it('opens an id the inventory does not list, showing that device', async () => {
      answerDeviceRequests()
      render(<DevicePaletteHost />)
      fireEvent.click(screen.getByRole('button', { name: 'Palette: unlisted device' }))
      expect(await dialogNamed('Unlisted device')).toBeTruthy()
    })

    // Design direction 4.3: focus goes back to the device's row; when that row is not in the table, to the table.
    it('does not leave focus on the body when a requested panel closes: the device row if listed, else the table, else the heading', () => {
      render(<h1>Devices</h1>) // the shell provides the real page heading
      const view = render(<Devices devices={[gateway, accessPoint]} openDeviceID={2} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByText('Studio access point').closest('tr'))
      view.unmount()

      const unlisted = render(<Devices devices={[gateway]} openDeviceID={404} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByText('Office gateway').closest('tr'))
      unlisted.unmount()

      render(<Devices devices={[]} openDeviceID={404} />)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Devices' }))
    })

    it('leaves a panel opened by a click to hand focus back itself', () => {
      render(<h1>Devices</h1>) // the shell provides the real page heading
      render(<Devices devices={[gateway]} />)
      const row = screen.getByText('Office gateway').closest('tr') as HTMLElement
      row.focus()
      fireEvent.click(row)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(row)
    })
  })

  describe('Clients', () => {
    it('opens the panel for the request at mount, even before its page has loaded, and again once closed and requested again', async () => {
      render(<ClientPaletteHost initial={absent} />)
      expect(clientDialog('Left the page')).toBeTruthy()
      // The page that then loads does not list it: it stays, as any client that left the page does.
      await rowOf('Kitchen sensor')
      expect(clientDialog('Left the page')).toBeTruthy()
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(clientDialog('Left the page')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Left the page' }))
      expect(clientDialog('Left the page')).toBeTruthy()
    })

    it('follows the loaded page when the requested client is on it, matching MAC case-insensitively', async () => {
      render(<Clients openClient={{ ...found, mac: found.mac.toUpperCase(), name: 'Stale name' }} />)
      expect(clientDialog('Stale name')).toBeTruthy()
      await waitFor(() => expect(clientDialog('Kitchen sensor')).toBeTruthy())
    })

    it('opens, and switches, when the request changes later', async () => {
      render(<ClientPaletteHost />)
      await rowOf('Kitchen sensor')
      expect(screen.queryByRole('dialog')).toBeNull()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Kitchen sensor' }))
      expect(clientDialog('Kitchen sensor')).toBeTruthy()
      fireEvent.click(screen.getByRole('button', { name: 'Palette: Left the page' }))
      expect(clientDialog('Left the page')).toBeTruthy()
      expect(screen.getAllByRole('dialog')).toHaveLength(1)
    })

    // Design direction 4.3: focus goes back to the client's row; when that row is not in the table, to the table.
    it('does not leave focus on the body when a requested panel closes: the client row if listed, else the table, else the heading', async () => {
      render(<h1>Clients</h1>) // the shell provides the real page heading
      const view = render(<Clients openClient={found} />)
      const row = await rowOf('Kitchen sensor')
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(row)
      view.unmount()

      const unlisted = render(<Clients openClient={absent} />)
      const tableRow = await rowOf('Kitchen sensor')
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(tableRow)
      unlisted.unmount()

      apiMocks.clients.mockResolvedValue(clientPage([]))
      render(<Clients openClient={absent} />)
      await screen.findByText(/No clients/)
      fireEvent.click(screen.getByRole('button', { name: 'Close' }))
      expect(document.activeElement).toBe(screen.getByRole('heading', { level: 1, name: 'Clients' }))
    })

    // The Policy screen's editor cannot be closed while a save runs; the panel keeps that rule,
    // and a save survives a tab switch instead of losing its outcome.
    it('shows the newly filtered list as soon as a save that was running when the filter changed ends', async () => {
      const away: Client = { ...found, mac: '02:00:00:00:10:03', name: 'Garage tablet', online: false }
      let filteredCalls = 0
      apiMocks.clients.mockImplementation(async (query: { presence?: string }) => {
        if (query.presence !== '') return clientPage([found])
        filteredCalls += 1
        // The first request for the new filters is still out when the save ends.
        if (filteredCalls === 1) return new Promise<ClientPage>(() => {})
        return clientPage([found, away])
      })
      let finish!: (value: unknown) => void
      apiMocks.saveClientPolicy.mockReturnValue(new Promise((resolve) => { finish = resolve }))
      window.history.replaceState(null, '', `/clients?open=${found.mac}&tab=manage`)
      render(<Clients onReviewChanges={() => {}} />)
      const dialog = await screen.findByRole('dialog', { name: 'Kitchen sensor' })
      fireEvent.click(within(dialog).getByLabelText('Block IPv4 and IPv6 managed-zone forwarded traffic'))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save client policy' }))
      await within(dialog).findByRole('button', { name: 'Saving…' })
      fireEvent.click(screen.getByRole('button', { name: /Remove filter Presence/ }))
      await waitFor(() => expect(filteredCalls).toBe(1))
      await act(async () => finish({ client: { mac: found.mac, blocked: true, fixed_ip: '', group: '' }, note: '' }))
      expect(await rowOf('Garage tablet')).toBeTruthy()
    })

    it('keeps a running client policy save across tab switches, and holds the panel open on its client until it ends', async () => {
      const printer: Client = { ...found, mac: '02:00:00:00:10:02', name: 'Hall printer' }
      apiMocks.clients.mockResolvedValue(clientPage([found, printer]))
      let finish!: (value: unknown) => void
      apiMocks.saveClientPolicy.mockReturnValue(new Promise((resolve) => { finish = resolve }))
      window.history.replaceState(null, '', `/clients?open=${found.mac}&tab=manage`)
      render(<Clients onReviewChanges={() => {}} />)
      const dialog = await screen.findByRole('dialog', { name: 'Kitchen sensor' })
      await rowOf('Hall printer')

      fireEvent.click(within(dialog).getByLabelText('Block IPv4 and IPv6 managed-zone forwarded traffic'))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Save client policy' }))
      expect(apiMocks.saveClientPolicy).toHaveBeenCalledWith(found.mac, { blocked: true, fixed_ip: '', group: '' })
      await within(dialog).findByRole('button', { name: 'Saving…' })

      fireEvent.click(within(dialog).getByRole('tab', { name: 'Overview' }))
      fireEvent.click(within(dialog).getByRole('tab', { name: 'Manage' }))
      expect(within(dialog).getByRole('button', { name: 'Saving…' })).toBeTruthy()

      fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
      fireEvent.keyDown(window, { key: 'Escape' })
      fireEvent.click(within(dialog).getByRole('button', { name: 'Next client' }))
      fireEvent.click(await rowOf('Hall printer'))
      expect(screen.getAllByRole('dialog')).toHaveLength(1)
      expect(clientDialog('Kitchen sensor')).toBeTruthy()

      // Like the controller's store: once saved, the list reports the new policy.
      apiMocks.clients.mockResolvedValue(clientPage([{ ...found, blocked: true }, printer]))
      await act(async () => finish({ client: { mac: found.mac, blocked: true, fixed_ip: '', group: '' }, note: '' }))
      expect(await within(dialog).findByText(/client policy saved as desired state\. Preview and Apply are still required\./)).toBeTruthy()
      expect(within(dialog).getByRole('button', { name: 'Go to Preview / Apply' })).toBeTruthy()
      expect(within(await rowOf('Kitchen sensor')).getByText('Blocked')).toBeTruthy()
      fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
      expect(screen.queryByRole('dialog')).toBeNull()
    })
  })
})
