import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { AlertResponse, AlertRule } from '../lib/alerts'
import { nextAlertsRequest } from '../lib/alerts'

const mocks = vi.hoisted(() => ({ alerts: vi.fn(), saveAlertRule: vi.fn() }))
vi.mock('../lib/api', () => ({ api: mocks }))
const { ClientOfflineAlert } = await import('./ClientOfflineAlert')

const response = (rules: AlertRule[] = []): AlertResponse => ({ rules, incidents: [], evaluated_at: null,
  delivery: { configured: false, enabled: false, host: '', last_attempt_at: null, last_success_at: null, last_error: '' },
  channels: [], private_ntfy: { allowed: false, changed_at: null, changed_by: '' }, push: { removed: [] } })
const camera = (over: Partial<AlertRule> = {}): AlertRule => ({ id: 4, name: 'Garage camera offline', condition: 'client_offline', category: 'client',
  urgency: 'warning', device_id: 0, mac: '00:11:32:aa:bb:01', threshold: 0, hold_seconds: 1800, cooldown_seconds: 3600, enabled: true,
  state: 'clear', since: null, value: null, observed_at: null, reason: 'Hall AP currently sees this client', ...over })

describe('ClientOfflineAlert', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.alerts.mockResolvedValue(response())
  })

  it('refuses a private address in any spelling with the reason and the way out, and asks the controller nothing', async () => {
    for (const mac of ['da:a1:19:00:00:01', 'DA-A1-19-00-00-01']) {
      const { unmount } = render(<ClientOfflineAlert mac={mac} name="Phone" owner />)
      expect(screen.getByText(/uses a private address/)).toBeTruthy()
      expect(screen.getByText(/open its new entry in Clients and add the alert there/)).toBeTruthy()
      expect(screen.queryByRole('button', { name: /Alert me/ })).toBeNull()
      unmount()
    }
    // Any other refusal points at the entry with the device's own MAC, not at private-address settings.
    for (const [mac, why] of [['00:00:00:00:00:00', /all zeros/], ['01:00:5e:00:00:01', /group address/]] as const) {
      const { unmount } = render(<ClientOfflineAlert mac={mac} name="" owner />)
      expect(screen.getByText(why)).toBeTruthy()
      expect(screen.getByText(/shows its own MAC address/)).toBeTruthy()
      expect(screen.queryByText(/private address/)).toBeNull()
      unmount()
    }
    expect(mocks.alerts).not.toHaveBeenCalled()
  })

  it('creates nothing until the owner opts in, then follows the stored MAC, says so and moves focus to the rule', async () => {
    mocks.saveAlertRule.mockResolvedValue(camera({ state: 'unknown', reason: 'No managed device has seen this client since the controller started' }))
    render(<ClientOfflineAlert mac="00-11-32-AA-BB-01" name="Garage camera" owner onOpenRule={() => {}} />)
    const optIn = await screen.findByRole('button', { name: 'Alert me when it goes offline' })
    expect(screen.getByText(/Warning rule for this client’s MAC/)).toBeTruthy()
    expect(mocks.saveAlertRule).not.toHaveBeenCalled()
    fireEvent.click(optIn)
    await screen.findByText('Awaiting evidence')
    expect(mocks.saveAlertRule).toHaveBeenCalledWith({ name: 'Garage camera offline', condition: 'client_offline', device_id: 0,
      mac: '00:11:32:aa:bb:01', threshold: 0, hold_seconds: 1800, cooldown_seconds: 3600, urgency: 'warning', enabled: true })
    expect(screen.getByRole('status').textContent).toBe('Offline alert created for Garage camera.')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Change or remove in Alerts' }))
  })

  it('finds the rule whatever the spelling of the panel’s MAC, and only the owner may add one', async () => {
    const onOpenRule = vi.fn()
    mocks.alerts.mockResolvedValue(response([camera({ mac: '00:11:32:aa:bb:99' }), camera()]))
    const { unmount } = render(<ClientOfflineAlert mac="00:11:32:AA:BB:01" name="Garage camera" owner={false} onOpenRule={onOpenRule} />)
    await screen.findByText('Hall AP currently sees this client')
    fireEvent.click(screen.getByRole('button', { name: 'Open the rule in Alerts' }))
    expect(onOpenRule).toHaveBeenCalledWith(4)
    unmount()

    mocks.alerts.mockResolvedValue(response())
    render(<ClientOfflineAlert mac="00:11:32:aa:bb:02" name="" owner={false} />)
    await screen.findByText('Only the controller owner can add one.')
    expect(screen.queryByRole('button', { name: /Alert me/ })).toBeNull()
  })

  it('follows the shell’s refresh that started later while the panel stays open, and never one that started earlier', async () => {
    const older = { result: response([camera({ state: 'clear' })]), order: nextAlertsRequest() }
    mocks.alerts.mockResolvedValue(response([camera({ state: 'firing', reason: 'No managed device sees this client now' })]))
    const view = render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner feed={older} />)
    await screen.findByText('Firing')
    view.rerender(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner
      feed={{ result: response([camera({ state: 'clear' })]), order: nextAlertsRequest() }} />)
    expect(screen.getByText('Clear')).toBeTruthy()
    expect(screen.getByText('Hall AP currently sees this client')).toBeTruthy()
  })

  it('keeps a saved rule when a read that started before the save answers after it', async () => {
    let answer!: (data: AlertResponse) => void
    mocks.alerts.mockReturnValueOnce(new Promise<AlertResponse>((resolve) => { answer = resolve }))
    const early = { result: response(), order: nextAlertsRequest() }
    mocks.saveAlertRule.mockResolvedValue(camera({ state: 'unknown', reason: 'Waiting for the next evaluation' }))
    const view = render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner feed={early} onOpenRule={() => {}} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Alert me when it goes offline' }))
    await screen.findByText('Awaiting evidence')
    // The panel's own read and the shell's refresh both started before the save: neither knows the rule.
    await act(async () => answer(response()))
    view.rerender(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner feed={{ ...early }} onOpenRule={() => {}} />)
    expect(screen.getByText('Awaiting evidence')).toBeTruthy()
    expect(screen.queryByText(/No alert follows this client/)).toBeNull()
  })

  it('dates the state by the controller’s evaluation, however often an answer arrives', async () => {
    const old = { ...response([camera()]), evaluated_at: Math.floor(Date.now() / 1000) - 3600 }
    mocks.alerts.mockResolvedValue(old)
    const view = render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner />)
    await screen.findByText('Clear')
    view.rerender(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner feed={{ result: old, order: nextAlertsRequest() }} />)
    expect(screen.getByText(/Rule evaluation is not recent/)).toBeTruthy()
    view.rerender(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner
      feed={{ result: { ...old, evaluated_at: null }, order: nextAlertsRequest() }} />)
    expect(screen.getByText('Awaiting first evaluation')).toBeTruthy()
  })

  it('says a disabled rule’s open incident needs the rule enabled to recover', async () => {
    mocks.alerts.mockResolvedValue(response([camera({ state: 'disabled', enabled: false, open_incident_id: 9 })]))
    render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner />)
    expect(await screen.findByText('Open. Re-enable the rule so the controller can check for recovery.')).toBeTruthy()
    expect(screen.queryByText(/until a device that can be read sees this client again/)).toBeNull()
  })

  it('keyed by MAC, puts a slow opt-in for one client in no other client’s panel', async () => {
    let finish!: (rule: AlertRule) => void
    mocks.saveAlertRule.mockReturnValue(new Promise<AlertRule>((resolve) => { finish = resolve }))
    const panel = (mac: string, name: string) => <ClientOfflineAlert key={mac} mac={mac} name={name} owner onOpenRule={() => {}} />
    const view = render(panel('00:11:32:aa:bb:01', 'Garage camera'))
    fireEvent.click(await screen.findByRole('button', { name: 'Alert me when it goes offline' }))
    view.rerender(panel('00:11:32:aa:bb:02', 'Office server'))
    await screen.findByRole('button', { name: 'Alert me when it goes offline' })
    await act(async () => finish(camera()))
    expect(screen.queryByRole('button', { name: 'Change or remove in Alerts' })).toBeNull()
    expect(screen.getByText(/No alert follows this client/)).toBeTruthy()
  })

  it('says why a read failed, retries it, and puts focus on the action the answer shows', async () => {
    mocks.alerts.mockRejectedValueOnce(new Error('controller unreachable'))
    render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner />)
    expect((await screen.findByRole('alert')).textContent).toContain('controller unreachable')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    const optIn = await screen.findByRole('button', { name: 'Alert me when it goes offline' })
    await waitFor(() => expect(document.activeElement).toBe(optIn))
  })

  it('puts focus back on Retry when the retry fails too, and on the viewer’s note when the answer offers no action', async () => {
    mocks.alerts.mockRejectedValueOnce(new Error('controller unreachable')).mockRejectedValueOnce(new Error('still unreachable'))
    render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner={false} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }))
    await screen.findByText(/still unreachable/)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Retry' })))
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    const note = await screen.findByText('Only the controller owner can add one.')
    await waitFor(() => expect(document.activeElement).toBe(note))
  })

  it('shows a failed read above an older empty reading, and does not present that reading as current', async () => {
    mocks.alerts.mockRejectedValueOnce(new Error('controller unreachable'))
    const older = { result: response(), order: nextAlertsRequest() }
    render(<ClientOfflineAlert mac="00:11:32:aa:bb:01" name="Garage camera" owner feed={older} />)
    expect((await screen.findByRole('alert')).textContent).toContain('controller unreachable')
    expect(screen.getByText(/At the last successful read, no alert followed this client/)).toBeTruthy()
    expect(screen.queryByText(/^No alert follows this client/)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText(/^No alert follows this client/)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
