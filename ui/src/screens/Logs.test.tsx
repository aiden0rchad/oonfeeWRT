import { fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { EventRow } from '../lib/api'
import { Logs } from './Logs'

const mocks = vi.hoisted(() => ({ devices: vi.fn(), events: vi.fn(), eventDetail: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))

beforeEach(() => {
  vi.resetAllMocks()
  history.replaceState(null, '', '/logs')
  localStorage.clear()
  mocks.devices.mockResolvedValue({ devices: [] })
})

it.each([9e15, -9e15, Number.NaN, Number.POSITIVE_INFINITY])('renders an unrepresentable timestamp (%s) as unknown in the table and event panel', async (ts) => {
  const event = { ID: 1, TS: ts, Event: 'router.log', Severity: 'warning', Category: 'router', Detail: { message: 'Bad clock' } } as EventRow
  mocks.events.mockResolvedValue({
    events: [event], total: 1, limit: 100, scope: 'general', next_before: null,
    facets: { category: [], severity: [] },
    coverage: { complete: true, expected_devices: 0, observed_devices: 0, gaps: [] },
  })
  mocks.eventDetail.mockResolvedValue(event)
  const { container } = render(<Logs />)
  const entry = await screen.findByText('router.log')
  expect(container.querySelector('.logs-time')?.textContent).toBe('—')
  fireEvent.click(entry)
  const panel = await screen.findByRole('dialog')
  expect(within(panel).getByText('ISO 8601 (UTC)').parentElement?.textContent).toContain('—')
  expect(within(panel).getByText('Time').parentElement?.textContent).toContain('—')
  expect(container.textContent).not.toMatch(/NaN|Invalid Date|undefined/)
})

it('shows why a stored line is information beside the router text it explains', async () => {
  const message = 'hostapd: phy1-ap0: nl80211: kernel reports: key addition failed'
  const event = { ID: 2, TS: 1_800_000_000, Event: 'openwrt.log', Severity: 'info', Category: 'system', InIface: 'phy1-ap0',
    Detail: { message, condition: 'wifi_fast_roam_followed', explanation: 'Probably harmless.' } } as EventRow
  mocks.events.mockResolvedValue({
    events: [event], total: 1, limit: 100, scope: 'general', next_before: null,
    facets: { category: [], severity: [] },
    coverage: { complete: true, expected_devices: 0, observed_devices: 0, gaps: [] },
  })
  mocks.eventDetail.mockResolvedValue(event)
  render(<Logs />)
  fireEvent.click(await screen.findByText(message))
  const panel = await screen.findByRole('dialog')
  expect(await within(panel).findByText('What this means')).toBeTruthy()
  expect(within(panel).getByText('Probably harmless.')).toBeTruthy()
  expect(within(panel).getByText(message)).toBeTruthy()
})
