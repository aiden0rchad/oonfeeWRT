import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { WireGuardPeersView } from './WireGuardPeers'
import { ApiError } from '../lib/api'
import type { WireGuardPeer, WireGuardPeersResult } from '../lib/api'

const mocks = vi.hoisted(() => ({ wireGuardPeers: vi.fn(), setWireGuardPeerSetting: vi.fn(), stats: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))
vi.mock('uplot', () => ({ default: class { setSize() {} destroy() {} } }))

const KEY = 'AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8='
const peer = (extra: Partial<WireGuardPeer> = {}): WireGuardPeer => ({
  public_key: KEY, handshake_state: 'observed', last_handshake: 1_800_000_000, handshake_age_s: 9 * 3600, rx_bytes: 1000, tx_bytes: 500,
  series_key: `wg0 ${KEY}`, stale_after_min: null, setting_revision: 0, setting_changed_at: null, judgement: 'off',
  judgement_reason: 'No stale threshold is set, so this peer is never judged', ...extra,
})
const result = (extra: Partial<WireGuardPeersResult> = {}): WireGuardPeersResult => ({
  device_id: 1, device_name: 'Gateway', device_mac: '02:00:00:00:33:01', paused: false, state: 'peers', read_at: 1_800_000_000,
  interval_s: 300, stale_after_s: 900, fresh_for_s: 900, rule_active: false, interfaces: [{ name: 'wg0', peers: [peer()] }], ...extra,
})

describe('WireGuardPeersView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.stats.mockImplementation((kind: string, device_id: number, key: string) => Promise.resolve({ device_id, kind, key, resolution: '5m', points: [] }))
  })

  it('keeps no WireGuard, no peers and unavailable apart', async () => {
    mocks.wireGuardPeers.mockResolvedValue(result({ state: 'absent', interfaces: [] }))
    const { unmount } = render(<WireGuardPeersView deviceID={1} />)
    expect(await screen.findByText('No WireGuard interfaces on this router')).toBeTruthy()
    unmount()

    mocks.wireGuardPeers.mockResolvedValue(result({ state: 'no_peers', interfaces: [{ name: 'wg0', peers: [] }] }))
    const second = render(<WireGuardPeersView deviceID={1} />)
    expect(await screen.findByText(/No peers configured/)).toBeTruthy()
    expect(screen.getByText(/WireGuard is set up \(wg0\)/)).toBeTruthy()
    second.unmount()

    mocks.wireGuardPeers.mockResolvedValue(result({ state: 'unavailable', reason: 'The router has no /usr/bin/wg.', interfaces: [] }))
    render(<WireGuardPeersView deviceID={1} />)
    expect(await screen.findByText('WireGuard read unavailable')).toBeTruthy()
    expect(screen.getByText('The router has no /usr/bin/wg.')).toBeTruthy()
    expect(screen.getByText(/this is not the same as no WireGuard or no peers/)).toBeTruthy()
    expect(screen.queryByText('No WireGuard interfaces on this router')).toBeNull()
    expect(screen.queryByText(/No peers configured/)).toBeNull()
  })

  it('never calls an idle peer without a threshold down, and says a handshake is not proof', async () => {
    mocks.wireGuardPeers.mockResolvedValue(result())
    render(<WireGuardPeersView deviceID={1} />)
    expect(await screen.findByText('Not judged')).toBeTruthy()
    expect(screen.queryByText(/down/i, { selector: '.ui-status-word' })).toBeNull()
    // Said right above the rows (seen first at narrow widths and 200% zoom), and in full below them.
    const [short, full] = screen.getAllByText(/A handshake age is not proof of connectivity/)
    const firstPeer = screen.getAllByRole('button', { expanded: false })[0]
    expect(short.compareDocumentPosition(firstPeer) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(full.compareDocumentPosition(firstPeer) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy()
    expect(screen.getByText(/No WireGuard stale-handshake rule is enabled/)).toBeTruthy()
  })

  it('counts down the life the controller says the read has left, not a full window from receipt', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout', 'performance', 'Date'] })
    try {
      mocks.wireGuardPeers.mockResolvedValue(result({ fresh_for_s: 10 }))
      render(<WireGuardPeersView deviceID={1} />)
      await vi.waitFor(() => expect(screen.getByText('Not judged')).toBeTruthy())
      await act(async () => { vi.advanceTimersByTime(15_000) })
      expect(screen.getByText('WireGuard read unavailable')).toBeTruthy()
      expect(screen.queryByText('Not judged')).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })

  it('saves a threshold with the revision and device it was opened with, and reloads on a conflict', async () => {
    mocks.wireGuardPeers.mockResolvedValue(result())
    mocks.setWireGuardPeerSetting.mockRejectedValueOnce(new ApiError(409, 'this peer’s threshold was changed since this editor was opened.'))
    render(<WireGuardPeersView deviceID={1} canSet />)
    const row = await screen.findByRole('button', { expanded: false })
    fireEvent.click(row)
    // The detail opens right after its row, and the row names it.
    const detail = document.getElementById(row.getAttribute('aria-controls') ?? '')
    expect(detail?.closest('li')).toBe(row.closest('li'))
    fireEvent.change(screen.getByLabelText('Judge stale after'), { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save threshold' }))
    await waitFor(() => expect(mocks.setWireGuardPeerSetting).toHaveBeenCalledWith(1, 'wg0', KEY, 30, 0, '02:00:00:00:33:01'))
    expect(await screen.findByText(/The current threshold is being loaded/)).toBeTruthy()
    await waitFor(() => expect(mocks.wireGuardPeers).toHaveBeenCalledTimes(2))
  })

  it('keeps an unsaved threshold choice when a newer saved one arrives, and saves against the new revision', async () => {
    mocks.wireGuardPeers.mockResolvedValueOnce(result())
    mocks.wireGuardPeers.mockResolvedValue(result({ interfaces: [{ name: 'wg0', peers: [peer({ stale_after_min: 60, setting_revision: 1, setting_changed_at: 1_800_000_000, judgement: 'within' })] }] }))
    mocks.setWireGuardPeerSetting.mockRejectedValueOnce(new ApiError(409, 'this peer’s threshold was changed since this editor was opened.'))
    mocks.setWireGuardPeerSetting.mockResolvedValueOnce({ changed: true, setting: { stale_after_min: 30, revision: 2, changed_at: 1_800_000_100, changed_by: 'owner' } })
    render(<WireGuardPeersView deviceID={1} canSet />)
    fireEvent.click(await screen.findByRole('button', { expanded: false }))
    const select = screen.getByLabelText('Judge stale after') as HTMLSelectElement
    fireEvent.change(select, { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save threshold' }))
    expect(await screen.findByText(/changed to 1 h since you started editing/)).toBeTruthy()
    expect((screen.getByLabelText('Judge stale after') as HTMLSelectElement).value).toBe('30')
    expect(screen.getByText(/judged stale once its latest handshake is older than 1 h/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Save threshold' }))
    await waitFor(() => expect(mocks.setWireGuardPeerSetting).toHaveBeenLastCalledWith(1, 'wg0', KEY, 30, 1, '02:00:00:00:33:01'))
  })

  it('keeps an unsaved threshold choice through an unavailable read, and offers Save only once the peer is read again', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout', 'performance', 'Date'] })
    try {
      mocks.wireGuardPeers.mockResolvedValueOnce(result())
      mocks.wireGuardPeers.mockResolvedValueOnce(result({ state: 'unavailable', reason: 'The router did not answer the last poll.', interfaces: [] }))
      mocks.wireGuardPeers.mockResolvedValue(result())
      render(<WireGuardPeersView deviceID={1} canSet />)
      await vi.waitFor(() => expect(screen.getByRole('button', { expanded: false })).toBeTruthy())
      fireEvent.click(screen.getByRole('button', { expanded: false }))
      fireEvent.change(screen.getByLabelText('Judge stale after'), { target: { value: '30' } })
      await act(async () => { vi.advanceTimersByTime(60_000) })
      await vi.waitFor(() => expect(screen.getByText('WireGuard read unavailable')).toBeTruthy())
      expect(screen.queryByRole('button', { name: 'Save threshold' })).toBeNull()
      await act(async () => { vi.advanceTimersByTime(60_000) })
      await vi.waitFor(() => expect((screen.getByLabelText('Judge stale after') as HTMLSelectElement).value).toBe('30'))
      expect((screen.getByRole('button', { name: 'Save threshold' }) as HTMLButtonElement).disabled).toBe(false)
    } finally {
      vi.useRealTimers()
    }
  })

  it('drops the conflict when the newer saved threshold already is the unsaved choice', async () => {
    mocks.wireGuardPeers.mockResolvedValueOnce(result())
    mocks.wireGuardPeers.mockResolvedValue(result({ interfaces: [{ name: 'wg0', peers: [peer({ stale_after_min: 30, setting_revision: 1, setting_changed_at: 1_800_000_000, judgement: 'within' })] }] }))
    mocks.setWireGuardPeerSetting.mockRejectedValueOnce(new ApiError(409, 'this peer’s threshold was changed since this editor was opened.'))
    render(<WireGuardPeersView deviceID={1} canSet />)
    fireEvent.click(await screen.findByRole('button', { expanded: false }))
    fireEvent.change(screen.getByLabelText('Judge stale after'), { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save threshold' }))
    await waitFor(() => expect(screen.getByText(/judged stale once its latest handshake is older than 30 min/)).toBeTruthy())
    expect(screen.queryByRole('alert')).toBeNull()
    expect((screen.getByRole('button', { name: 'Save threshold' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
