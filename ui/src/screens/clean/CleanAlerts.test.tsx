import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { CleanAlerts } from './CleanAlerts'
import type { Device } from '../../lib/api'
import type { AlertResponse, AlertRule } from '../../lib/alerts'

const mocks = vi.hoisted(() => ({ alerts: vi.fn(), saveAlertRule: vi.fn(), deleteAlertRule: vi.fn(), saveAlertDelivery: vi.fn() }))
vi.mock('../../lib/api', () => ({ api: mocks }))

const devices = [{ id: 7, name: 'Gateway' }] as Device[]
const nowSeconds = () => Math.floor(Date.now() / 1000)
const rule = (over: Partial<AlertRule>): AlertRule => ({
  id: 1, name: 'Rule', condition: 'device_offline', device_id: 7, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600,
  enabled: true, state: 'clear', since: null, value: null, observed_at: null, reason: '', ...over,
})
const response = (over: Partial<AlertResponse> = {}): AlertResponse => ({
  rules: [], incidents: [], evaluated_at: nowSeconds(),
  delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' }, ...over,
})

describe('CleanAlerts', () => {
  beforeEach(() => { vi.clearAllMocks(); mocks.alerts.mockResolvedValue(response()) })
  afterEach(() => { cleanup(); vi.useRealTimers() })

  it('renders a delivery failure as an alert', async () => {
    mocks.alerts.mockResolvedValue(response({ delivery: { ...response().delivery, last_error: 'webhook returned 500' } }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('webhook returned 500')
  })

  it('lists only firing rules with their count, device, age and value', async () => {
    mocks.alerts.mockResolvedValue(response({
      rules: [
        rule({ id: 1, name: 'Gateway offline', state: 'firing', since: nowSeconds() - 120 }),
        rule({ id: 2, name: 'Slow WAN', condition: 'wan_latency', device_id: 99, state: 'firing', since: nowSeconds() - 30, value: 250 }),
        rule({ id: 3, name: 'Pending rule', state: 'pending' }),
        rule({ id: 4, name: 'Quiet rule', state: 'clear' }),
        rule({ id: 5, name: 'Off rule', state: 'disabled', enabled: false }),
      ],
    }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const section = await screen.findByRole('region', { name: 'Firing now (2)' })
    expect(within(section).getAllByRole('listitem')).toHaveLength(2)
    expect(within(section).getByText('Gateway offline')).toBeTruthy()
    expect(within(section).getByText('Slow WAN')).toBeTruthy()
    expect(within(section).getByText('Gateway')).toBeTruthy()
    expect(within(section).getByText('Device 99')).toBeTruthy()
    expect(within(section).getByText('Since 2 min ago')).toBeTruthy()
    expect(within(section).getByText(/Value 250 ms/)).toBeTruthy()
    for (const hidden of ['Pending rule', 'Quiet rule', 'Off rule']) expect(screen.queryByText(hidden)).toBeNull()
  })

  it('never shows a missing firing value as zero', async () => {
    mocks.alerts.mockResolvedValue(response({ rules: [rule({ name: 'Lossy', condition: 'wan_loss', state: 'firing', since: nowSeconds() - 5, value: null })] }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const section = await screen.findByRole('region', { name: 'Firing now (1)' })
    expect(within(section).getByRole('button', { name: /^Unknown:/ })).toBeTruthy()
    expect(section.textContent).not.toMatch(/Value\s*0/)
  })

  it('says nothing is firing only once data has loaded', async () => {
    let resolve!: (value: AlertResponse) => void
    mocks.alerts.mockReturnValue(new Promise<AlertResponse>((r) => { resolve = r }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    expect(screen.queryByText('No rules are firing')).toBeNull()
    await act(async () => { resolve(response()) })
    expect(screen.getByText('No rules are firing')).toBeTruthy()
  })

  it('does not report a failed first load as a clean state', async () => {
    mocks.alerts.mockRejectedValue(new Error('storage unavailable'))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    await screen.findByText('Alerts could not refresh: storage unavailable')
    expect(screen.queryByText('No rules are firing')).toBeNull()
  })

  it('lists only open incidents and summarises delivery', async () => {
    mocks.alerts.mockResolvedValue(response({
      incidents: [
        { id: 1, rule_id: 1, rule_name: 'Gateway offline', device_id: 7, device_name: 'Gateway', condition: 'device_offline', state: 'firing', started_at: nowSeconds() - 3600, resolved_at: null, value: null, delivery_state: 'not_configured', delivery_error: '' },
        { id: 2, rule_id: 2, rule_name: 'Old problem', device_id: 7, device_name: 'Gateway', condition: 'wan_loss', state: 'resolved', started_at: nowSeconds() - 7200, resolved_at: nowSeconds() - 3600, value: 9, delivery_state: 'sent', delivery_error: '' },
      ],
      delivery: { configured: true, enabled: true, host: 'notify.example', last_attempt_at: null, last_success_at: null, last_error: '' },
    }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const incidents = await screen.findByRole('region', { name: 'Open incidents (1)' })
    expect(within(incidents).getByText('Gateway offline')).toBeTruthy()
    expect(screen.queryByText('Old problem')).toBeNull()
    const delivery = screen.getByRole('region', { name: 'Notification delivery' })
    expect(within(delivery).getByText('notify.example')).toBeTruthy()
    expect(within(delivery).getByText('Yes')).toBeTruthy()
    expect(within(delivery).getByText('never')).toBeTruthy()
  })

  it('uses the server total when open incidents fall outside the listed history', async () => {
    mocks.alerts.mockResolvedValue(response({ counts: { open_incidents: 1 } }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const incidents = await screen.findByRole('region', { name: 'Open incidents (1)' })
    expect(within(incidents).getByText(/1 more open incident is not in the newest 100/)).toBeTruthy()
    expect(screen.queryByText('No open incidents')).toBeNull()
  })

  it('keeps the hidden-open-incidents notice inside the grid and the safety notices above it', async () => {
    mocks.alerts.mockResolvedValue(response({
      counts: { open_incidents: 3 },
      evaluated_at: null,
      delivery: { configured: true, enabled: true, host: 'ntfy.example', last_attempt_at: 1, last_success_at: null, last_error: 'HTTP 500' },
    }))
    const { container } = render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    const incidents = await screen.findByRole('region', { name: 'Open incidents (3)' })
    const grid = container.querySelector('.clean-alerts-grid') as HTMLElement
    expect(grid.contains(incidents)).toBe(true)
    expect(within(incidents).getByText(/3 more open incidents are not in the newest 100/)).toBeTruthy()
    expect(within(grid).getAllByRole('region').map((r) => r.getAttribute('aria-labelledby'))).toEqual([
      'clean-alerts-firing', 'clean-alerts-incidents', 'clean-alerts-delivery',
    ])
    expect(grid.querySelector('.clean-alerts-delivery')?.getAttribute('aria-labelledby')).toBe('clean-alerts-delivery')
    // Delivery failure and the first-evaluation hint stay full width, above the grid.
    for (const notice of [screen.getByRole('alert'), screen.getByText(/Waiting for the first rule evaluation/)]) {
      expect(grid.contains(notice)).toBe(false)
      expect(notice.compareDocumentPosition(grid) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    }
  })

  it('reports no open incidents when the server total is zero or absent', async () => {
    mocks.alerts.mockResolvedValue(response({ counts: { open_incidents: 0 } }))
    const first = render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    expect(await screen.findByText('No open incidents')).toBeTruthy()
    first.unmount()
    mocks.alerts.mockResolvedValue(response())
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    expect(await screen.findByText('No open incidents')).toBeTruthy()
    expect(screen.queryByText(/more open incident/)).toBeNull()
  })

  it('is read-only: no mutating API is called, and Manage rules hands off to Full', async () => {
    mocks.alerts.mockResolvedValue(response({
      rules: [rule({ state: 'firing', since: nowSeconds() - 10 })],
      delivery: { configured: true, enabled: true, host: 'notify.example', last_attempt_at: null, last_success_at: null, last_error: 'boom' },
    }))
    const onShowFull = vi.fn()
    render(<CleanAlerts devices={devices} onShowFull={onShowFull} />)
    await screen.findByRole('region', { name: 'Firing now (1)' })
    const manage = screen.getByRole('button', { name: 'Manage rules' })
    for (const button of screen.getAllByRole('button')) if (button !== manage) fireEvent.click(button)
    expect(screen.queryByRole('textbox')).toBeNull()
    expect(screen.queryByRole('checkbox')).toBeNull()
    expect(onShowFull).not.toHaveBeenCalled()
    fireEvent.click(manage)
    expect(onShowFull).toHaveBeenCalledTimes(1)
    for (const mutator of [mocks.saveAlertRule, mocks.deleteAlertRule, mocks.saveAlertDelivery]) expect(mutator).not.toHaveBeenCalled()
  })

  it.each([
    ['never evaluated', null, /Waiting for the first rule evaluation/],
    ['evaluated long ago', nowSeconds() - 600, /Rule evaluation is not recent/],
  ])('warns when rules are %s', async (_name, evaluated_at, hint) => {
    mocks.alerts.mockResolvedValue(response({ evaluated_at }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    expect((await screen.findByText(hint)).getAttribute('role')).toBe('status')
  })

  it('shows no staleness hint for a recent evaluation', async () => {
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    await screen.findByText('No rules are firing')
    expect(screen.queryByText(/Waiting for the first rule evaluation|Rule evaluation is not recent/)).toBeNull()
  })

  it('keeps previous rules visible with an error banner when a refresh fails', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    mocks.alerts
      .mockResolvedValueOnce(response({ rules: [rule({ name: 'Gateway offline', state: 'firing', since: nowSeconds() - 60 })] }))
      .mockRejectedValue(new Error('refresh unavailable'))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    await act(async () => { await Promise.resolve() })
    expect(screen.getByText('Gateway offline')).toBeTruthy()
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(mocks.alerts).toHaveBeenCalledTimes(2)
    expect(screen.getByRole('alert').textContent).toContain('Alerts could not refresh: refresh unavailable')
    expect(screen.getByText('Gateway offline')).toBeTruthy()
    expect(screen.getByRole('region', { name: 'Firing now (1)' })).toBeTruthy()
  })

  it('aborts the in-flight request on unmount and before the next refresh', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const signals: AbortSignal[] = []
    mocks.alerts.mockImplementation((signal: AbortSignal) => { signals.push(signal); return new Promise(() => {}) })
    const { unmount } = render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    expect(signals).toHaveLength(1)
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(signals).toHaveLength(2)
    expect(signals[0].aborted).toBe(true)
    expect(signals[1].aborted).toBe(false)
    unmount()
    expect(signals[1].aborted).toBe(true)
    vi.advanceTimersByTime(60_000)
    expect(signals).toHaveLength(2)
  })

  it('does not surface a superseded (aborted) request as an error', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    mocks.alerts.mockImplementation((signal: AbortSignal) => new Promise((_, reject) => {
      signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    }))
    render(<CleanAlerts devices={devices} onShowFull={vi.fn()} />)
    await act(async () => { vi.advanceTimersByTime(30_000) })
    expect(mocks.alerts).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByText('Loading alerts…')).toBeTruthy()
  })
})
