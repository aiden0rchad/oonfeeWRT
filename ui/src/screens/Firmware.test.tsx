import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { Firmware, officialFirmwareURL } from './Firmware'
import type { SessionInfo } from '../lib/api'

const mocks = vi.hoisted(() => ({ firmware: vi.fn(), checkFirmware: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks, isDemo: false }))
const inventory = { devices: [{ device_id: 7, name: 'Gateway', status: 'online', management_mode: 'managed', identity: { board_name: 'vendor,board', target: 'target/device', rootfs_type: 'squashfs', release: 'OpenWrt 24.10.1' } }], checking: { note: 'Only checks when requested' }, agent: { note: 'No helper is installed automatically', package_path: 'deploy/openwrt-agent' }, installation: { enabled: false, required_checks: ['Validate the image on the device.'] } }

describe('Firmware', () => {
  beforeEach(() => { vi.clearAllMocks(); mocks.firmware.mockResolvedValue(inventory) })
  it('does not automatically contact a catalogue or offer an Install action', async () => {
    render(<Firmware session={{ role: 'owner' } as SessionInfo} />)
    await screen.findAllByText('Gateway')
    expect(mocks.checkFirmware).not.toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: /install/i })).toBeNull()
  })
  it('lists devices in a table and keeps the installation notice word for word', async () => {
    render(<Firmware session={{ role: 'owner' } as SessionInfo} />)
    const table = await screen.findByRole('table', { name: 'Installed firmware' })
    for (const header of ['Device', 'State', 'Installed', 'Latest available']) expect(within(table).getByText(header)).toBeTruthy()
    expect(within(table).getAllByText('Not checked')).toHaveLength(2)
    expect(screen.getByText(/Installation is not enabled in this build; these checks remain required\./)).toBeTruthy()
    expect(screen.getByText('No automatic upgrades')).toBeTruthy()
  })
  it('round 2: Refresh inventory stays available when the inventory failed to load, and the anchor exists while loading', async () => {
    mocks.firmware.mockReturnValueOnce(new Promise(() => {}))
    const view = render(<Firmware session={{ role: 'owner' } as SessionInfo} embedded />)
    expect(document.querySelector('[data-setting="firmware-inventory"]')).toBeTruthy()
    view.unmount()
    mocks.firmware.mockRejectedValueOnce(new Error('inventory offline'))
    mocks.firmware.mockResolvedValueOnce(inventory)
    render(<Firmware session={{ role: 'owner' } as SessionInfo} embedded />)
    await screen.findByText(/Firmware inventory unavailable: inventory offline/)
    fireEvent.click(screen.getByRole('button', { name: 'Refresh inventory' }))
    await screen.findAllByText('Gateway')
  })
  it('round 2: every role sees filesystem, management mode, status and target; each check button names its device', async () => {
    render(<Firmware session={{ role: 'viewer' } as SessionInfo} embedded />)
    await screen.findAllByText('Gateway')
    expect(screen.getByText(/Managed · Board vendor,board · Target target\/device · Filesystem squashfs/)).toBeTruthy()
    expect(screen.getByText('online')).toBeTruthy()
    cleanup()
    render(<Firmware session={{ role: 'owner' } as SessionInfo} embedded />)
    expect(await screen.findByRole('button', { name: 'Check OpenWrt catalogue for Gateway' })).toBeTruthy()
  })
  it('round 3 (B): a busy check button keeps its visible text inside its accessible name', async () => {
    mocks.checkFirmware.mockReturnValueOnce(new Promise(() => {}))
    render(<Firmware session={{ role: 'owner' } as SessionInfo} embedded />)
    fireEvent.click(await screen.findByRole('button', { name: /^Check OpenWrt catalogue/ }))
    const busy = await screen.findByRole('button', { name: /Checking catalogue…/ })
    expect(busy.getAttribute('aria-label')).toContain(busy.textContent)
  })
  it('removes earlier success when a new check fails', async () => {
    mocks.checkFirmware.mockResolvedValueOnce({ device_id: 7, result: { state: 'current', checked_at: Date.now(), message: 'Previously checked', limitations: [] } })
    render(<Firmware session={{ role: 'owner' } as SessionInfo} />)
    fireEvent.click(await screen.findByRole('button', { name: /^Check OpenWrt catalogue/ }))
    await screen.findByText('Current in this branch')
    mocks.checkFirmware.mockRejectedValueOnce(new Error('catalogue offline'))
    fireEvent.click(screen.getByRole('button', { name: /^Check OpenWrt catalogue/ }))
    await screen.findByText('Check failed: catalogue offline. No current result is available.')
    expect(screen.queryByText('Current in this branch')).toBeNull()
  })
  it('does not offer catalogue requests to viewers', async () => {
    render(<Firmware session={{ role: 'viewer' } as SessionInfo} />)
    await screen.findAllByText('Gateway')
    expect(screen.queryByRole('button', { name: /^Check OpenWrt catalogue/ })).toBeNull()
  })
  it('restricts artifact links to the official HTTPS origin', () => {
    expect(officialFirmwareURL('https://downloads.openwrt.org/releases/image.bin')).toBeTruthy()
    for (const value of ['javascript:alert(1)', 'http://downloads.openwrt.org/a', 'https://downloads.openwrt.org.evil/a', 'https://user:pass@downloads.openwrt.org/a']) expect(officialFirmwareURL(value)).toBeUndefined()
  })
})
