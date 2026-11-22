import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Alerts } from './Alerts'
import type { Device, SessionInfo } from '../lib/api'
import type { AlertChannel, AlertResponse, AlertRule } from '../lib/alerts'

const mocks = vi.hoisted(() => ({ alerts: vi.fn(), saveAlertRule: vi.fn(), setAlertRuleEnabled: vi.fn(), deleteAlertRule: vi.fn(), saveAlertDelivery: vi.fn(),
  saveAlertChannel: vi.fn(), deleteAlertChannel: vi.fn(), testAlertChannel: vi.fn(), setPrivateNtfy: vi.fn(), reauthenticate: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks }))
const session = (role = 'owner') => ({ role } as SessionInfo)
const devices = [{ id: 7, name: 'Gateway' }] as Device[]
const response = (): AlertResponse => ({ rules: [], incidents: [], evaluated_at: null, delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' },
  channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' } })
const rule = (over: Partial<AlertRule>): AlertRule => ({
  id: 1, name: 'Rule', condition: 'device_offline', category: 'device', urgency: 'critical', device_id: 7, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600,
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
    expect(screen.queryByRole('button', { name: 'Save webhook settings' })).toBeNull()
  })
  it('creates disabled-by-default rules with explicit durations', async () => {
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Gateway offline' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledWith({ name: 'Gateway offline', condition: 'device_offline', device_id: 7, threshold: 0, hold_seconds: 300, cooldown_seconds: 3600, urgency: 'critical', enabled: false }, undefined))
    expect(mocks.saveAlertDelivery).not.toHaveBeenCalled()
  })
  it('keeps an urgency the owner named, even the default, when the condition changes, and blocks a memory threshold that could never fire', async () => {
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Memory' } })
    const urgency = screen.getByRole('combobox', { name: 'Urgency' }) as HTMLSelectElement
    const condition = screen.getByRole('combobox', { name: 'Condition' })
    const shown = () => urgency.options[urgency.selectedIndex]?.textContent
    // Untouched, urgency follows the condition's default, and says which it is.
    fireEvent.change(condition, { target: { value: 'memory_use' } })
    expect(shown()).toBe('Use condition default (Warning)')
    fireEvent.change(condition, { target: { value: 'device_offline' } })
    expect(shown()).toBe('Use condition default (Critical)')
    // Naming Critical, the default here, is a change of the select's value (a browser reports it), and it stays.
    expect(urgency.value).not.toBe('critical')
    fireEvent.change(urgency, { target: { value: 'critical' } })
    fireEvent.change(condition, { target: { value: 'memory_use' } })
    expect(shown()).toBe('Critical')
    const above = screen.getByLabelText('Above (% average over five minutes)')
    fireEvent.change(above, { target: { value: '100' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    expect(await screen.findByText('The memory threshold must be greater than zero and below 100%.')).toBeTruthy()
    expect(mocks.saveAlertRule).not.toHaveBeenCalled()
    fireEvent.change(above, { target: { value: '95' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledWith(expect.objectContaining({ condition: 'memory_use', threshold: 95, urgency: 'critical' }), undefined))
  })
  it('files a roaming rule under Wi-Fi on an access point and takes only a whole number of roams', async () => {
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByRole('button', { name: 'Create rule' }))
    fireEvent.change(await screen.findByLabelText('Rule name'), { target: { value: 'Hall roaming' } })
    fireEvent.change(screen.getByRole('combobox', { name: 'Condition' }), { target: { value: 'roam_rate' } })
    expect(screen.getByText('Category: Wi-Fi, set by the condition.')).toBeTruthy()
    expect(screen.getByRole('combobox', { name: 'Access point' })).toBeTruthy()
    const above = screen.getByLabelText('Above (roams in an hour)') as HTMLInputElement
    fireEvent.change(above, { target: { value: '2.5' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    // The field itself refuses a fraction (step 1), so the form never submits it.
    expect(above.validity.stepMismatch).toBe(true)
    await new Promise((resolve) => setTimeout(resolve, 50))
    expect(mocks.saveAlertRule).not.toHaveBeenCalled()
    fireEvent.change(above, { target: { value: '40' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledWith(expect.objectContaining({ condition: 'roam_rate', threshold: 40, urgency: 'warning', device_id: 7 }), undefined))
  })
  it('locks every setting but Enabled while the rule has an open incident, and links to it', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, rules: [rule({ id: 1, name: 'Gateway offline', state: 'firing' })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Gateway offline', device_id: 7, device_name: 'Gateway', condition: 'device_offline', category: 'device', urgency: 'critical', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'sent', delivery_error: '' }] })
    window.history.replaceState(null, '', '/alerts?tab=rules&rule=1')
    render(<Alerts devices={devices} session={session()} />)
    expect(await screen.findByText('Rule settings are locked until the open incident recovers.')).toBeTruthy()
    // The settings sit in one disabled fieldset (jsdom does not report its controls as :disabled); Enabled is outside it.
    const fieldset = screen.getByRole('combobox', { name: 'Urgency' }).closest('fieldset')!
    expect(fieldset.disabled).toBe(true)
    expect(fieldset.contains(screen.getByLabelText('Rule name'))).toBe(true)
    const enable = screen.getByRole('checkbox', { name: 'Enable this rule' }) as HTMLInputElement
    expect(fieldset.contains(enable) || enable.disabled).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Open the incident' }))
    await waitFor(() => expect(window.location.search).toBe('?incident=9'))
    window.history.replaceState(null, '', '/alerts')
  })
  it('locks a rule whose open incident is not listed, saves only Enabled, and unlocks on the save’s answer when the refresh fails', async () => {
    // The controller names open incident 3, older than the newest 100 listed, so there is no link to it; the list
    // still shows an older firing row of the rule. The refresh after the save fails.
    mocks.alerts.mockResolvedValueOnce({ ...response(), evaluated_at: Date.now() / 1000, counts: { open_incidents: 1 },
      rules: [rule({ id: 1, name: 'Gateway offline', state: 'firing', open_incident_id: 3 })],
      incidents: [{ id: 2, rule_id: 1, rule_name: 'Gateway offline', device_id: 7, device_name: 'Gateway', condition: 'device_offline', category: 'device', urgency: 'critical', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'sent', delivery_error: '' }] })
      .mockRejectedValue(new Error('refresh unavailable'))
    // Recovered meanwhile: the answer names no open incident, while the list loaded earlier still shows one firing.
    mocks.setAlertRuleEnabled.mockResolvedValue(rule({ id: 1, name: 'Gateway offline', enabled: false, state: 'disabled', open_incident_id: null }))
    window.history.replaceState(null, '', '/alerts?tab=rules&rule=1')
    render(<Alerts devices={devices} session={session()} />)
    expect(await screen.findByText('Rule settings are locked until the open incident recovers.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Open the incident' })).toBeNull()
    expect(screen.getByText(/older than the newest 100 retained incidents/)).toBeTruthy()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Enable this rule' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.setAlertRuleEnabled).toHaveBeenCalledWith(1, false))
    expect(mocks.saveAlertRule).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByText('Rule settings are locked until the open incident recovers.')).toBeNull())
    window.history.replaceState(null, '', '/alerts')
  })
  it('shows the stored settings while locked, so an earlier unsaved edit neither shows nor blocks Save', async () => {
    // A below-plan rule: the owner switches the draft to a device condition with no device, then the rule locks.
    const stored = rule({ id: 1, name: 'Slow line', condition: 'speed_below_plan', category: 'internet', urgency: 'warning', device_id: 0, threshold: 80, hold_seconds: 0 })
    mocks.alerts.mockResolvedValueOnce({ ...response(), evaluated_at: Date.now() / 1000, rules: [stored] })
      .mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, counts: { open_incidents: 1 }, rules: [{ ...stored, state: 'firing', open_incident_id: 4 }] })
    mocks.setAlertRuleEnabled.mockResolvedValue({ ...stored, enabled: false, state: 'disabled', open_incident_id: 4 })
    render(<Alerts devices={[]} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByText('Slow line'))
    fireEvent.change(await screen.findByRole('combobox', { name: 'Condition' }), { target: { value: 'device_offline' } })
    expect((screen.getByRole('button', { name: 'Save rule' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    expect(await screen.findByText('Rule settings are locked until the open incident recovers.')).toBeTruthy()
    expect((screen.getByRole('combobox', { name: 'Condition' }) as HTMLSelectElement).value).toBe('speed_below_plan')
    fireEvent.click(screen.getByRole('checkbox', { name: 'Enable this rule' }))
    const save = screen.getByRole('button', { name: 'Save rule' }) as HTMLButtonElement
    expect(save.disabled).toBe(false)
    fireEvent.click(save)
    await waitFor(() => expect(mocks.setAlertRuleEnabled).toHaveBeenCalledWith(1, false))
  })
  it('returns the urgency picker with the draft on Cancel', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), rules: [rule({ id: 4, name: 'Slow WAN', condition: 'wan_latency', category: 'internet', urgency: 'critical', threshold: 80 })] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    fireEvent.click(await screen.findByText('Slow WAN'))
    const urgency = await screen.findByRole('combobox', { name: 'Urgency' }) as HTMLSelectElement
    fireEvent.change(urgency, { target: { value: urgency.options[0].value } })
    expect(urgency.options[urgency.selectedIndex].textContent).toBe('Use condition default (Warning)')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(urgency.options[urgency.selectedIndex].textContent).toBe('Critical')
    fireEvent.click(screen.getByRole('button', { name: 'Save rule' }))
    await waitFor(() => expect(mocks.saveAlertRule).toHaveBeenCalledWith(expect.objectContaining({ urgency: 'critical' }), 4))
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
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'device_offline' as const, category: 'device' as const, urgency: 'critical' as const, state: 'firing' as const,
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
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'wan_latency', category: 'internet', urgency: 'warning', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'failed', delivery_error: 'webhook returned 502' }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(table).getByText('Failed')).toBeTruthy()
    fireEvent.click(within(table).getByText('Slow WAN'))
    await screen.findByRole('heading', { name: 'What to check' })
    const panel = document.querySelector('.property-panel') as HTMLElement
    expect(within(panel).getAllByText('Firing, warning').length).toBeGreaterThan(0)
    expect(within(panel).getByText('webhook returned 502')).toBeTruthy()
    expect(within(panel).getByText('No measurement was recorded for this incident')).toBeTruthy()
    fireEvent.click(within(panel).getByRole('button', { name: 'Open rule' }))
    await waitFor(() => expect(window.location.search).toBe('?tab=rules&rule=1'))
  })
  it('says an open incident whose rule lost its evidence is awaiting it, and never reads its value as measured now', async () => {
    const reason = 'Not every Wi-Fi router\u2019s log has been read without a break for the whole last hour; existing incidents are not resolved'
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000,
      rules: [rule({ id: 1, name: 'Office roaming', condition: 'roam_rate', category: 'wifi', threshold: 5, state: 'unknown', value: null, observed_at: null, reason, open_incident_id: 9 })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Office roaming', device_id: 7, device_name: 'Office AP', condition: 'roam_rate', category: 'wifi', urgency: 'warning', state: 'firing',
        started_at: Date.now() / 1000 - 3600, resolved_at: null, value: 6, delivery_state: 'sent', delivery_error: '' }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    const row = within(table).getByRole('row', { name: /^Office roaming/ })
    expect(row.textContent).toContain('awaiting evidence')
    expect(row.textContent).toContain('6\u00a0roams/h')
    fireEvent.click(within(table).getByText('Office roaming'))
    await screen.findByRole('heading', { name: 'What to check' })
    const panel = document.querySelector('.property-panel') as HTMLElement
    expect(within(panel).getAllByText('Firing, warning · awaiting evidence').length).toBeGreaterThan(0)
    expect(within(panel).getByText('Value when opened')).toBeTruthy()
    expect(within(panel).getByText(`${reason}.`, { exact: false })).toBeTruthy()
    fireEvent.click(within(panel).getByRole('button', { name: 'Open rule' }))
    await screen.findByText('Last evidence')
    expect(screen.getByText('None current')).toBeTruthy()
    expect(screen.queryByText('Not yet')).toBeNull()
    // The incident still holds the value it opened on, so the rule says what is missing now, not "never measured".
    expect(screen.getByText('Current value')).toBeTruthy()
    expect(screen.getByText('Awaiting fresh evidence')).toBeTruthy()
    expect(screen.queryByText('No measurement is recorded for this rule')).toBeNull()
  })
  it('says a rule that lost its evidence with no incident open is awaiting it, not that nothing was measured', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, rules: [
      rule({ id: 1, name: 'Office roaming', condition: 'roam_rate', category: 'wifi', threshold: 5, state: 'unknown', value: null, observed_at: null,
        reason: 'Not every Wi-Fi router\u2019s log has been read without a break for the whole last hour', open_incident_id: null }),
    ] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Rules')
    const table = await screen.findByRole('table', { name: 'Alert rules' })
    fireEvent.click(within(table).getByText('Office roaming'))
    await screen.findByText('Last evidence')
    expect(screen.getByText('Current value')).toBeTruthy()
    expect(screen.getByText('Awaiting fresh evidence')).toBeTruthy()
    expect(screen.queryByText('No measurement is recorded for this rule')).toBeNull()
  })
  it('ranks open incidents by urgency in its colour, filters by urgency from the URL, and groups rules by category', async () => {
    const open = (id: number, name: string, urgency: 'critical' | 'warning' | 'info', category: 'device' | 'internet' | 'system') => ({
      id, rule_id: id, rule_name: name, device_id: 7, device_name: 'Gateway', condition: 'device_offline' as const, category, urgency, state: 'firing' as const,
      started_at: Date.now() / 1000 - 600, resolved_at: null, value: null, delivery_state: 'sent' as const, delivery_error: '' })
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000,
      rules: [rule({ id: 1, name: 'Memory', condition: 'memory_use', category: 'system', urgency: 'info', threshold: 90 }),
        rule({ id: 2, name: 'Latency', condition: 'wan_latency', category: 'internet', urgency: 'warning', threshold: 80 }),
        rule({ id: 3, name: 'Offline', category: 'device', urgency: 'critical' })],
      // Newest first from the server: the info incident is the newest, the critical one the oldest.
      incidents: [open(1, 'Memory', 'info', 'system'), open(2, 'Latency', 'warning', 'internet'), open(3, 'Offline', 'critical', 'device')] })
    window.history.replaceState(null, '', '/alerts')
    const view = render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    const names = () => within(table).getAllByText(/^(Memory|Latency|Offline)$/).map((cell) => cell.textContent)
    expect(names()).toEqual(['Offline', 'Latency', 'Memory'])
    const tones = Array.from(table.querySelectorAll('tbody .ui-status')).map((status) => [status.textContent, status.getAttribute('data-tone')])
    expect(tones).toEqual([['Critical', 'critical'], ['Warning', 'warning'], ['Info', 'accent']])
    view.unmount()

    window.history.replaceState(null, '', '/alerts?urgency=warning')
    const filtered = render(<Alerts devices={devices} session={session('viewer')} />)
    const narrowed = await screen.findByRole('table', { name: 'Open incidents' })
    await waitFor(() => expect(within(narrowed).getAllByText(/^(Memory|Latency|Offline)$/).map((cell) => cell.textContent)).toEqual(['Latency']))
    filtered.unmount()

    window.history.replaceState(null, '', '/alerts?tab=rules')
    render(<Alerts devices={devices} session={session('viewer')} />)
    const rules = await screen.findByRole('table', { name: 'Alert rules' })
    // Each rule's name carries its category for assistive technology (the group rows are hidden from it); CSS draws
    // that text only in list rows, where the Category cell is not shown.
    await waitFor(() => expect(Array.from(rules.querySelectorAll('[data-rule]')).map((cell) => cell.textContent)).toEqual(['Offline, Device', 'Latency, Internet', 'Memory, System']))
    expect(Array.from(rules.querySelectorAll('tr.dg-group')).map((row) => row.textContent)).toEqual(['Device', 'Internet', 'System'])
  })
  it('keeps an active filter and its Clear filters when no open incident is listed', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000, rules: [rule({ id: 1, name: 'Gateway offline' })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Gateway offline', device_id: 7, device_name: 'Gateway', condition: 'device_offline', category: 'device', urgency: 'critical', state: 'resolved',
        started_at: Date.now() / 1000 - 600, resolved_at: Date.now() / 1000 - 60, value: null, delivery_state: 'sent', delivery_error: '' }] })
    window.history.replaceState(null, '', '/alerts?urgency=warning')
    render(<Alerts devices={devices} session={session()} />)
    expect(await screen.findByText('No open incidents match these filters.')).toBeTruthy()
    expect(screen.queryByText(/^No open incidents\./)).toBeNull()
    const clear = screen.getByRole('button', { name: 'Clear filters' })
    clear.focus()
    fireEvent.click(clear)
    await waitFor(() => expect(window.location.search).toBe(''))
    expect(screen.queryByRole('table', { name: 'Open incidents' })).toBeNull()
    // The grid and its controls are gone; focus is on the Open heading, not lost to the page.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Open' })))
    window.history.replaceState(null, '', '/alerts')
  })
  it('names the next step of an open below-plan incident whose plan was cleared, and keeps the vantage point beside its value', async () => {
    const reason = 'No internet plan is set. Set one in Settings → Site, then run a new speed test'
    mocks.alerts.mockResolvedValue({ ...response(), evaluated_at: Date.now() / 1000,
      rules: [rule({ id: 1, name: 'Slow line', condition: 'speed_below_plan', device_id: 0, threshold: 80, state: 'unknown', reason })],
      incidents: [{ id: 9, rule_id: 1, rule_name: 'Slow line', device_id: 0, device_name: '', condition: 'speed_below_plan', category: 'internet', urgency: 'warning', state: 'firing',
        started_at: Date.now() / 1000 - 600, resolved_at: null, value: 42, delivery_state: 'sent', delivery_error: '' }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(table).getByText(/42% of plan, measured from the controller host/)).toBeTruthy()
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
    fireEvent.click(await screen.findByRole('button', { name: 'Save webhook settings' }))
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
    const enabled = await screen.findByRole('checkbox', { name: 'Send automatic alerts to this webhook' }) as HTMLInputElement
    expect(enabled.checked).toBe(true)
    fireEvent.click(enabled)
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(mocks.alerts).toHaveBeenCalledTimes(2))
    expect(enabled.checked).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: 'Save webhook settings' }))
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
    const enabled = await screen.findByRole('checkbox', { name: 'Send automatic alerts to this webhook' }) as HTMLInputElement
    expect(enabled.checked).toBe(true)
    if (operation === 'remove') {
      fireEvent.click(screen.getByRole('button', { name: 'Remove webhook' }))
      fireEvent.click(screen.getByRole('button', { name: 'Confirm removal' }))
    } else {
      fireEvent.click(enabled)
      fireEvent.click(screen.getByRole('button', { name: 'Save webhook settings' }))
    }
    await screen.findByText(/Alerts could not refresh: refresh unavailable/)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save webhook settings' }).hasAttribute('disabled')).toBe(false))
    expect(enabled.checked).toBe(false)
    if (operation === 'remove') expect(screen.queryByRole('button', { name: 'Remove webhook' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Save webhook settings' }))
    await waitFor(() => expect(mocks.saveAlertDelivery).toHaveBeenLastCalledWith({ enabled: false }))
  })
  const channel = (over: Partial<AlertChannel> = {}): AlertChannel => ({
    id: 3, kind: 'ntfy', name: 'Phone', host: 'ntfy.example', revision: 'r1', enabled: true, queued: 0, last_attempt_at: null, last_success_at: null, last_error: '', ...over,
  })
  it('saves a new ntfy channel without sending, and only Send test reaches it', async () => {
    mocks.saveAlertChannel.mockResolvedValue(channel())
    mocks.alerts.mockResolvedValueOnce(response()).mockResolvedValue({ ...response(), channels: [channel()] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Add a channel' }))
    expect(screen.getByText(/to the ntfy server you set, under your topic/)).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Channel name'), { target: { value: 'Phone' } })
    fireEvent.change(screen.getByLabelText('ntfy server URL'), { target: { value: 'https://ntfy.example' } })
    fireEvent.change(screen.getByLabelText('Topic'), { target: { value: 'alerts' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save channel' }))
    await waitFor(() => expect(mocks.saveAlertChannel).toHaveBeenCalledWith(null, { kind: 'ntfy', name: 'Phone', enabled: true, server_url: 'https://ntfy.example', topic: 'alerts' }))
    await screen.findByText('Channel "Phone" saved. Nothing was sent; use Send test to check it.')
    expect(mocks.testAlertChannel).not.toHaveBeenCalled()
    mocks.testAlertChannel.mockResolvedValue({ sent: false, error: 'The ntfy server answered HTTP 403.' })
    fireEvent.click(screen.getByRole('button', { name: 'Send test to Phone' }))
    await screen.findByText('Test not sent to "Phone": The ntfy server answered HTTP 403.')
    expect(mocks.testAlertChannel).toHaveBeenCalledWith(3)
  })
  it('keeps stored secrets unless replaced, and shows the disclosure with every channel', async () => {
    const telegram = channel({ id: 4, kind: 'telegram', name: 'Team chat', host: 'api.telegram.org', enabled: false })
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel(), telegram] })
    mocks.saveAlertChannel.mockResolvedValue({ ...telegram, enabled: true })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    expect((await screen.findAllByText(/^When automatic alerts are on, this channel sends/)).length).toBe(2)
    expect(screen.getByText(/to Telegram \(api\.telegram\.org\) for the chat you set/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Edit Team chat' }))
    // The form opens in the card it edits, and takes focus there.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Edit Team chat' })))
    expect(screen.getByRole('article', { name: /Team chat/ }).contains(document.activeElement)).toBe(true)
    expect(screen.queryByLabelText('Channel type')).toBeNull()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Send automatic alerts to this channel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save channel' }))
    await waitFor(() => expect(mocks.saveAlertChannel).toHaveBeenCalledWith(4, { kind: 'telegram', name: 'Team chat', enabled: true }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Edit Team chat' })))
  })
  it('names the typed server in the disclosure, and keeps a typed token through a refused save', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel({ host: '10.7.43.46' })] })
    mocks.saveAlertChannel.mockRejectedValueOnce(new Error('ntfy server URL: localhost, loopback, link-local, shared and reserved addresses are never allowed.'))
      .mockResolvedValue(channel({ host: 'ntfy.example' }))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Edit Phone' }))
    const form = screen.getByRole('form', { name: 'Edit Phone' })
    expect(within(form).getByText(/to the ntfy server at 10\.7\.43\.46/)).toBeTruthy()
    fireEvent.change(within(form).getByLabelText('Replace server URL (optional)'), { target: { value: 'https://ntfy.example/' } })
    expect(within(form).getByText(/to the ntfy server at ntfy\.example,/)).toBeTruthy()
    expect(within(form).getByText(/A stored access token, if this channel has one, will be sent to the server at ntfy\.example\./)).toBeTruthy()
    // Another port on the stored host is another server: the kept token still goes with it, so the warning stays.
    fireEvent.change(within(form).getByLabelText('Replace server URL (optional)'), { target: { value: 'https://10.7.43.46:8443' } })
    expect(within(form).getByText(/will be sent to the server at 10\.7\.43\.46\./)).toBeTruthy()
    fireEvent.change(within(form).getByLabelText('Replace server URL (optional)'), { target: { value: 'https://127.0.0.1' } })
    fireEvent.change(within(form).getByLabelText('Replace access token (optional)'), { target: { value: 'tk_new' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save channel' }))
    await within(form).findByText(/never allowed/)
    expect((within(form).getByLabelText('Replace access token (optional)') as HTMLInputElement).value).toBe('tk_new')
    fireEvent.change(within(form).getByLabelText('Replace server URL (optional)'), { target: { value: 'https://ntfy.example' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save channel' }))
    await waitFor(() => expect(mocks.saveAlertChannel).toHaveBeenLastCalledWith(3, { kind: 'ntfy', name: 'Phone', enabled: true, server_url: 'https://ntfy.example', token: 'tk_new' }))
  })
  it('lets one channel be tested while another channel\'s test is still waiting', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel(), channel({ id: 4, kind: 'telegram', name: 'Team chat', host: 'api.telegram.org' })] })
    let finish: (value: { sent: boolean; error: string }) => void = () => {}
    mocks.testAlertChannel.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve })).mockResolvedValue({ sent: true, error: '' })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Send test to Phone' }))
    await screen.findByText('Sending test to "Phone"…')
    // A second press while it waits sends nothing more.
    fireEvent.click(screen.getByRole('button', { name: 'Send test to Phone' }))
    expect(mocks.testAlertChannel).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Send test to Team chat' }))
    await screen.findByText('Test sent to "Team chat". Check that it arrived.')
    expect(screen.getByText('Sending test to "Phone"…')).toBeTruthy()
    finish({ sent: false, error: 'The ntfy server answered HTTP 503.' })
    await screen.findByText('Test not sent to "Phone": The ntfy server answered HTTP 503.')
  })
  it('drops a test result once the channel is saved, even one that answers after the save', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel()] })
    mocks.saveAlertChannel.mockResolvedValue(channel())
    let finish: (value: { sent: boolean; error: string }) => void = () => {}
    mocks.testAlertChannel.mockResolvedValueOnce({ sent: true, error: '' }).mockImplementationOnce(() => new Promise((resolve) => { finish = resolve }))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Send test to Phone' }))
    await screen.findByText('Test sent to "Phone". Check that it arrived.')
    fireEvent.click(screen.getByRole('button', { name: 'Edit Phone' }))
    fireEvent.change(screen.getByLabelText('Replace topic (optional)'), { target: { value: 'other' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save channel' }))
    await screen.findByText(/Channel "Phone" saved/)
    expect(screen.queryByText('Test sent to "Phone". Check that it arrived.')).toBeNull()
    // A test started before the next save answers after it: its answer is about the old destination.
    fireEvent.click(screen.getByRole('button', { name: 'Send test to Phone' }))
    await screen.findByText('Sending test to "Phone"…')
    fireEvent.click(screen.getByRole('button', { name: 'Edit Phone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save channel' }))
    await waitFor(() => expect(mocks.saveAlertChannel).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByText('Sending test to "Phone"…')).toBeNull())
    await act(async () => finish({ sent: true, error: '' }))
    expect(screen.queryByText(/Test sent to "Phone"/)).toBeNull()
  })
  it('drops a test result once a refresh shows another session changed the destination, on the same host', async () => {
    mocks.alerts.mockResolvedValueOnce({ ...response(), channels: [channel()] })
      .mockResolvedValue({ ...response(), channels: [channel({ revision: 'r2' })] })
    mocks.testAlertChannel.mockResolvedValue({ sent: true, error: '' })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Send test to Phone' }))
    await screen.findByText('Test sent to "Phone". Check that it arrived.')
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await waitFor(() => expect(screen.queryByText('Test sent to "Phone". Check that it arrived.')).toBeNull())
  })
  it('closes the editor of a channel another session removed, and frees the other cards', async () => {
    const team = channel({ id: 4, kind: 'telegram', name: 'Team chat', host: 'api.telegram.org' })
    mocks.alerts.mockResolvedValueOnce({ ...response(), channels: [channel(), team] })
      .mockResolvedValue({ ...response(), channels: [team] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Edit Phone' }))
    expect((screen.getByRole('button', { name: 'Edit Team chat' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('"Phone" was removed in another session. Nothing was saved.')
    expect((screen.getByRole('button', { name: 'Edit Team chat' }) as HTMLButtonElement).disabled).toBe(false)
    expect(screen.getByRole('button', { name: 'Add a channel' })).toBeTruthy()
    expect(mocks.saveAlertChannel).not.toHaveBeenCalled()
  })
  it('takes a removed channel off the loaded incidents even when the next refresh fails', async () => {
    const incident = { id: 9, rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'wan_latency', category: 'internet', urgency: 'warning',
      state: 'firing', started_at: Date.now() / 1000 - 600, resolved_at: null, value: 120, delivery_error: '', delivery_state: 'sent', channels: [{ channel: 3, state: 'failed' }] } as const
    mocks.alerts.mockResolvedValueOnce({ ...response(), channels: [channel()], incidents: [incident] }).mockRejectedValue(new Error('refresh unavailable'))
    mocks.deleteAlertChannel.mockResolvedValue(channel())
    render(<Alerts devices={devices} session={session()} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(table).getByText('1 channel failed')).toBeTruthy()
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Remove Phone' }))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm removal' }))
    await screen.findByText('Channel "Phone" removed. Its queued notices were dropped.')
    await openTab('Incidents')
    const after = await screen.findByRole('table', { name: 'Open incidents' })
    expect(within(after).queryByText(/channel/)).toBeNull()
  })
  it('says before removal that waiting notices and incident delivery results go with the channel', async () => {
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel({ queued: 2 })] })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Remove Phone' }))
    expect(screen.getByRole('group', { name: 'Remove Phone? Its 2 waiting notices are dropped, and delivery results are removed from every incident.' })).toBeTruthy()
    expect(mocks.deleteAlertChannel).not.toHaveBeenCalled()
  })
  it('changes the private ntfy setting only after the owner confirms their password', async () => {
    mocks.reauthenticate.mockResolvedValue({ reauthenticated_until: 1 })
    const allowed = { allowed: true, changed_at: 1_700_000_000, changed_by: 'owner' }
    mocks.setPrivateNtfy.mockResolvedValue({ ...allowed, changed: true })
    // The refresh after the write fails, so only the acknowledged setting can show it allowed.
    mocks.alerts.mockResolvedValueOnce(response()).mockRejectedValue(new Error('refresh unavailable'))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    expect(await screen.findByText('Blocked (default)')).toBeTruthy()
    expect(screen.getByText(/The webhook and Telegram stay public-only/)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Allow private ntfy servers' }))
    expect(mocks.setPrivateNtfy).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: allow private ntfy servers' }))
    await screen.findByText('Private ntfy servers are allowed. The change was recorded in the audit log.')
    expect(mocks.reauthenticate).toHaveBeenCalledWith('secret')
    expect(mocks.reauthenticate.mock.invocationCallOrder[0]).toBeLessThan(mocks.setPrivateNtfy.mock.invocationCallOrder[0])
    expect(mocks.setPrivateNtfy).toHaveBeenCalledWith(true)
    expect(screen.getByText('Allowed')).toBeTruthy()
  })
  it('never turns an open confirmation into the opposite change when a refresh shows another session\'s', async () => {
    const allowed = { allowed: true, changed_at: 1_700_000_000, changed_by: 'owner' }
    mocks.alerts.mockResolvedValueOnce({ ...response(), private_ntfy: allowed })
      .mockResolvedValue({ ...response(), private_ntfy: { allowed: false, changed_at: 1_700_000_100, changed_by: 'admin' } })
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Block private ntfy servers' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
    await screen.findByText('Private ntfy servers were already blocked from another session. Nothing was changed.')
    expect(screen.queryByRole('button', { name: /^Confirm: / })).toBeNull()
    expect(screen.queryByLabelText('Your controller password')).toBeNull()
    expect(mocks.reauthenticate).not.toHaveBeenCalled()
    expect(mocks.setPrivateNtfy).not.toHaveBeenCalled()
  })
  it('says nothing was changed when the confirmed write finds the setting already changed', async () => {
    mocks.reauthenticate.mockResolvedValue({ reauthenticated_until: 1 })
    // Another session allowed it while the password was being confirmed: the write records nothing.
    mocks.setPrivateNtfy.mockResolvedValue({ allowed: true, changed_at: 1_700_000_000, changed_by: 'admin', changed: false })
    mocks.alerts.mockResolvedValueOnce(response()).mockRejectedValue(new Error('refresh unavailable'))
    render(<Alerts devices={devices} session={session()} />)
    await openTab('Delivery')
    fireEvent.click(await screen.findByRole('button', { name: 'Allow private ntfy servers' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: allow private ntfy servers' }))
    await screen.findByText('Private ntfy servers were already allowed from another session. Nothing was changed.')
    expect(screen.queryByText(/recorded in the audit log\.$/)).toBeNull()
    expect(screen.getByText('Allowed')).toBeTruthy()
  })
  it('names each channel outcome on an incident, and shows a viewer no channel controls', async () => {
    const incident = { rule_id: 1, rule_name: 'Slow WAN', device_id: 7, device_name: 'Gateway', condition: 'wan_latency', category: 'internet', urgency: 'warning', state: 'firing',
      started_at: Date.now() / 1000 - 600, resolved_at: null, value: 120, delivery_error: '' } as const
    mocks.alerts.mockResolvedValue({ ...response(), channels: [channel()],
      incidents: [{ ...incident, id: 9, delivery_state: 'sent', channels: [{ channel: 3, state: 'failed' }] },
        // A channel delivered while no webhook is set up: the cell never reads as if nothing was delivered.
        { ...incident, id: 8, rule_name: 'Slow LAN', delivery_state: 'not_configured', channels: [{ channel: 3, state: 'sent' }] }] })
    render(<Alerts devices={devices} session={session('viewer')} />)
    const table = await screen.findByRole('table', { name: 'Open incidents' })
    const row = (name: string) => within(table).getByText(name).closest('tr') as HTMLElement
    expect(within(row('Slow WAN')).getByText('1 channel failed')).toBeTruthy()
    expect(within(row('Slow WAN')).getByText('Webhook sent')).toBeTruthy()
    expect(within(row('Slow LAN')).getByText('1 channel sent')).toBeTruthy()
    expect(within(row('Slow LAN')).getByText('Webhook not configured')).toBeTruthy()
    expect(within(row('Slow LAN')).queryByText('Not configured')).toBeNull()
    fireEvent.click(within(table).getByText('Slow WAN'))
    const panel = await screen.findByRole('heading', { name: 'What to check' })
    expect(panel).toBeTruthy()
    expect(screen.getByText('Phone (ntfy)')).toBeTruthy()
    await openTab('Delivery')
    expect(screen.queryByRole('button', { name: 'Add a channel' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Send test to Phone' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Allow private ntfy servers' })).toBeNull()
  })
})
