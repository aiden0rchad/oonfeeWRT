import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { WiFiQuality, WiFiQualityResponse } from '../lib/api'

const api = { wifiQuality: vi.fn() }
vi.mock('../lib/api', () => ({ api }))
const { WiFiQualityPanel } = await import('./WiFiQuality')

const reading = (over: Partial<WiFiQuality> = {}): WiFiQuality => ({
  device_id: 3, name: 'Lounge AP', status: 'online', score: null, freshness: 'fresh',
  bucket_start: Date.now() - 600_000, as_of: Date.now() - 300_000,
  reason: 'Not computed: 2.4 GHz (radio1) has no retry rate. The radios that have every input are not scored alone.',
  clients_covered: 1, clients_associated: 2, clients_unattributed: 0,
  radios: [
    { radio_key: 'radio0', band: '5g', state: 'measured', score: 82, missing: [], client_experience: 84,
      utilization_pct: 30, retry_pct: 6, clients_covered: 1, clients_associated: 1 },
    { radio_key: 'radio1', band: '2g', state: 'unavailable', score: null, missing: ['retry'],
      reason: 'No retry rate was recorded: it needs every associated client\u2019s counters in a poll.',
      client_experience: null, utilization_pct: 55, retry_pct: null, clients_covered: 0, clients_associated: 1 },
  ],
  ...over,
})
const respond = (quality: WiFiQuality) => api.wifiQuality.mockResolvedValue({ access_points: [quality] } as unknown as WiFiQualityResponse)

describe('Wi-Fi quality on the device panel', () => {
  it('keeps the dash for a null reading, with its reason, and never scores the access point from the radio that has every input', async () => {
    respond(reading())
    render(<WiFiQualityPanel deviceID={3} />)
    const reason = 'Not computed: 2.4 GHz (radio1) has no retry rate. The radios that have every input are not scored alone.'
    // The reason is printed under the dash, so the dash is not a second, focusable copy of it.
    expect(await screen.findByRole('img', { name: 'Unknown' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: `Unknown: ${reason}` })).toBeNull()
    expect(screen.getByText(reason).className).toBe('wifi-quality-reason')
    expect(document.querySelector('.wifi-quality-of')?.textContent).toBe(' out of 100')
    expect(screen.getByText((_, node) => node?.className === 'wifi-quality-note'
      && node.textContent === '1 of 2 clients measured · five-minute window ending 5 min ago')).toBeTruthy()

    const radios = screen.getAllByRole('listitem').filter((item) => item.closest('.wifi-quality-radios'))
    expect(within(radios[0]).getByText('5 GHz (radio0)')).toBeTruthy()
    expect(within(radios[0]).getByText('82')).toBeTruthy()
    const missing = within(radios[1])
    // Its reason is printed below, so the dash is text that names no reason: the paragraph says it once.
    expect(missing.getByRole('img', { name: 'Unknown score' })).toBeTruthy()
    expect(missing.queryByRole('button', { name: /^Unknown/ })).toBeNull()
    expect(missing.getByText('Retries').nextSibling?.textContent).toBe('not recorded')
    expect(missing.getByText('Utilisation').nextSibling?.textContent).toBe('55%')
    expect(missing.getByText(/needs every associated client/)).toBeTruthy()
  })

  it('shows the score with its coverage and every component of every radio', async () => {
    respond(reading({ score: 82, reason: undefined, radios: [reading().radios[0]], clients_associated: 1 }))
    render(<WiFiQualityPanel deviceID={3} />)
    expect(await screen.findByText('out of 100, its lowest radio', { exact: false })).toBeTruthy()
    const radio = within(screen.getAllByRole('listitem')[0])
    expect(['Client experience', 'Utilisation', 'Retries', 'Clients'].map((label) => radio.getByText(label).nextSibling?.textContent))
      .toEqual(['84', '30%', '6.0%', '1 of 1 client measured'])
  })

  it('says a radio that is off or had no clients is left out, not unknown', async () => {
    respond(reading({ score: 82, reason: undefined, radios: [reading().radios[0],
      { ...reading().radios[1], state: 'no_clients', missing: [], reason: undefined, clients_associated: 0 }] }))
    render(<WiFiQualityPanel deviceID={3} />)
    expect(await screen.findByText('No clients, left out')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /^Unknown/ })).toBeNull()
  })

  it('says the reading could not be loaded, as an alert with a Retry that loads it', async () => {
    api.wifiQuality.mockImplementation(() => Promise.reject(new Error('HTTP 503')))
    render(<WiFiQualityPanel deviceID={3} />)
    const alert = await screen.findByRole('alert')
    expect(alert.querySelector('.wifi-quality-failed')?.textContent).toBe('The reading could not be loaded.')
    expect(alert.querySelector('.wifi-quality-reason')?.textContent).toBe('HTTP 503')
    respond(reading())
    fireEvent.click(within(alert).getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('5 GHz (radio0)')).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
    // The Retry button is gone; focus moved to the reading instead of dropping to the page.
    expect(document.activeElement).toBe(document.querySelector('.wifi-quality-panel'))
  })

  it('keeps Retry focusable while it runs, and ignores a second press', async () => {
    api.wifiQuality.mockImplementation(() => Promise.reject(new Error('HTTP 503')))
    render(<WiFiQualityPanel deviceID={3} />)
    const button = within(await screen.findByRole('alert')).getByRole('button', { name: 'Retry' })
    api.wifiQuality.mockClear()
    api.wifiQuality.mockImplementation(() => new Promise(() => {}))
    fireEvent.click(button)
    const pending = await screen.findByRole('button', { name: 'Retrying…' })
    expect(pending.getAttribute('aria-disabled')).toBe('true')
    expect((pending as HTMLButtonElement).disabled).toBe(false)
    fireEvent.click(pending)
    expect(api.wifiQuality).toHaveBeenCalledTimes(1)
  })

  it('shows placeholders only after 150 ms, and adds "Still loading…" after 10 s', async () => {
    vi.useFakeTimers()
    try {
      api.wifiQuality.mockImplementation(() => new Promise(() => {}))
      const { container } = render(<WiFiQualityPanel deviceID={3} />)
      await act(() => vi.advanceTimersByTimeAsync(100))
      expect(container.querySelector('.wifi-quality-block')).toBeNull()
      await act(() => vi.advanceTimersByTimeAsync(100))
      expect(container.querySelectorAll('.wifi-quality-block').length).toBeGreaterThan(0)
      expect(container.textContent).not.toMatch(/Still loading…$/)
      await act(() => vi.advanceTimersByTimeAsync(10_000))
      expect(container.textContent).toMatch(/Still loading…$/)
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps the last reading when a refresh fails, says so in an alert and offers Retry', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      respond(reading())
      render(<WiFiQualityPanel deviceID={3} />)
      await screen.findByText('5 GHz (radio0)')
      api.wifiQuality.mockImplementation(() => Promise.reject(new Error('HTTP 503')))
      await vi.advanceTimersByTimeAsync(60_000)
      const alert = await screen.findByRole('alert')
      expect(alert.querySelector('.wifi-quality-failed')?.textContent).toBe('The reading could not be refreshed. The one shown was loaded before.')
      expect(alert.querySelector('.wifi-quality-reason')?.textContent).toBe('HTTP 503')
      expect(within(alert).getByRole('button', { name: 'Retry' })).toBeTruthy()
      expect(screen.getByText('5 GHz (radio0)')).toBeTruthy()

      // The user has reached Retry, and the scheduled refresh recovers first: the button goes, and the focus moves
      // to the reading rather than drop to the page.
      within(alert).getByRole('button', { name: 'Retry' }).focus()
      respond(reading())
      await vi.advanceTimersByTimeAsync(60_000)
      await vi.waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
      expect(document.activeElement).toBe(document.querySelector('.wifi-quality-panel'))
    } finally {
      vi.useRealTimers()
    }
  })

  it('labels a reading from an older bucket as last observed, beside the score', async () => {
    respond(reading({ freshness: 'last_observed', as_of: Date.now() - 3_600_000 }))
    render(<WiFiQualityPanel deviceID={3} />)
    const observed = await screen.findByText((_, node) => node?.className === 'wifi-quality-observed')
    expect(observed.textContent).toBe('Last observed 1 h ago')
    expect(observed.closest('.wifi-quality-score')).toBeTruthy()
  })

  it('puts the calculation behind a disclosure with each weight on its own line', async () => {
    respond(reading())
    render(<WiFiQualityPanel deviceID={3} />)
    fireEvent.click(await screen.findByText('How Wi-Fi quality is calculated'))
    const weights = screen.getAllByRole('listitem').filter((item) => item.closest('.wifi-quality-method-body')).map((item) => item.textContent)
    expect(weights).toEqual([
      'Half: the average wifi-v1 score of the clients on the radio',
      'A quarter: airtime headroom, 100 minus utilisation',
      'A quarter: retry headroom, 100 minus the retry rate',
    ])
  })
})
