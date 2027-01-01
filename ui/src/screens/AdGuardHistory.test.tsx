import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AdGuardHistory, hourSpan } from './AdGuardHistory'
import { ApiError } from '../lib/api'
import type { SessionInfo } from '../lib/api'
import type { AdGuardHistory as History } from '../lib/integrations'

const mocks = vi.hoisted(() => ({ adguardHistory: vi.fn(), setAdguardHistory: vi.fn(), reauthenticate: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))
// jsdom has no canvas: only uPlot is replaced, so the real TimeChart and its text alternative run.
vi.mock('uplot', () => ({ default: class { setSize() {} destroy() {} } }))

const to = Date.UTC(2026, 10, 24, 14)
const off: History = { enabled: false, interval_s: 3600, revision: 0, changed_at: null, changed_by: '', last_attempt_at: null, last_success_at: null,
  last_outcome: '', bucket_s: 3600, retention_days: 90, range: '24h', from: to - 24 * 3_600_000, to, points: [] }
const on: History = { ...off, enabled: true, revision: 4, changed_at: to - 86_400_000, changed_by: 'owner', last_attempt_at: to - 600_000, last_outcome: 'ok' }
const owner = { role: 'owner' } as SessionInfo

describe('AdGuardHistory', () => {
  beforeEach(() => { vi.clearAllMocks(); mocks.reauthenticate.mockResolvedValue({}) })

  it('starts off with one sentence and no empty plots, and lets only an owner with a saved connection turn it on', async () => {
    mocks.adguardHistory.mockResolvedValue(off)
    const { unmount } = render(<AdGuardHistory session={{ role: 'admin' } as SessionInfo} connection="configured" />)
    await screen.findByText('History is off. Nothing is polled until the Owner turns it on.')
    expect(screen.queryByRole('img')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Turn history on' })).toBeNull()
    unmount()
    const { unmount: unmountUnconfigured } = render(<AdGuardHistory session={owner} connection="none" />)
    expect(await screen.findByRole('button', { name: 'Turn history on' })).toHaveProperty('disabled', true)
    expect(screen.getByText('Save an AdGuard Home connection before turning history on.')).toBeTruthy()
    unmountUnconfigured()
    // A connection that cannot be read keeps history from being turned on, but never from being turned off.
    const { unmount: unmountUnreadable } = render(<AdGuardHistory session={owner} connection="unreadable" />)
    expect(await screen.findByRole('button', { name: 'Turn history on' })).toHaveProperty('disabled', true)
    unmountUnreadable()
    mocks.adguardHistory.mockResolvedValueOnce(on)
    const { unmount: unmountUnreadableOn } = render(<AdGuardHistory session={owner} connection="unreadable" />)
    expect(await screen.findByRole('button', { name: 'Turn history off' })).toHaveProperty('disabled', false)
    unmountUnreadableOn()
    mocks.setAdguardHistory.mockResolvedValue({ ...off, enabled: true, interval_s: 900, revision: 3, changed: true })
    mocks.adguardHistory.mockResolvedValueOnce(off).mockResolvedValue({ ...off, enabled: true, interval_s: 900, revision: 3, changed_at: to })
    const saved = vi.fn()
    // The schedule was read at revision 0, the connection shown above at 2: turning on is sent with the connection's,
    // so it can only authorize the server on screen.
    render(<AdGuardHistory session={owner} connection="configured" endpoint="https://dns.example" connectionRevision={2} onScheduleSaved={saved} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Turn history on' }))
    // Focus moves into the form that replaced the button.
    expect(document.activeElement).toBe(screen.getByLabelText('Poll interval'))
    fireEvent.change(screen.getByLabelText('Poll interval'), { target: { value: '900' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    const form = screen.getByRole('form', { name: 'Turn history on' })
    expect(form.textContent).toContain('reads the statistics of https://dns.example')
    fireEvent.click(within(form).getByRole('button', { name: 'Turn history on' }))
    await waitFor(() => expect(mocks.setAdguardHistory).toHaveBeenCalledWith(true, 900, 2))
    expect(saved).toHaveBeenCalledWith(2, 3)
    expect(mocks.reauthenticate).toHaveBeenCalledWith('fixture-reauth')
    expect(mocks.reauthenticate.mock.invocationCallOrder[0]).toBeLessThan(mocks.setAdguardHistory.mock.invocationCallOrder[0])
    // Focus returns to the schedule's actions as they are now.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Turn history off' })))
  })

  it('sends the revision the form opened with, and shows the current schedule when someone changed it since', async () => {
    mocks.adguardHistory.mockResolvedValueOnce(on).mockResolvedValue({ ...on, enabled: false, revision: 5 })
    mocks.setAdguardHistory.mockRejectedValue(new ApiError(409, 'the history schedule was changed since this form was opened; nothing was changed.'))
    render(<AdGuardHistory session={owner} connection="configured" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change interval' }))
    fireEvent.change(screen.getByLabelText('Poll interval'), { target: { value: '900' } })
    expect(screen.getByText('Polls every 15 minutes from now on. Stored hours are kept.')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save interval' }))
    await waitFor(() => expect(mocks.setAdguardHistory).toHaveBeenCalledWith(true, 900, 4))
    expect((await screen.findByRole('alert')).textContent).toMatch(/Nothing was changed/)
    expect(await screen.findByRole('button', { name: 'Turn history on' })).toBeTruthy()
    expect(screen.queryByRole('form')).toBeNull()
  })

  it('returns focus to the action that opened a form when it is cancelled', async () => {
    mocks.adguardHistory.mockResolvedValue(on)
    render(<AdGuardHistory session={owner} connection="configured" />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change interval' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Change interval' }))
  })

  it('says a poll failed, why and what to do, and keeps the stored hours on screen', async () => {
    mocks.adguardHistory.mockResolvedValue({ ...on, last_outcome: 'clock_skew', last_success_at: to - 4_200_000,
      points: [{ hour: to - 7_200_000, queries: 120, blocked: 12 }] })
    render(<AdGuardHistory session={owner} connection="configured" />)
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toMatch(/Last poll failed/)
    expect(alert.textContent).toMatch(/differ by more than 5 minutes.*Set both clocks by NTP/)
    expect(screen.getByText(/Latest stored hour/).textContent).toMatch(/120 queries, 12 blocked by filtering rules .*1 stored hour in the last 24 hours/)
  })

  it('tells a Viewer whom to ask rather than naming a check only an Admin or Owner has', async () => {
    mocks.adguardHistory.mockResolvedValue({ ...on, last_outcome: 'unreachable' })
    const { unmount } = render(<AdGuardHistory session={{ role: 'viewer' } as SessionInfo} connection="configured" />)
    expect((await screen.findByRole('alert')).textContent).toMatch(/Ask an Admin or Owner to run Check AdGuard/)
    unmount()
    const { unmount: unmountAdmin } = render(<AdGuardHistory session={{ role: 'admin' } as SessionInfo} connection="configured" />)
    expect((await screen.findByRole('alert')).textContent).toMatch(/Check AdGuard above tests the saved connection/)
    unmountAdmin()
    // Check AdGuard is not offered while the connection cannot be read: the first step is to read it again.
    render(<AdGuardHistory session={{ role: 'admin' } as SessionInfo} connection="unreadable" />)
    expect((await screen.findByRole('alert')).textContent).toMatch(/cannot be read right now: use Retry loading settings above first, then Check AdGuard tests/)
  })

  it('keeps the range button on the range shown when another fails to load, and retries it', async () => {
    mocks.adguardHistory.mockResolvedValueOnce({ ...on, points: [{ hour: to - 3_600_000, queries: 5, blocked: 1 }] })
      .mockRejectedValueOnce(new Error('timed out'))
      .mockResolvedValue({ ...on, range: '7d', from: to - 168 * 3_600_000, points: [{ hour: to - 3_600_000, queries: 5, blocked: 1 }] })
    render(<AdGuardHistory session={owner} connection="configured" />)
    await screen.findByRole('img', { name: /^DNS queries per hour, last 24 hours/ })
    fireEvent.click(screen.getByRole('button', { name: 'Last 7 days' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/The last 7 days could not be loaded: timed out\. Showing the last 24 hours/)
    expect(screen.getByRole('button', { name: 'Last 24 hours' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: 'Last 7 days' }).getAttribute('aria-pressed')).toBe('false')
    fireEvent.click(screen.getByRole('button', { name: 'Retry loading history' }))
    await screen.findByRole('img', { name: /^DNS queries per hour, last 7 days/ })
    expect(mocks.adguardHistory).toHaveBeenLastCalledWith('7d')
    expect(screen.getByRole('button', { name: 'Last 7 days' }).getAttribute('aria-pressed')).toBe('true')
    // Retry's button is gone once the range loads: focus goes to the range now shown.
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Last 7 days' }))
  })

  it('names the one hour every figure covers, and lists every hour of the range with the missing ones', async () => {
    mocks.adguardHistory.mockResolvedValue({ ...on,
      points: [{ hour: to - 5 * 3_600_000, queries: 120, blocked: 12 }, { hour: to - 3_600_000, queries: 80, blocked: 4 }] })
    render(<AdGuardHistory session={owner} connection="configured" />)
    const chart = await screen.findByRole('img', { name: /^DNS queries per hour/ })
    const summary = chart.getAttribute('aria-label')!
    expect(summary).toContain(`2 stored hours, each the count for one hour. Latest hour, ${hourSpan(to - 3_600_000)}: 80 queries.`)
    fireEvent.click(screen.getByText('View hourly data'))
    const details = screen.getByText('View hourly data').closest('details')!
    act(() => { details.open = true; details.dispatchEvent(new Event('toggle')) })
    const rows = within(screen.getByRole('table')).getAllByRole('row').slice(1).map((row) => row.textContent)
    expect(rows[0]).toBe(`${hourSpan(to - 3_600_000)}804`)
    expect(rows[1]).toBe(`${screen.getByRole('table').querySelector('.adguard-history-gap th')!.textContent}Nothing stored (3 hours)`)
    // The label names the year once the fixture's year is no longer the current one.
    expect(rows[1]).toMatch(/^\d{1,2} \w+( \d{4})?, \d\d:00–\d\d:00Nothing/)
    expect(rows[2]).toBe(`${hourSpan(to - 5 * 3_600_000)}12012`)
    expect(rows.at(-1)).toMatch(/Nothing stored \(19 hours\)$/)
  })

  describe('across a daylight-saving change', () => {
    const zone = process.env.TZ
    afterEach(() => { process.env.TZ = zone })
    it('gives both ends of the hour their UTC offset', () => {
      process.env.TZ = 'America/Los_Angeles'
      // 2026-11-01 01:00 PDT, an hour that ends at 01:00 PST.
      expect(hourSpan(Date.UTC(2026, 10, 1, 8))).toMatch(/01:00 UTC−07:00–01:00 UTC−08:00$/)
      expect(hourSpan(Date.UTC(2026, 10, 2, 8))).toMatch(/00:00–01:00$/)
    })
  })
})
