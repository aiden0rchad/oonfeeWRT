import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Alerts } from './Alerts'
import type { Device, SessionInfo } from '../lib/api'
import type { AlertResponse, AlertRule } from '../lib/alerts'

const mocks = vi.hoisted(() => ({ alerts: vi.fn(), saveAlertRule: vi.fn(), deleteAlertRule: vi.fn(), saveAlertDelivery: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks }))
const session = (role = 'owner') => ({ role } as SessionInfo)
const devices = [{ id: 7, name: 'Gateway' }] as Device[]
const response = (): AlertResponse => ({ rules: [], incidents: [], evaluated_at: null, delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' } })
const rule = (over: Partial<AlertRule>): AlertRule => ({
  id: 1, name: 'Rule', condition: 'device_offline', device_id: 7, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600,
  enabled: true, state: 'clear', since: null, value: null, observed_at: null, reason: '', ...over,
})
const openTab = async (name: string) => fireEvent.click(await screen.findByRole('tab', { name }))

describe('Alerts', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    window.history.replaceState(null, '', '/alerts')
    mocks.alerts.mockResolvedValue(response())
    mocks.saveAlertRule.mockResolvedValue(rule({ id: 1, name: 'Gateway offline', enabled: false, state: 'disabled' }))
    mocks.saveAlertDelivery.mockResolvedValue(response().delivery)
  })
  it('shows one empty state that counts only enabled rules, and says watching only while evaluation is current', async () => {
    const rules = [rule({ id: 1 }), rule({ id: 2, enabled: false, state: 'disabled' })]
    mocks.alerts.mockResolvedValueOnce({ ...response(), rules, evaluated_at: Date.now() / 1000 })
      .mockResolvedValue({ ...response(), rules, evaluated_at: null })
    render(<Alerts devices={devices} session={session()} />)
    await screen.findByText('No open incidents. 1 rule is watching.')
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('No open incidents. 1 rule is enabled.')
    expect(mocks.saveAlertRule).not.toHaveBeenCalled()
    expect(mocks.saveAlertDelivery).not.toHaveBeenCalled()
    await openTab('Delivery')
    expect(screen.getByText('In app only')).toBeTruthy()
  })
  it('keeps owner controls out of the viewer workflow', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), rules: [rule({ name: 'Gateway offline' })] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    await openTab('Rules')
    expect(screen.queryByRole('button', { name: 'Create rule' })).toBeNull()
    fireEvent.click(await screen.findByText('Gateway offline'))
    const panel = await screen.findByRole('heading', { name: 'What to check' })
    expect(panel).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Save rule' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull()
    expect(screen.queryByLabelText('Rule name')).toBeNull()
    await openTab('Delivery')
    expect(screen.queryByRole('button', { name: 'Save delivery settings' })).toBeNull()
  })
  it('creates disabled-by-default rules with explicit durations', async () => {
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Gateway offline' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledWith({ name: 'Gateway offline', condition: 'device_offline', device_id: 7, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, enabled: false }, undefined))
    expect(mocks.saveAlertDelivery).not.toHaveBeenCalled()
  })
  it('deletes a rule only after the confirmation in the panel footer, keeping focus on the pair', async () => {
    mocks.deleteAlertRule.mockResolvedValue({ deleted: true })
    mocks.alerts.mockResolvedValue({ ...response(), rules: [rule({ id: 4, name: 'Slow WAN', condition: 'wan_latency', threshold: 80 })] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByText('Slow WAN'))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(document.activeElement?.textContent).toBe('Confirm delete'))
    const footer = document.querySelector('.property-panel-footer') as HTMLElement
    fireEvent.click(within(footer).getAllByRole('button', { name: 'Cancel' }).at(-1)!)
    await waitFor(() => expect(document.activeElement?.textContent).toBe('Delete'))
    expect(mocks.deleteAlertRule).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(mocks.deleteAlertRule).toHaveBeenCalledWith(4))
  })
  it('closes the panel as soon as the controller acknowledges a delete, before the reload ends', async () => {
    mocks.deleteAlertRule.mockResolvedValue({ deleted: true })
    let finishReload: (value: AlertResponse) => void = () => {}
    const rules = [rule({ id: 3, name: 'Slow WAN' }), rule({ id: 4, name: 'Lossy WAN' })]
    mocks.alerts.mockResolvedValueOnce({ ...response(), rules })
      .mockImplementation(() => new Promise<AlertResponse>((resolve) => { finishReload = resolve }))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByText('Slow WAN'))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Confirm delete' }))
    await waitFor(() => expect(document.querySelector('.property-panel')).toBeNull())
    expect(screen.queryByText('The controller no longer holds this rule.')).toBeNull()
    expect(screen.getByText('Rule deleted.')).toBeTruthy()
    await waitFor(() => expect(document.activeElement?.closest('tr[data-row]')?.textContent).toContain('Lossy WAN'))
    finishReload({ ...response(), rules: [rules[1]] })
  })
  it('keeps a save that completes after the panel moved on out of the other rule’s form', async () => {
    let finishSave: (value: AlertRule) => void = () => {}
    mocks.saveAlertRule.mockImplementation(() => new Promise<AlertRule>((resolve) => { finishSave = resolve }))
    // The reload after the save fails, so the list shows exactly what the save acknowledged.
    mocks.alerts.mockResolvedValueOnce({ ...response(), rules: [rule({ id: 3, name: 'Slow WAN', enabled: false }), rule({ id: 4, name: 'Lossy WAN', enabled: false })] })
      .mockRejectedValue(new Error('refresh unavailable'))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    const table = await screen.findByRole('table', { name: 'Alert rules' })
    fireEvent.click(within(table).getByText('Slow WAN'))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Slow WAN renamed' } })
    fireEvent.click(screen.getByLabelText('Enable this rule'))
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    fireEvent.click(within(table).getByText('Lossy WAN'))
    await screen.findByRole('heading', { name: 'Lossy WAN' })
    finishSave(rule({ id: 3, name: 'Slow WAN renamed', enabled: true }))
    await waitFor(() => expect(within(table).getByText('Slow WAN renamed')).toBeTruthy())
    expect((screen.getByLabelText('Rule name') as HTMLInputElement).value).toBe('Lossy WAN')
    expect((screen.getByLabelText('Enable this rule') as HTMLInputElement).checked).toBe(false)
  })
  it('says a failed refresh inside the incident panel, with Retry', async () => {
    const data = { ...response(), evaluated_at: Date.now() / 1000, rules: [rule({ id: 1, name: 'Slow WAN', state: 'firing' })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'device_offline' as const, state: 'firing' as const,
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'sent' as const, delivery_error: '' }] }
    mocks.alerts.mockResolvedValueOnce(data).mockRejectedValueOnce(new Error('refresh unavailable')).mockResolvedValue(data)
    render(<Alerts devices={devices} session={session('viewer')} />)
    fireEvent.click(within(await screen.findByRole('table', { name: 'Open incidents' })).getByText('Slow WAN'))
    await screen.findByRole('heading', { name: 'What to check' })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    const panel = document.querySelector('.property-panel') as HTMLElement
    await within(panel).findByText(/Alerts could not refresh: refresh unavailable/)
    fireEvent.click(within(panel).getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(within(panel).queryByText(/Alerts could not refresh/)).toBeNull())
  })
  it('never carries a new-rule draft into an existing rule the panel moves to', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), rules: [rule({ id: 3, name: 'Slow WAN', condition: 'wan_latency', threshold: 80, enabled: true })] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Unfinished' } })
    fireEvent.click(within(screen.getByRole('table', { name: 'Alert rules' })).getByText('Slow WAN'))
    await screen.findByRole('heading', { name: 'Slow WAN' })
    expect((screen.getByLabelText('Rule name') as HTMLInputElement).value).toBe('Slow WAN')
    expect((screen.getByLabelText('Enable this rule') as HTMLInputElement).checked).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledTimes(1))
    expect(mocks.saveAlertRule).toHaveBeenCalledWith(expect.objectContaining({ name: 'Slow WAN', condition: 'wan_latency', threshold: 80, enabled: true }), 3)
  })
  it('leaves another rule’s panel open when an earlier delete is acknowledged', async () => {
    let acknowledge: (value: unknown) => void = () => {}
    mocks.deleteAlertRule.mockImplementation(() => new Promise((resolve) => { acknowledge = resolve }))
    mocks.alerts.mockResolvedValueOnce({ ...response(), rules: [rule({ id: 3, name: 'Slow WAN' }), rule({ id: 4, name: 'Lossy WAN' })] })
      .mockResolvedValue({ ...response(), rules: [rule({ id: 4, name: 'Lossy WAN' })] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    const table = await screen.findByRole('table', { name: 'Alert rules' })
    fireEvent.click(within(table).getByText('Slow WAN'))
    fireEvent.click(await screen.findByRole('button', { name: 'Delete' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Confirm delete' }))
    fireEvent.click(within(table).getByText('Lossy WAN'))
    await screen.findByRole('heading', { name: 'Lossy WAN' })
    acknowledge({ deleted: true })
    await screen.findByText('Rule deleted.')
    await waitFor(() => expect(within(table).queryByText('Slow WAN')).toBeNull())
    expect(screen.getByRole('heading', { name: 'Lossy WAN' })).toBeTruthy()
    expect(window.location.search).toBe('?tab=rules&rule=4')
  })
  describe('with the panel docked (1280 px and wider)', () => {
    beforeEach(() => vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('min-width: 1280px'), media: query, addEventListener: () => {}, removeEventListener: () => {},
    })))
    afterEach(() => vi.unstubAllGlobals())
    it('closes an unlisted rule’s panel on Escape although other rows are listed', async () => {
      window.history.replaceState(null, '', '/alerts?tab=rules&rule=999')
      mocks.alerts.mockResolvedValue({ ...response(), rules: [rule({ id: 3, name: 'Slow WAN' })] })
      render(<Alerts devices={devices} session={session()} />)
      const heading = await screen.findByRole('heading', { name: 'Rule 999' })
      fireEvent.keyDown(heading, { key: 'Escape' })
      await waitFor(() => expect(document.querySelector('.property-panel')).toBeNull())
      expect(window.location.search).toBe('?tab=rules')
      await waitFor(() => expect(document.activeElement?.closest('tr[data-row]')?.textContent).toContain('Slow WAN'))
    })
    it('says a failed refresh once, on the page beside the panel, not again inside it', async () => {
      const data = { ...response(), evaluated_at: Date.now() / 1000, rules: [rule({ id: 3, name: 'Slow WAN' })] }
      mocks.alerts.mockResolvedValueOnce(data).mockRejectedValue(new Error('refresh unavailable'))
      render(<Alerts devices={devices} session={session('viewer')} />)
      await openTab('Rules')
      fireEvent.click(within(await screen.findByRole('table', { name: 'Alert rules' })).getByText('Slow WAN'))
      await screen.findByRole('heading', { name: 'What to check' })
      fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
      expect(await screen.findAllByText(/Alerts could not refresh/)).toHaveLength(1)
      expect(within(document.querySelector('.property-panel') as HTMLElement).queryByText(/Alerts could not refresh/)).toBeNull()
    })
  })
  it('keeps an acknowledged rule save when the reload after it fails', async () => {
    const saved = rule({ id: 4, name: 'Renamed', condition: 'wan_latency', threshold: 120 })
    mocks.alerts.mockResolvedValueOnce({ ...response(), rules: [rule({ id: 4, name: 'Slow WAN', condition: 'wan_latency', threshold: 80 })] })
      .mockRejectedValue(new Error('refresh unavailable'))
    mocks.saveAlertRule.mockResolvedValue(saved)
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByText('Slow WAN'))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Renamed' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await screen.findAllByText(/Alerts could not refresh: refresh unavailable/)
    await screen.findByRole('heading', { name: 'Renamed' })
    expect(within(screen.getByRole('table', { name: 'Alert rules' })).getByText('> 120 ms')).toBeTruthy()
    // Cancel returns to the acknowledged record, not to the configuration the save replaced.
    fireEvent.click(within(document.querySelector('.property-panel-footer') as HTMLElement).getByRole('button', { name: 'Cancel' }))
    expect((screen.getByLabelText('Rule name') as HTMLInputElement).value).toBe('Renamed')
    expect((screen.getByLabelText('Above (ms)') as HTMLInputElement).value).toBe('120')
  })
  it('typesets thresholds by the number rules and shows a missing measurement as unknown, never zero', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, rules: [
      rule({ id: 1, name: 'Slow WAN', condition: 'wan_latency', threshold: 80, state: 'firing', value: null }),
      rule({ id: 2, name: 'Lossy WAN', condition: 'wan_loss', threshold: 3, state: 'pending' }),
      rule({ id: 3, name: 'Gateway offline', condition: 'device_offline' }),
    ] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    const table = await screen.findByRole('table', { name: 'Alert rules' })
    expect(within(table).getByText('> 80 ms').textContent).toBe('>\u00a080\u00a0ms')
    expect(within(table).getByText('> 3%').textContent).toBe('>\u00a03%')
    fireEvent.click(within(table).getByText('Slow WAN'))
    await screen.findByRole('heading', { name: 'What to check' })
    // In a panel row a missing value is said inline, not behind a small popover target.
    expect(screen.getByText('No measurement is recorded for this rule')).toBeTruthy()
    expect(document.body.textContent).not.toMatch(/\b0(\.0)?\s?ms/)
    // Device offline measures nothing: no value row at all.
    fireEvent.click(within(table).getByText('Gateway offline'))
    await screen.findByRole('heading', { name: 'Gateway offline' })
    expect(screen.queryByText('Last value')).toBeNull()
  })
  it('opens an incident in the panel with its delivery failure, unknown value and rule', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, rules: [rule({ id: 1, name: 'Slow WAN', condition: 'wan_latency', threshold: 80, state: 'firing' })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'wan_latency', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'failed', delivery_error: 'webhook returned 502' }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(table).getByText('Failed')).toBeTruthy()
    fireEvent.click(within(table).getByText('Slow WAN'))
    await screen.findByRole('heading', { name: 'What to check' })
    const panel = document.querySelector('.property-panel') as HTMLElement
    expect(within(panel).getAllByText('Firing').length).toBeGreaterThan(0)
    expect(within(panel).getByText('webhook returned 502')).toBeTruthy()
    expect(within(panel).getByText('No measurement was recorded for this incident')).toBeTruthy()
    fireEvent.click(within(panel).getByRole('button', { name: 'Open rule' }))
    await waitFor(() => expect(window.location.search).toBe('?tab=rules&rule=1'))
  })
  it('names the next step of an open below-plan incident whose plan was cleared, and keeps the vantage point beside its value', async () => {
    const reason = 'No internet plan is set. Set one in Settings → Site, then run a new speed test'
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000,
      rules: [rule({ id: 1, name: 'Slow line', condition: 'speed_below_plan', device_id: 0, threshold: 80, state: 'unknown', reason })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow line', device_id: 0, device_name: '', condition: 'speed_below_plan', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: 42, delivery_state: 'sent', delivery_error: '' }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(table).getByText(/42\.0% of plan, measured from the controller host/)).toBeTruthy()
    fireEvent.click(within(table).getByText('Slow line'))
    await screen.findByRole('heading', { name: 'What to check' })
    const panel = document.querySelector('.property-panel') as HTMLElement
    expect(within(panel).getByText(reason, { exact: false })).toBeTruthy()
    expect(within(panel).queryByText(/run another test/)).toBeNull()
    expect(within(panel).getAllByText(/of plan, measured from the controller host/).length).toBeGreaterThan(0)
  })
  it('preserves omitted delivery secrets and requires explicit removal', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), delivery: { ...response().delivery, configured: true, enabled: true, host: 'notify.example' } })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Save delivery settings' }))
    await waitFor(() => expect(mocks.saveAlertDelivery).toHaveBeenCalledWith({ enabled: true }))
    await screen.findByText('Notification delivery saved.')
    fireEvent.click(screen.getByRole('button', { name: 'Remove webhook' }))
    expect(mocks.saveAlertDelivery).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Confirm removal' }))
    await waitFor(() => expect(mocks.saveAlertDelivery).toHaveBeenLastCalledWith({ enabled: false, url: '', bearer_token: '' }))
  })
  it('does not call failed loading a clean alert state', async () => {
    mocks.alerts.mockRejectedValue(new Error('storage unavailable'))
    render(<Alerts devices={devices} session={session()} />)
    await screen.findByText(/Alerts could not refresh: storage unavailable/)
    expect(screen.queryByText(/No open incidents/)).toBeNull()
  })
  it('shows the loaded delivery setting immediately and preserves an unsaved choice through refresh', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), delivery: { ...response().delivery, configured: true, enabled: true, host: 'notify.example' } })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    const enabled = await screen.findByRole('checkbox', { name: 'Enable external notification delivery' }) as HTMLInputElement
    expect(enabled.checked).toBe(true)
    fireEvent.click(enabled)
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(mocks.alerts).toHaveBeenCalledTimes(2))
    expect(enabled.checked).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Save delivery settings' }))
    await waitFor(() => expect(mocks.saveAlertDelivery).toHaveBeenCalledWith({ enabled: false }))
  })
  it('retains unresolved incident counts when evidence is unavailable or evaluation stops', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), counts: { open_incidents: 4 }, evaluated_at: Date.now() / 1000 - 600 })
    render(<Alerts devices={devices} session={session()} />)
    await screen.findByText(/4 incidents are open/)
    expect(screen.queryByText(/No open incidents/)).toBeNull()
    expect(screen.getByText(/Rule evaluation is not recent/)).toBeTruthy()
  })
  it.each(['disable', 'remove'] as const)('retains the acknowledged delivery %s when the following refresh fails', async (operation) => {
    const delivery = { ...response().delivery, configured: true, enabled: true, host: 'notify.example' }
    mocks.alerts.mockResolvedValueOnce({ ...response(), delivery }).mockRejectedValue(new Error('refresh unavailable'))
    mocks.saveAlertDelivery.mockResolvedValue(operation === 'remove' ? response().delivery : { ...delivery, enabled: false })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    const enabled = await screen.findByRole('checkbox', { name: 'Enable external notification delivery' }) as HTMLInputElement
    expect(enabled.checked).toBe(true)
    if (operation === 'remove') {
      fireEvent.click(screen.getByRole('button', { name: 'Remove webhook' }))
      fireEvent.click(screen.getByRole('button', { name: 'Confirm removal' }))
    } else {
      fireEvent.click(enabled)
      fireEvent.click(screen.getByRole('button', { name: 'Save delivery settings' }))
    }
    await screen.findByText(/Alerts could not refresh: refresh unavailable/)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save delivery settings' }).hasAttribute('disabled')).toBe(false))
    expect(enabled.checked).toBe(false)
    if (operation === 'remove') expect(screen.queryByRole('button', { name: 'Remove webhook' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Save delivery settings' }))
    await waitFor(() => expect(mocks.saveAlertDelivery).toHaveBeenLastCalledWith({ enabled: false }))
  })
})
