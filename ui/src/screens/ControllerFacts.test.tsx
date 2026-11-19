import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ControllerFacts } from './ControllerFacts'

const mocks = vi.hoisted(() => ({ dashboard: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks, isDemo: false }))

describe('ControllerFacts', () => {
  beforeEach(() => vi.clearAllMocks())

  it('shows poll focus and series count read once from the dashboard endpoint', async () => {
    mocks.dashboard.mockResolvedValue({ focused_devices: 2, series_count: 1234 })
    render(<ControllerFacts />)
    expect(screen.getAllByText('Reading…')).toHaveLength(2)
    expect(await screen.findByText('1,234')).toBeTruthy()
    expect(screen.getByText('Devices in poll focus').closest('.settings-row')?.textContent).toContain('2')
    expect(mocks.dashboard).toHaveBeenCalledTimes(1)
  })

  it('round 2: shows why the read failed and reads again only on Retry', async () => {
    mocks.dashboard.mockRejectedValueOnce(new Error('dashboard offline')).mockResolvedValueOnce({ focused_devices: 1, series_count: 7 })
    render(<ControllerFacts />)
    expect(await screen.findByText(/Could not read polling facts: dashboard offline/)).toBeTruthy()
    expect(mocks.dashboard).toHaveBeenCalledTimes(1)
    const retry = screen.getByRole('button', { name: 'Retry' })
    retry.focus()
    fireEvent.click(retry)
    expect(document.activeElement).toBe(retry)
    await waitFor(() => expect(screen.getByText('Devices in poll focus').closest('.settings-row')?.textContent).toContain('1'))
    expect(mocks.dashboard).toHaveBeenCalledTimes(2)
    // The button stays (so keyboard focus stays on it) and now reads Read again.
    expect(screen.getByRole('button', { name: 'Read again' })).toBeTruthy()
  })
  it('round 4: the pending Retry reports aria-disabled and ignores clicks while reading', async () => {
    let finish!: (value: unknown) => void
    mocks.dashboard.mockRejectedValueOnce(new Error('offline')).mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
    render(<ControllerFacts />)
    const retry = await screen.findByRole('button', { name: 'Retry' })
    fireEvent.click(retry)
    await waitFor(() => expect(retry.getAttribute('aria-disabled')).toBe('true'))
    fireEvent.click(retry)
    expect(mocks.dashboard).toHaveBeenCalledTimes(2)
    finish({ focused_devices: 0, series_count: 1 })
    await waitFor(() => expect(retry.getAttribute('aria-disabled')).toBeNull())
  })

  it('says unavailable, not zero, when the read fails', async () => {
    mocks.dashboard.mockRejectedValue(new Error('offline'))
    render(<ControllerFacts />)
    expect(await screen.findAllByText('Unavailable')).toHaveLength(2)
    expect(screen.queryByText('0')).toBeNull()
  })
})
