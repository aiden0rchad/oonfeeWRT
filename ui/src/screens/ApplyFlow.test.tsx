import { useContext, useEffect } from 'react'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { notifyInvalidated, notifyStaged } from '../lib/stagedChanges'
import { PanelHostContext, useModalCounter } from '../components/PropertyPanel'
import type { ApplyFlowValue } from './ApplyFlow'

/**
 * The apply bar and the review sheet.
 *
 * What is pinned here is the thing the phase had to keep: Preview and Apply are
 * enabled under exactly the conditions they were, and every blocking problem and
 * every acknowledgement keeps its words, is drawn in place, and must be earned
 * again by each Preview. The fixtures are previews and operations only; nothing
 * here can reach a router.
 */

const api = { preview: vi.fn(), applySite: vi.fn(), applyOperation: vi.fn(), site: vi.fn() }
vi.mock('../lib/api', () => ({
  api,
  ApiError: class extends Error {
    status: number
    writeState?: 'none' | 'possible'
    constructor(status: number, message: string, body?: unknown) {
      super(message)
      this.status = status
      if (body && typeof body === 'object' && 'write_state' in body) {
        const state = (body as { write_state?: unknown }).write_state
        if (state === 'none' || state === 'possible') this.writeState = state
      }
    }
  },
  onUnauthorized: new Set<() => void>(),
}))

const { ApplyFlowProvider, ApplyHost, useApplyFlow, applyResultVisibleMs, barStatus, siteWriteLine, applyReason } = await import('./ApplyFlow')
const { ApiError } = await import('../lib/api')

const change = { config: 'wireless', section: 'wifinet0', action: 'update', options: ['ssid'] }
const device = (over: Record<string, unknown> = {}) => ({
  device_id: 1, name: 'Studio gateway', role: 'gateway', functions: ['gateway', 'switch'], changes: [change, change],
  blocked: false, touches_traversal: false, cautions: [] as string[], driver_defects: [] as unknown[], ...over,
})
const preview = (devices: unknown[], over: Record<string, unknown> = {}) => ({
  site_name: 'Studio', preview_token: 'pv-1', devices, site_errors: [], ...over,
})
const radioDeath = {
  wlan: 'Studio demo', defect_id: 'mwlwifi-80211w-unsupported', summary: '802.11w is not properly supported',
  detail: 'measured', confidence: 'measured', severity: 'radio-death',
}

function Probe({ canWrite = true, reason = '' }: { canWrite?: boolean; reason?: string }) {
  return (
    <ApplyFlowProvider canWrite={canWrite} readOnlyReason={reason}>
      <Controls />
      <ApplyHost />
    </ApplyFlowProvider>
  )
}
function Controls() {
  const flow = useApplyFlow()
  return <>
    <button type="button" onClick={flow.previewChanges}>test: preview</button>
    <button type="button" onClick={flow.stage}>test: stage</button>
    <button type="button" onClick={flow.openReview}>test: review</button>
  </>
}
const bar = () => screen.queryByRole('region', { name: 'Router changes' })
const sheet = () => screen.queryByRole('dialog', { name: 'Review changes' })
const apply = () => screen.getAllByText(/^Apply( \(\d+\)|ing…)?$/).map((n) => n.closest('button')).find(Boolean) as HTMLButtonElement

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
})
afterEach(() => vi.useRealTimers())

describe('the apply bar', () => {
  it('is absent until a desired-state edit is saved, then says nothing has been sent', async () => {
    render(<Probe />)
    expect(bar()).toBeNull()

    act(() => notifyStaged())
    const region = await screen.findByRole('region', { name: 'Router changes' })
    expect(within(region).getByText('Settings changed. Nothing has been sent to a device.')).toBeTruthy()
    // Apply is there, off, with the reason beside it.
    expect(within(region).getByText(/Preview first/)).toBeTruthy()
    expect((within(region).getByRole('button', { name: 'Apply' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(region).getByRole('button', { name: 'Preview changes' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('counts what a preview found, and is gone when the preview finds nothing', async () => {
    api.preview.mockResolvedValueOnce(preview([device(), device({ device_id: 2, name: 'Workspace access point', role: 'ap', functions: ['ap'] })]))
      .mockResolvedValueOnce(preview([device({ changes: [] })]))
    render(<Probe />)
    act(() => notifyStaged())

    fireEvent.click(await screen.findByRole('button', { name: 'Preview changes' }))
    await waitFor(() => expect(sheet()).toBeTruthy())
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('4 changes on 2 devices')).toBeTruthy()

    fireEvent.click(within(bar()!).getByRole('button', { name: 'Preview changes' }))
    expect(await screen.findByText(/every device already matches the site model/)).toBeTruthy()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(bar()).toBeNull()
  })

  it('drops the preview and every acknowledgement the moment desired state is edited again', async () => {
    api.preview.mockResolvedValue(preview([device({ touches_traversal: true })]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    fireEvent.click(await screen.findByLabelText(/I understand — apply the network changes/))
    expect(apply().disabled).toBe(false)

    act(() => notifyStaged())
    await waitFor(() => expect(apply().disabled).toBe(true))
    expect(screen.queryByText('Studio gateway')).toBeNull()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Preview changes' }))
    await waitFor(() => expect(api.preview).toHaveBeenCalledTimes(2))
    expect((await screen.findByLabelText(/I understand — apply the network changes/) as HTMLInputElement).checked).toBe(false)
    expect(apply().disabled).toBe(true)
  })

  it('sends Apply from the bar under the same conditions as from the sheet', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockResolvedValue({ devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }], aborted: false })
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByRole('button', { name: 'Preview changes' }))
    await screen.findByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))

    const barApply = within(bar()!).getByRole('button', { name: 'Apply (2)' }) as HTMLButtonElement
    expect(barApply.disabled).toBe(false)
    fireEvent.click(barApply)
    await waitFor(() => expect(api.applySite).toHaveBeenCalledWith({
      operation_id: expect.stringMatching(/^[0-9a-f-]{36}$/),
      preview_token: 'pv-1',
      acknowledge_traversal: false,
      acknowledge_driver_risk: false,
      acknowledge_cautions: false,
    }))
  })

  it('stays disabled in the bar while an acknowledgement is owed, and says where to give it', async () => {
    api.preview.mockResolvedValue(preview([device({ cautions: ['a layer-2 loop is possible'] })]))
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByRole('button', { name: 'Preview changes' }))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))

    expect((within(bar()!).getByRole('button', { name: 'Apply (2)' }) as HTMLButtonElement).disabled).toBe(true)
    expect(within(bar()!).getByText('Acknowledge the notices in Review first.')).toBeTruthy()
  })

  it('says a preview found problems that block Apply, and offers Review', async () => {
    api.preview.mockResolvedValue(preview([], { site_errors: ['Network "guest" uses VLAN 20 twice.'] }))
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByRole('button', { name: 'Preview changes' }))
    expect(await screen.findByText('Network "guest" uses VLAN 20 twice.')).toBeTruthy()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('Preview found problems that block Apply.')).toBeTruthy()
    expect((within(bar()!).getByRole('button', { name: 'Apply' }) as HTMLButtonElement).disabled).toBe(true)
  })
})

describe('while an apply runs, and after it', () => {
  it('requires Review for a silently refreshed plan, even when its token is unchanged', async () => {
    api.preview.mockResolvedValueOnce(preview([device()])).mockResolvedValueOnce(preview([device({ changes: [change] })]))
    api.applySite.mockResolvedValue({ aborted: true, aborted_after: 'Studio gateway', devices: [
      { device_id: 1, name: 'Studio gateway', outcome: 'reverted', reason: 'health check failed', changes: 2 },
    ] })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    fireEvent.click(apply())
    await screen.findByText(/Stopped after Studio gateway/)
    await waitFor(() => expect(api.preview).toHaveBeenCalledTimes(2))
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(apply().disabled).toBe(true)
    expect(within(bar()!).getByText('Open Review first: this plan has not been shown.')).toBeTruthy()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Review' }))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(apply().disabled).toBe(false)
  })

  it('continues with the devices a stopped run never started, leaving out the one that failed', async () => {
    const failed = device({ changes: [], error: 'could not reach this device' })
    const waiting = device({ device_id: 2, name: 'Workspace access point', changes: [change] })
    api.preview.mockResolvedValueOnce(preview([device({ changes: [change] }), waiting])).mockResolvedValue(preview([failed, waiting]))
    api.applySite.mockResolvedValue({ aborted: true, aborted_after: 'Studio gateway',
      devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'reverted', reason: 'health check failed', changes: 1 }],
      remaining: [{ device_id: 2, name: 'Workspace access point' }] })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: /^Apply/ }))
    const continueButton = await screen.findByRole('button', { name: 'Continue with Workspace access point' }) as HTMLButtonElement
    expect(continueButton.disabled).toBe(true)
    const reasonID = continueButton.getAttribute('aria-describedby')
    expect(reasonID).toBeTruthy()
    expect(document.getElementById(reasonID!)?.textContent).toMatch(/Agree to apply only/)
    expect(screen.getByText(/The remaining devices can continue/)).toBeTruthy()
    const consent = screen.getByLabelText(/I agree to write Workspace access point only; leave Studio gateway as they are/) as HTMLInputElement
    expect(consent.checked).toBe(false)
    fireEvent.click(continueButton)
    expect(api.applySite).toHaveBeenCalledTimes(1)
    fireEvent.click(consent)
    expect(continueButton.disabled).toBe(false)
    fireEvent.click(continueButton)
    await waitFor(() => expect(api.applySite).toHaveBeenCalledTimes(2))
    expect(api.applySite.mock.calls[0][0].device_ids).toBeUndefined()
    expect(api.applySite.mock.calls[1][0]).toMatchObject({ device_ids: [2], acknowledge_partial_fleet: true })
  })

  async function stoppedRun() {
    const waiting = device({ changes: [change] })
    const failed = device({ device_id: 2, name: 'Workspace access point', changes: [], error: 'unreachable' })
    api.preview.mockResolvedValueOnce(preview([waiting, device({ device_id: 2, name: 'Workspace access point' })]))
      .mockResolvedValue(preview([waiting, failed]))
    api.applySite.mockResolvedValueOnce({
      aborted: true, aborted_after: 'Workspace access point',
      devices: [{ device_id: 2, name: 'Workspace access point', outcome: 'reverted', changes: 1 }],
      remaining: [{ device_id: 1, name: 'Studio gateway' }],
    })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())
    await screen.findByRole('button', { name: 'Continue with Studio gateway' })
  }

  it.each(['stage', 'invalidate'])('drops Continue after %s, including after another Preview', async (edit) => {
    await stoppedRun()
    fireEvent.click(screen.getByLabelText(/I agree to write/))
    act(() => edit === 'stage' ? notifyStaged() : notifyInvalidated())
    expect(screen.queryByRole('button', { name: /^Continue with/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
    await waitFor(() => expect(api.preview).toHaveBeenCalledTimes(3))
    expect(screen.queryByRole('button', { name: /^Continue with/ })).toBeNull()
  })

  it('requires fresh partial consent after another Preview', async () => {
    await stoppedRun()
    fireEvent.click(screen.getByLabelText(/I agree to write/))
    fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
    const consent = await screen.findByLabelText(/I agree to write/) as HTMLInputElement
    expect(consent.checked).toBe(false)
    expect((screen.getByRole('button', { name: 'Continue with Studio gateway' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('keeps Continue after a no-write refusal and clears it after a later write', async () => {
    await stoppedRun()
    api.applySite.mockRejectedValueOnce(new ApiError(409, 'Preview is stale', { write_state: 'none' }))
    fireEvent.click(screen.getByLabelText(/I agree to write/))
    fireEvent.click(screen.getByRole('button', { name: 'Continue with Studio gateway' }))
    await screen.findByText('Preview is stale')
    expect(screen.queryByRole('button', { name: /^Continue with/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
    const next = await screen.findByRole('button', { name: 'Continue with Studio gateway' }) as HTMLButtonElement
    expect(next.disabled).toBe(true)
    expect((screen.getByLabelText(/I agree to write/) as HTMLInputElement).checked).toBe(false)
    api.applySite.mockResolvedValueOnce({
      aborted: false, devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 1 }],
    })
    api.preview.mockResolvedValue(preview([device({ changes: [] }), device({ device_id: 2, changes: [], error: 'unreachable' })]))
    fireEvent.click(screen.getByLabelText(/I agree to write/))
    fireEvent.click(next)
    await waitFor(() => expect(api.applySite).toHaveBeenCalledTimes(3))
    await waitFor(() => expect(screen.queryByRole('button', { name: /^Continue with/ })).toBeNull())
    expect(api.applySite.mock.calls[2][0]).toMatchObject({ device_ids: [1], acknowledge_partial_fleet: true })
  })

  it('offers Continue when the run stopped at a device that has nothing left to change', async () => {
    const matched = device({ changes: [] })
    const waiting = device({ device_id: 2, name: 'Workspace access point' })
    api.preview.mockResolvedValue(preview([matched, waiting]))
    api.applySite.mockResolvedValue({ aborted: true, aborted_after: 'Studio gateway',
      devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'error', reason: 'desired managed state is not loaded in runtime', changes: 0 }],
      remaining: [{ device_id: 2, name: 'Workspace access point' }] })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findAllByText('Workspace access point')
    fireEvent.click(apply())
    const next = await screen.findByRole('button', { name: 'Continue with Workspace access point' })
    fireEvent.click(screen.getByLabelText(/I agree to write Workspace access point only; leave Studio gateway as they are/))
    fireEvent.click(next)
    await waitFor(() => expect(api.applySite).toHaveBeenCalledTimes(2))
    expect(api.applySite.mock.calls[1][0]).toMatchObject({ device_ids: [2], acknowledge_partial_fleet: true })
  })

  it('uses a count when Continue includes more than one device', async () => {
    const waiting = [device(), device({ device_id: 3, name: 'Hall access point' })]
    const matched = device({ device_id: 4, name: 'Already applied access point', changes: [] })
    api.preview.mockResolvedValueOnce(preview([...waiting, matched, device({ device_id: 2, name: 'Workspace access point' })]))
      .mockResolvedValue(preview([...waiting, matched, device({ device_id: 2, name: 'Workspace access point', changes: [], error: 'unreachable' })]))
    api.applySite.mockResolvedValueOnce({ aborted: true, aborted_after: 'Workspace access point',
      devices: [{ device_id: 2, name: 'Workspace access point', outcome: 'error', reason: 'could not connect', changes: 0 }],
      // Nothing was written to the unreachable device, so the controller lists it as not started too.
      remaining: [{ device_id: 1, name: 'Studio gateway' }, { device_id: 2, name: 'Workspace access point' }, { device_id: 3, name: 'Hall access point' }] })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText('Hall access point')
    fireEvent.click(apply())
    expect(await screen.findByRole('button', { name: 'Continue with the other 2' })).toBeTruthy()
    expect(screen.queryByLabelText(/I agree to write.*Already applied access point/)).toBeNull()
    expect(screen.getByLabelText(/I agree to write Studio gateway, Hall access point only; leave Workspace access point as they are/)).toBeTruthy()
  })

  it('keeps successful results and per-device outcomes in an open Review beyond eight seconds', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    api.preview.mockResolvedValueOnce(preview([device()])).mockResolvedValueOnce(preview([device({ changes: [] })]))
    api.applySite.mockResolvedValue({ aborted: false, devices: [
      { device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 },
    ] })
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())
    await screen.findByText('2 changes applied to 1 device.')
    await waitFor(() => expect(api.preview).toHaveBeenCalledTimes(2))
    await act(async () => { vi.advanceTimersByTime(applyResultVisibleMs + 100) })
    expect(within(sheet()!).getByText('2 changes applied to 1 device.')).toBeTruthy()
    expect(within(sheet()!).getByRole('list', { name: 'Result per device' }).textContent).toMatch(/Studio gateway.*applied/)
  })

  it('reports a normal in-flight Apply as applying instead of waiting to start', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockReturnValue(new Promise(() => {}))
    render(<Probe />)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    fireEvent.click(apply())
    expect(await within(bar()!).findByText('Applying. Rollback armed.')).toBeTruthy()
    expect(within(bar()!).queryByText(/Waiting for the controller to start/)).toBeNull()
  })

  it('becomes a progress line that cannot be dismissed, naming the device and the armed rollback', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-1')
    api.applyOperation.mockResolvedValue({
      operation_id: 'op-1', state: 'running', created_at: 1, started_at: 2,
      devices: [
        { ordinal: 0, device_id: 2, device_mac: 'm2', device_name: 'Workspace access point', state: 'completed', write_state: 'possible', changes: 1 },
        { ordinal: 1, device_id: 1, device_mac: 'm1', device_name: 'Studio gateway', state: 'applying', write_state: 'possible', changes: 1 },
      ],
    })
    render(<Probe />)

    expect(await screen.findByText('Applying to Studio gateway (2 of 2). Rollback armed.')).toBeTruthy()
    expect(within(bar()!).queryByRole('button', { name: 'Dismiss' })).toBeNull()
    expect(within(bar()!).queryByRole('button', { name: 'Apply' })).toBeNull()
  })

  it('does not offer a reload to a viewer, who cannot have started an apply and may not read one', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-1')
    render(<Probe canWrite={false} reason="read-only" />)
    await act(async () => {})
    expect(api.applyOperation).not.toHaveBeenCalled()
    expect(bar()).toBeNull()
  })

  it('lets a fully successful result leave after eight seconds', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    api.preview.mockResolvedValueOnce(preview([device()])).mockResolvedValueOnce(preview([device({ changes: [] })]))
    api.applySite.mockResolvedValue({ devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }], aborted: false })
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())
    expect(await screen.findByText('2 changes applied to 1 device.')).toBeTruthy()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('2 changes applied to 1 device.')).toBeTruthy()

    await act(async () => { vi.advanceTimersByTime(applyResultVisibleMs + 100) })
    expect(bar()).toBeNull()
  })

  it('keeps anything that is not a clean success until it is dismissed, and says where it stopped', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    api.preview.mockResolvedValueOnce(preview([device()])).mockResolvedValueOnce(preview([device()]))
    api.applySite.mockResolvedValue({
      aborted: true, aborted_after: 'Studio gateway',
      devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'reverted', reason: 'health check failed; the device restored itself', changes: 2 }],
    })
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())
    expect(await screen.findAllByText(/Stopped after Studio gateway: health check failed/)).toBeTruthy()
    // Per-device results are in the sheet, with the router's own outcome.
    expect(within(within(sheet()!).getByRole('list', { name: 'Result per device' })).getByText(/reverted/)).toBeTruthy()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))

    await act(async () => { vi.advanceTimersByTime(applyResultVisibleMs * 3) })
    expect(within(bar()!).getByText(/Stopped after Studio gateway/)).toBeTruthy()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).queryByText(/Stopped after Studio gateway/)).toBeNull()
  })

  it('never retries a write by itself after a lost response, and says not to', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockRejectedValue(new TypeError('Failed to fetch'))
    api.applyOperation.mockImplementation(() => new Promise(() => {}))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())

    expect(await screen.findByText(/The Apply response was lost or incomplete\. Recovering operation .*; do not retry it\./)).toBeTruthy()
    await waitFor(() => expect(api.applyOperation).toHaveBeenCalledTimes(1))
    expect(api.applySite).toHaveBeenCalledTimes(1)
    expect(apply().disabled).toBe(true)
  })

  it('treats a definite refusal as a refusal, with no recovery to wait for', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockRejectedValue(new ApiError(409, 'the preview is stale; nothing was written', { write_state: 'none' }))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('Studio gateway')
    fireEvent.click(apply())
    expect(await screen.findByText(/the preview is stale; nothing was written/)).toBeTruthy()
    expect(api.applyOperation).not.toHaveBeenCalled()
  })
})

describe('the review sheet', () => {
  it('is a modal dialog, closes on Escape, and gives focus back to what opened it', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    render(<Probe />)
    const opener = await screen.findByText('test: preview')
    opener.focus()
    fireEvent.click(opener)
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    expect(dialog.getAttribute('aria-modal')).toBe('true')
    await waitFor(() => expect(document.activeElement).toBe(within(dialog).getByRole('heading', { name: 'Review changes' })))

    fireEvent.keyDown(window, { key: 'Escape' })
    await waitFor(() => expect(sheet()).toBeNull())
    await waitFor(() => expect(document.activeElement).toBe(opener))
  })

  it('traps Tab inside itself', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    await screen.findByText('Studio gateway')
    const buttons = within(dialog).getAllByRole('button')
    const last = buttons[buttons.length - 1]
    last.focus()
    fireEvent.keyDown(window, { key: 'Tab' })
    expect(dialog.contains(document.activeElement)).toBe(true)
    within(dialog).getByRole('button', { name: 'Close' }).focus()
    fireEvent.keyDown(window, { key: 'Tab', shiftKey: true })
    expect(dialog.contains(document.activeElement)).toBe(true)
  })

  it('lists devices with nothing to change in one line, and still shows every device with something to say', async () => {
    api.preview.mockResolvedValue(preview([
      device(),
      device({ device_id: 2, name: 'Lounge access point', role: 'ap', functions: ['ap'], changes: [] }),
      device({ device_id: 3, name: 'Lab switch', role: 'switch', functions: ['switch'], changes: [], blocked: true, conflicts: ['network.lab is owned by a person'] }),
    ]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText(/No changes: Lounge access point/)
    // The blocked device has no change but is not "unchanged": its problem is shown.
    expect(screen.getByText(/Nothing will be applied to this device: something a person owns is in the way\./)).toBeTruthy()
    expect(screen.getByText('network.lab is owned by a person')).toBeTruthy()
    expect(screen.queryByText(/No changes: .*Lab switch/)).toBeNull()
    expect(apply().disabled).toBe(true)
  })

  it('lists a paused device as not checked, never as matching the site model or among those checked', async () => {
    api.preview.mockResolvedValue(preview([
      device({ changes: [] }),
      device({ device_id: 2, name: 'Lab access point', role: 'ap', functions: ['ap'], changes: [], paused: true }),
    ]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    const review = await waitFor(() => sheet()!)
    expect(within(review).getByText(/^1 device checked/)).toBeTruthy()
    expect(within(review).getByText(/every device checked already matches the site model/)).toBeTruthy()
    expect(within(review).getByText(/Not checked, polling paused: Lab access point\./)).toBeTruthy()
    expect(within(review).queryByText(/No changes: .*Lab access point/)).toBeNull()
  })

  it('shows the configuration problems the site model reports, in full, above Apply', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    function Problems() {
      const flow = useApplyFlow()
      return <button type="button" onClick={() => flow.setSiteProblems(['A managed network needs a firewall zone.', 'An AP group has no devices.'])}>test: problems</button>
    }
    render(<ApplyFlowProvider><Problems /><Controls /><ApplyHost /></ApplyFlowProvider>)
    fireEvent.click(screen.getByText('test: problems'))
    fireEvent.click(await screen.findByText('test: preview'))
    const notice = await screen.findByRole('group', { name: 'Warning: Configuration readiness' })
    expect(within(notice).getByText('2 configuration problems block Apply.')).toBeTruthy()
    expect(within(notice).getByText('A managed network needs a firewall zone.')).toBeTruthy()
    expect(notice.querySelector('details')).toBeNull()
  })

  // The table the phase was asked for, as a test: every acknowledgement, blocking condition and warning of the
  // apply flow, each with its exact words, each drawn in place (no disclosure, no popover), each above Apply,
  // and Apply held until every acknowledgement owed has been given.
  it('shows every acknowledgement, blocking condition and warning with its exact words, in place, above Apply', async () => {
    api.preview.mockResolvedValue(preview([
      device({
        touches_traversal: true,
        cautions: ['a wireless uplink may form a layer-2 loop'],
        drift: ['wireless.s.mode differs from desired state'],
      }),
      device({
        device_id: 2, name: 'Workspace access point', role: 'ap', functions: ['ap'],
        driver_defects: [radioDeath, { ...radioDeath, wlan: 'Studio demo', defect_id: 'pmf', severity: 'silently-ignored', summary: 'PMF is discarded' }],
      }),
    ]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    await screen.findByLabelText(/I understand — apply the network changes/)

    // B5 Management path
    const path = within(dialog).getByRole('group', { name: 'Warning: Management path' })
    expect(path.textContent).toContain('Studio gateway may become temporarily unreachable while this change edits the network or firewall path the controller uses to reach it. An armed rollback restores it to its prior configuration if it does not return.')
    expect(path.textContent).toContain('It is applied with a rollback armed, so a device that comes back unreachable restores itself within 90 seconds. You should still know before, not after.')
    // B6 per-device traversal line
    expect(within(dialog).getByText("Edits this device's network or firewall configuration.")).toBeTruthy()
    // B7 cautions (the banner and its acknowledgement)
    expect(within(dialog).getByText('This plan has behavior that the controller cannot make safe by itself. Review it before writing to the fleet.')).toBeTruthy()
    expect(within(dialog).getByLabelText('I reviewed these cautions and want to apply')).toBeTruthy()
    // B8 per-device cautions
    expect(within(dialog).getByText(/These will be applied, and are worth a look first:/)).toBeTruthy()
    // B9 driver risk
    const risk = within(dialog).getByRole('group', { name: 'Critical: Driver risk' })
    expect(risk.textContent).toContain('The rollback does not cover this. This change asks Workspace access point to do something its wireless driver is known to get wrong badly enough to take the radio down until someone physically power-cycles the device.')
    expect(risk.textContent).toContain('A radio that stops answering cannot be reached to confirm or revert. Details and a mitigation are under each device below.')
    expect(within(dialog).getByLabelText('I understand this can take the radio down until someone power-cycles it')).toBeTruthy()
    // B10 per-device driver defects: the three consequence sentences
    expect(within(dialog).getByText("Studio demo: 802.11w is not properly supported — Critical: This plan can take Workspace access point's radio down until someone physically power-cycles the device. Rollback cannot cover a radio that stops answering.")).toBeTruthy()
    expect(within(dialog).getByText('Studio demo: PMF is discarded — Silently ignored: Apply will write this setting, but the driver is known not to honour it.')).toBeTruthy()
    // B11 drift
    expect(within(dialog).getByText(/Someone edited config we own on this device\. Applying will put it back to the site model\./)).toBeTruthy()
    // B14 Apply behavior
    const behavior = within(dialog).getByRole('group', { name: 'Information: Apply behavior' })
    expect(behavior.textContent).toContain('Nothing above has touched a device. Preview reads each one and reports what would change.')
    expect(behavior.textContent).toContain('Apply is the only step that writes, and it stops at the first device that fails to limit a partial rollout. Devices that already applied stay changed; the result names exactly where it stopped. Every change is applied with a rollback armed — a device that comes back unhealthy reverts itself.')

    // Nothing is behind a disclosure or a popover.
    expect(dialog.querySelector('details')).toBeNull()
    expect(dialog.querySelector('.details-popover-panel')).toBeNull()
    expect(dialog.querySelector('[popover]')).toBeNull()

    // Every acknowledgement sits above the Apply button in the document.
    const applyButton = apply()
    for (const label of [
      'I understand — apply the network changes',
      'I reviewed these cautions and want to apply',
      'I understand this can take the radio down until someone power-cycles it',
    ]) {
      const box = within(dialog).getByLabelText(label)
      expect(box.compareDocumentPosition(applyButton) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    }

    // Apply is held until all three are given, one at a time.
    expect(applyButton.disabled).toBe(true)
    expect(within(dialog).getByText('Acknowledge the notices above first.')).toBeTruthy()
    fireEvent.click(within(dialog).getByLabelText(/I understand — apply the network changes/))
    expect(applyButton.disabled).toBe(true)
    fireEvent.click(within(dialog).getByLabelText('I reviewed these cautions and want to apply'))
    expect(applyButton.disabled).toBe(true)
    fireEvent.click(within(dialog).getByLabelText('I understand this can take the radio down until someone power-cycles it'))
    expect(applyButton.disabled).toBe(false)
  })

  it('does not ask for the driver-risk acknowledgement for a hardware property no configuration chose', async () => {
    api.preview.mockResolvedValue(preview([device({ driver_defects: [{ ...radioDeath, wlan: undefined }] })]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('Studio gateway')
    expect(screen.queryByRole('group', { name: 'Critical: Driver risk' })).toBeNull()
    expect(apply().disabled).toBe(false)
  })

  it('blocks Apply for a planning error, a blocked device and a site error alike', async () => {
    for (const blocker of [
      preview([device({ error: 'could not reach this device' })]),
      preview([device({ blocked: true, conflicts: ['x is owned by a person'] })]),
      preview([], { site_errors: ['the configuration itself is not valid'] }),
    ]) {
      api.preview.mockResolvedValueOnce(blocker)
    }
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findByText('could not reach this device')
    expect(apply().disabled).toBe(true)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Preview changes' }))
    await screen.findByText('x is owned by a person')
    expect(apply().disabled).toBe(true)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Preview changes' }))
    await screen.findByText('No device was checked, because the configuration itself is not valid:')
    expect(apply().disabled).toBe(true)
  })
})

describe('a viewer and the demo', () => {
  it('see Preview and Apply disabled with the reason beside them, and cannot start a preview', async () => {
    const reason = 'Your account is read-only here. Changing and applying site settings needs an Admin or Owner.'
    render(<Probe canWrite={false} reason={reason} />)
    act(() => notifyStaged())
    const region = await screen.findByRole('region', { name: 'Router changes' })
    expect((within(region).getByRole('button', { name: 'Preview changes' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(region).getByRole('button', { name: 'Apply' }) as HTMLButtonElement).disabled).toBe(true)
    expect(within(region).getByText(reason)).toBeTruthy()

    fireEvent.click(within(region).getByRole('button', { name: 'Review' }))
    expect(await screen.findByText(reason, { selector: '.review-sheet-readonly' })).toBeTruthy()
    expect(api.preview).not.toHaveBeenCalled()
    expect(apply().disabled).toBe(true)
  })
})

describe('round 2: review fixes', () => {
  it('1: a recovery that stops with an error shows that error in the bar, not the old receipt as progress', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-9')
    api.applyOperation.mockResolvedValueOnce({ operation_id: 'op-9', state: 'running', created_at: 1, devices: [] })
      .mockRejectedValueOnce(new Error('controller unreachable'))
    render(<Probe />)
    expect(await screen.findByText('Applying. Rollback armed.')).toBeTruthy()
    const text = await screen.findByText(/Could not recover Apply operation op-9: controller unreachable\. Keep this operation ID and use Check status before retrying\./, {}, { timeout: 4000 })
    expect(screen.queryByText('Applying. Rollback armed.')).toBeNull()
    expect(text.closest('[role="alert"]')).toBeTruthy()
    expect(within(bar()!).getByRole('button', { name: 'Check status' })).toBeTruthy()
  })

  async function unknownOutcome() {
    localStorage.setItem('oonfee_last_apply_operation', 'op-u')
    api.applyOperation.mockResolvedValue({ operation_id: 'op-u', state: 'unknown', created_at: 1, write_state: 'possible', error: 'controller restarted', devices: [] })
    render(<Probe />)
    await screen.findByText(/The outcome of operation op-u is unknown/)
  }

  it('2: Dismiss hides the unknown outcome from the bar only; the sheet keeps it, and later errors still show', async () => {
    await unknownOutcome()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).queryByText(/The outcome of operation op-u is unknown/)).toBeNull()
    fireEvent.click(screen.getByText('test: review'))
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    expect(within(dialog).getByText(/The outcome of operation op-u is unknown; inspect the devices/)).toBeTruthy()
    // It does not claim to be checking the durable status.
    expect(within(dialog).queryByText(/Checking the durable status/)).toBeNull()
    expect(within(dialog).queryByText('checking status…')).toBeNull()
    // A later, unrelated error is not swallowed by the earlier dismissal, and a new Preview clears the dismissal.
    api.preview.mockRejectedValueOnce(new Error('503 preview unavailable'))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Preview changes' }))
    expect(await within(dialog).findByText('503 preview unavailable')).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('503 preview unavailable')).toBeTruthy()
  })

  it('3 (round 3): an unknown outcome is an alert the first time it is found, and a status on every later load', async () => {
    await unknownOutcome()
    expect(screen.getByText(/The outcome of operation op-u is unknown/).closest('[role="alert"]')).toBeTruthy()
    cleanup()
    // A reload: the same outcome, already announced.
    render(<Probe />)
    const again = await screen.findByText(/The outcome of operation op-u is unknown/)
    expect(again.closest('[role="alert"]')).toBeNull()
    // A new error is still an alert.
    api.preview.mockRejectedValueOnce(new Error('503 preview unavailable'))
    fireEvent.click(screen.getByText('test: preview'))
    const fresh = await screen.findByText('503 preview unavailable')
    expect(fresh.closest('[role="alert"]')).toBeTruthy()
  })

  it('1 (round 3): never says nothing has been sent while the last outcome is unsettled, dismissed or not', async () => {
    await unknownOutcome()
    act(() => notifyStaged())
    expect(screen.queryByText('Settings changed. Nothing has been sent to a device.')).toBeNull()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText('The outcome of the last Apply is not settled. Open Review before changing anything.')).toBeTruthy()
    expect(screen.queryByText('Settings changed. Nothing has been sent to a device.')).toBeNull()
    expect(within(bar()!).getByRole('button', { name: 'Check status' })).toBeTruthy()
  })

  it('1 (round 3): a failed recovery is unsettled too', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-r')
    api.applyOperation.mockRejectedValue(new Error('controller unreachable'))
    render(<Probe />)
    await screen.findByText(/Could not recover Apply operation op-r/)
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(/not settled/)).toBeTruthy()
  })

  it('2 (round 3): Dismiss always works, including an aborted result followed by a failed refresh', async () => {
    api.preview.mockResolvedValueOnce(preview([device()])).mockRejectedValueOnce(new Error('refresh offline'))
    api.applySite.mockResolvedValue({
      aborted: true, aborted_after: 'Studio gateway',
      devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'reverted', reason: 'health check failed', changes: 2 }],
    })
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
    await screen.findByText(/Refresh failed: refresh offline/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    // The whole presentation goes at once; nothing is left to dismiss a second time.
    expect(bar()).toBeNull()
    // The sheet keeps the diagnostics.
    fireEvent.click(screen.getByText('test: review'))
    expect(await within(await screen.findByRole('dialog', { name: 'Review changes' })).findByText(/Refresh failed: refresh offline/)).toBeTruthy()
  })

  it('3: a change to the fleet drops the held preview and acknowledgements without staging anything', async () => {
    api.preview.mockResolvedValue(preview([device({ touches_traversal: true })]))
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: preview'))
    fireEvent.click(await screen.findByLabelText(/I understand — apply the network changes/))
    expect(apply().disabled).toBe(false)
    act(() => notifyInvalidated())
    await waitFor(() => expect(apply().disabled).toBe(true))
    expect(screen.queryByText('Studio gateway')).toBeNull()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(bar()).toBeNull()
  })

  it('4: the sheet reads the configuration problems itself, with Settings never opened', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.site.mockResolvedValue({ problems: ['A managed network needs a firewall zone.'] })
    render(<Probe />)
    fireEvent.click(await screen.findByText('test: review'))
    const notice = await screen.findByRole('group', { name: 'Warning: Configuration readiness' })
    expect(within(notice).getByText('1 configuration problem block Apply.')).toBeTruthy()
    expect(within(notice).getByText('A managed network needs a firewall zone.')).toBeTruthy()
  })

  it('5: closing the sheet does not free the page from another dialog that is still open', async () => {
    // The other dialog reports that it opened, as a modal property panel does.
    function Panel() {
      const host = useContext(PanelHostContext)
      useEffect(() => { host.setModal(true); return () => host.setModal(false) }, [host])
      return <div role="dialog" aria-label="client policy" />
    }
    function Both() {
      const [modal, report] = useModalCounter()
      return (
        <PanelHostContext.Provider value={{ slot: null, setModal: report }}>
          <main data-testid="content" inert={modal || undefined}>content</main>
          <Panel />
          <ApplyFlowProvider><Controls /><ApplyHost /></ApplyFlowProvider>
        </PanelHostContext.Provider>
      )
    }
    api.preview.mockResolvedValue(preview([device()]))
    render(<Both />)
    expect(screen.getByTestId('content').hasAttribute('inert')).toBe(true)
    fireEvent.click(screen.getByText('test: review'))
    await screen.findByRole('dialog', { name: 'Review changes' })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(sheet()).toBeNull())
    expect(screen.getByTestId('content').hasAttribute('inert')).toBe(true)
  })

  it('6: the live region is in the page before the first message, and the top bar is inert while the sheet is open', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    render(<><header className="app-topbar" /><Probe /></>)
    const live = document.querySelector('.apply-bar .apply-bar-text')!
    expect(live.getAttribute('role')).toBe('status')
    act(() => notifyStaged())
    await screen.findByText('Settings changed. Nothing has been sent to a device.')
    expect(document.querySelector('.apply-bar .apply-bar-text')).toBe(live)
    fireEvent.click(screen.getByText('test: review'))
    await screen.findByRole('dialog', { name: 'Review changes' })
    expect(document.querySelector('.app-topbar')!.hasAttribute('inert')).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(document.querySelector('.app-topbar')!.hasAttribute('inert')).toBe(false))
  })
})

describe('round 4: one derived write state', () => {
  const STAGED = 'Settings changed. Nothing has been sent to a device.'
  const UNSETTLED = 'The outcome of the last Apply is not settled. Open Review before changing anything.'

  async function previewAndApply() {
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
  }

  it('1: after a successful Apply and a failed refresh, nothing says "nothing has been sent"', async () => {
    api.preview.mockResolvedValueOnce(preview([device()])).mockRejectedValueOnce(new Error('refresh offline'))
    api.applySite.mockResolvedValue({ devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }], aborted: false })
    render(<Probe />)
    act(() => notifyStaged())
    await previewAndApply()
    await screen.findByText(/Refresh failed: refresh offline/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(screen.queryByText(STAGED)).toBeNull()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByText(STAGED)).toBeNull()
  })

  it('1: after an aborted Apply, and after a partial one with a failed refresh and a Dismiss, it says what happened, never "nothing has been sent"', async () => {
    api.preview.mockResolvedValueOnce(preview([device(), device({ device_id: 2, name: 'Workspace access point' })]))
      .mockRejectedValueOnce(new Error('refresh offline'))
    api.applySite.mockResolvedValue({
      aborted: true, aborted_after: 'Workspace access point',
      devices: [
        { device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 },
        { device_id: 2, name: 'Workspace access point', outcome: 'reverted', reason: 'health check failed', changes: 2 },
      ],
    })
    render(<Probe />)
    act(() => notifyStaged())
    await previewAndApply()
    await screen.findByText(/Refresh failed: refresh offline/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(screen.queryByText(STAGED)).toBeNull()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByText(STAGED)).toBeNull()
    expect(bar()).toBeNull()
  })

  it('1: a server refusal with write_state none keeps the edits staged', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockRejectedValue(new ApiError(409, 'the preview is stale; nothing was written', { write_state: 'none' }))
    render(<Probe />)
    act(() => notifyStaged())
    await previewAndApply()
    await screen.findByText(/the preview is stale/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(STAGED)).toBeTruthy()
  })

  it('2: a later successful Preview does not bring back stale progress after a recovery stopped', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-s')
    api.applyOperation.mockResolvedValueOnce({ operation_id: 'op-s', state: 'running', created_at: 1, devices: [] })
      .mockRejectedValueOnce(new Error('controller unreachable'))
    api.preview.mockResolvedValue(preview([device()]))
    render(<Probe />)
    await screen.findByText(/Could not recover Apply operation op-s/, {}, { timeout: 4000 })
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(screen.queryByText('Applying. Rollback armed.')).toBeNull()
    expect(within(bar()!).getByText(UNSETTLED)).toBeTruthy()
    expect(within(bar()!).getByRole('button', { name: 'Check status' })).toBeTruthy()
  })

  it('3 and 4: a successful Preview after an unknown outcome does not bring back "nothing has been sent", and the unsettled bar has no "Preview first" reason', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-u2')
    api.applyOperation.mockResolvedValue({ operation_id: 'op-u2', state: 'unknown', created_at: 1, write_state: 'possible', error: 'controller restarted', devices: [] })
    api.preview.mockResolvedValue(preview([device({ changes: [] })]))
    render(<Probe />)
    await screen.findByText(/The outcome of operation op-u2 is unknown/)
    act(() => notifyStaged())
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(UNSETTLED)).toBeTruthy()
    expect(within(bar()!).queryByText(/Preview first/)).toBeNull()
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findByText(/every device already matches the site model/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(screen.queryByText(STAGED)).toBeNull()
    expect(within(bar()!).getByText(UNSETTLED)).toBeTruthy()
    expect(within(bar()!).getByRole('button', { name: 'Check status' })).toBeTruthy()
    expect(within(bar()!).queryByText(/Preview first/)).toBeNull()
  })

  it('1: Settings > Site shows neutral in-progress copy, not "nothing has been sent", while an Apply request runs', async () => {
    api.preview.mockResolvedValue(preview([device()]))
    api.applySite.mockImplementation(() => new Promise(() => {}))
    function Site() {
      const flow = useApplyFlow()
      return <p data-testid="site-line">{flow.writeState.kind === 'none' || flow.writeState.kind === 'result' ? '' : flow.writeState.text}</p>
    }
    render(<ApplyFlowProvider><Site /><Controls /><ApplyHost /></ApplyFlowProvider>)
    act(() => notifyStaged())
    expect(screen.getByTestId('site-line').textContent).toBe(STAGED)
    fireEvent.click(screen.getByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
    await waitFor(() => expect(screen.getByTestId('site-line').textContent).toBe('An Apply is running.'))
  })
})

describe('round 5: edit generations and the post-Apply refresh', () => {
  const STAGED = 'Settings changed. Nothing has been sent to a device.'
  const AFTER = 'Settings changed since the last Apply. Not sent yet.'
  const okApply = { devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }], aborted: false }

  it('1: a recovery that finds a failed Apply with a possible write and no result is never "nothing has been sent"', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-f')
    api.applyOperation.mockResolvedValue({ operation_id: 'op-f', state: 'failed', created_at: 1, write_state: 'possible', error: 'apply stopped', devices: [] })
    render(<Probe />)
    await screen.findByText('apply stopped')
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Review' }))
    expect(await within(await screen.findByRole('dialog', { name: 'Review changes' })).findByText(/Previous Apply operation op-f failed after a router write may have started/)).toBeTruthy()
    expect(screen.queryByText(STAGED)).toBeNull()
  })

  it('2: an edit saved during a running Apply stays staged when that Apply succeeds and its refresh fails', async () => {
    let finish!: (value: unknown) => void
    api.preview.mockResolvedValueOnce(preview([device()])).mockRejectedValueOnce(new Error('refresh offline'))
    api.applySite.mockImplementation(() => new Promise((resolve) => { finish = resolve }))
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
    act(() => notifyStaged()) // saved while the request is running
    await act(async () => finish(okApply))
    await screen.findByText(/Refresh failed: refresh offline/)
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(AFTER)).toBeTruthy()
    expect(screen.queryByText(STAGED)).toBeNull()
  })

  it('2: recovery stopped, an edit, then Check status finding a completed Apply does not clear the newer edit', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    localStorage.setItem('oonfee_last_apply_operation', 'op-c')
    api.applyOperation.mockRejectedValueOnce(new Error('controller unreachable')).mockResolvedValue({
      operation_id: 'op-c', state: 'completed', created_at: 1, write_state: 'possible', devices: [],
      result: { aborted: false, devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }] },
    })
    render(<Probe />)
    await screen.findByText(/Could not recover Apply operation op-c/)
    act(() => notifyStaged())
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Check status' }))
    await screen.findByText(/Previous result: 2 changes applied to 1 device/)
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(AFTER)).toBeTruthy()
    // And not after the success timeout either.
    await act(async () => { vi.advanceTimersByTime(applyResultVisibleMs + 100) })
    expect(within(bar()!).getByText(AFTER)).toBeTruthy()
  })

  it('3: the refresh after an Apply is not "applying": a pending or hung refresh still shows the result', async () => {
    api.preview.mockResolvedValueOnce(preview([device()])).mockImplementationOnce(() => new Promise(() => {}))
    api.applySite.mockResolvedValue(okApply)
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
    await screen.findAllByText('2 changes applied to 1 device.')
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('2 changes applied to 1 device.')).toBeTruthy()
    expect(screen.queryByText(/Applying|Apply sent|An Apply is running/)).toBeNull()
    expect(screen.queryByText(STAGED)).toBeNull()
  })

  it('round 6, 1 and 2: with an edit saved during an Apply, a held refresh and a Dismiss, the bar says refreshing and "not sent yet", and the button does not say Applying', async () => {
    let finish!: (value: unknown) => void
    api.preview.mockResolvedValueOnce(preview([device()])).mockImplementationOnce(() => new Promise(() => {}))
    api.applySite.mockImplementation(() => new Promise((resolve) => { finish = resolve }))
    render(<Probe />)
    act(() => notifyStaged())
    fireEvent.click(await screen.findByText('test: preview'))
    await screen.findAllByText('Studio gateway')
    fireEvent.click(apply())
    act(() => notifyStaged())
    await act(async () => finish(okApply))
    await screen.findAllByText('2 changes applied to 1 device.')
    expect(within(sheet()!).queryByText('Applying…')).toBeNull()
    expect(within(sheet()!).getByText('Refreshing the preview…')).toBeTruthy()
    fireEvent.click(within(sheet()!).getByRole('button', { name: 'Close' }))
    expect(within(bar()!).getByText('Refreshing the preview…')).toBeTruthy()
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Dismiss' }))
    expect(within(bar()!).getByText(AFTER)).toBeTruthy()
    expect(bar()!.textContent).not.toMatch(/An Apply is in progress|Applying…|Nothing has been sent/)
    expect(within(bar()!).getByText('Refreshing the preview…')).toBeTruthy()
  })

  it('round 6, 3: Site says it is checking, not that an Apply is running, while a settled receipt is polled', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-k')
    api.applyOperation.mockResolvedValueOnce({ operation_id: 'op-k', state: 'unknown', created_at: 1, write_state: 'possible', devices: [] })
      .mockImplementation(() => new Promise(() => {}))
    function Site() {
      const flow = useApplyFlow()
      return <p data-testid="site-line">{siteWriteLine(flow.writeState)}</p>
    }
    render(<ApplyFlowProvider><Site /><Controls /><ApplyHost /></ApplyFlowProvider>)
    await screen.findByText(/The outcome of operation op-k is unknown/)
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Check status' }))
    await waitFor(() => expect(screen.getByTestId('site-line').textContent).toBe('Checking the status of the last Apply.'))
  })

  function SiteLine() {
    const flow = useApplyFlow()
    return <p data-testid="site-line">{siteWriteLine(flow.writeState)}</p>
  }

  it('phase 3e: after a reload, before the receipt arrives, Site says it is checking, not that an Apply is running', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-r')
    let deliver!: (value: unknown) => void
    api.applyOperation.mockReturnValueOnce(new Promise((resolve) => { deliver = resolve }))
      .mockImplementation(() => new Promise(() => {}))
    render(<ApplyFlowProvider><SiteLine /><Controls /><ApplyHost /></ApplyFlowProvider>)
    await waitFor(() => expect(api.applyOperation).toHaveBeenCalled())
    expect(screen.getByTestId('site-line').textContent).toBe('Checking the status of the last Apply.')
    // The sheet's reason for a disabled Apply says the same.
    fireEvent.click(screen.getByText('test: review'))
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    expect(within(dialog).queryByText('An Apply is in progress.')).toBeNull()
    expect(within(dialog).getByText('Checking the status of the last Apply.')).toBeTruthy()
    // Once a receipt says it is running, it is running.
    await act(async () => { deliver({ operation_id: 'op-r', state: 'running', created_at: 1, write_state: 'possible', devices: [] }) })
    await waitFor(() => expect(screen.getByTestId('site-line').textContent).toBe('An Apply is running.'))
    expect(within(dialog).getByText('An Apply is in progress.')).toBeTruthy()
  })

  it('phase 3e: during Check status of a completed Apply, the Review sheet footer does not say an Apply is in progress', async () => {
    localStorage.setItem('oonfee_last_apply_operation', 'op-c')
    api.applyOperation.mockResolvedValueOnce({ operation_id: 'op-c', state: 'unknown', created_at: 1, write_state: 'possible', devices: [] })
    render(<ApplyFlowProvider><SiteLine /><Controls /><ApplyHost /></ApplyFlowProvider>)
    await screen.findByText(/The outcome of operation op-c is unknown/)
    let deliver!: (value: unknown) => void
    api.applyOperation.mockReturnValueOnce(new Promise((resolve) => { deliver = resolve }))
    fireEvent.click(within(bar()!).getByRole('button', { name: 'Check status' }))
    fireEvent.click(screen.getByText('test: review'))
    const dialog = await screen.findByRole('dialog', { name: 'Review changes' })
    await waitFor(() => expect(within(dialog).getByText('Checking the status of the last Apply.')).toBeTruthy())
    expect(within(dialog).queryByText('An Apply is in progress.')).toBeNull()
    await act(async () => { deliver({ operation_id: 'op-c', state: 'completed', created_at: 1, write_state: 'possible', devices: [], result: { aborted: false, devices: [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }] } }) })
    await waitFor(() => expect(within(dialog).queryByText('Checking the status of the last Apply.')).toBeNull())
  })
})

// ---------------------------------------------------------------------------
// The table: walk the derived write state through sequences of events and assert the line shown is never false.

describe('write state: no sequence of events shows a false line', () => {
  type Deferred = { stale?: boolean; promise: Promise<unknown>; resolve: (v: unknown) => void; reject: (e: unknown) => void }
  const defer = (): Deferred => {
    let resolve!: (v: unknown) => void
    let reject!: (e: unknown) => void
    const promise = new Promise((res, rej) => { resolve = res; reject = rej })
    promise.catch(() => {})
    return { promise, resolve, reject }
  }
  /** opLive: the page holds an operation that says queued or running (a submitted Apply is queued until its result or a receipt replaces it); after a reload it holds none until the first receipt arrives. */
  interface Model { hasApplied: boolean; opLive: boolean; opKnown: boolean; unsent: boolean; unsentBefore: boolean; inflightApply: boolean; recovering: boolean; unsettled: boolean }
  interface H {
    flow: ApplyFlowValue | null
    previews: Deferred[]; applies: Deferred[]; ops: Deferred[]
    m: Model
    unmount: () => void
  }
  const flush = () => act(async () => { for (let i = 0; i < 6; i++) await Promise.resolve() })
  const result = (aborted: boolean, partial = false) => ({
    aborted, aborted_after: aborted ? 'Workspace access point' : undefined,
    devices: partial
      ? [{ device_id: 1, name: 'Studio gateway', outcome: 'applied', changes: 2 }, { device_id: 2, name: 'Workspace access point', outcome: 'reverted', reason: 'health check failed', changes: 2 }]
      : [{ device_id: 1, name: 'Studio gateway', outcome: aborted ? 'reverted' : 'applied', changes: 2 }],
  })
  const op = (state: string, write: 'none' | 'possible', extra: Record<string, unknown> = {}) =>
    ({ operation_id: 'op', state, created_at: 1, write_state: write, devices: [], ...extra })

  function Capture({ h }: { h: H }) {
    const flow = useApplyFlow()
    h.flow = flow
    return <><p data-testid="site-line">{siteWriteLine(flow.writeState)}</p><ApplyHost /></>
  }
  const staleAll = (h: H) => h.previews.forEach((d) => { d.stale = true })

  async function mount(h: H) {
    const view = render(<ApplyFlowProvider><Capture h={h} /></ApplyFlowProvider>)
    h.unmount = view.unmount
    await flush()
  }
  async function fresh(): Promise<H> {
    localStorage.clear()
    // Keep memory flat over thousands of walks: the mocks would otherwise remember every promise they returned.
    api.preview.mockReset(); api.applySite.mockReset(); api.applyOperation.mockReset()
    const h: H = { flow: null, previews: [], applies: [], ops: [], m: { hasApplied: false, opLive: false, opKnown: false, unsent: false, unsentBefore: false, inflightApply: false, recovering: false, unsettled: false }, unmount: () => {} }
    api.preview.mockImplementation(() => { const d = defer(); h.previews.push(d); return d.promise })
    api.applySite.mockImplementation(() => { const d = defer(); h.applies.push(d); return d.promise })
    api.applyOperation.mockImplementation(() => { const d = defer(); h.ops.push(d); return d.promise })
    await mount(h)
    return h
  }

  const next = <T,>(list: Deferred[]) => list.shift() as Deferred & T
  const pollAgain = () => act(async () => { await vi.advanceTimersByTimeAsync(1100) })

  const EVENTS: Record<string, { can: (h: H) => boolean; run: (h: H) => Promise<void> }> = {
    edit: { can: () => true, run: async (h) => { act(() => notifyStaged()); h.m.unsent = true; staleAll(h) } },
    previewStart: { can: () => true, run: async (h) => { staleAll(h); await act(async () => { void h.flow!.runPreview() }) } },
    previewNoChange: {
      can: (h) => h.previews.length > 0,
      run: async (h) => {
        const d = next<Deferred>(h.previews)
        d.resolve(preview([device({ changes: [] })])); await flush()
        // A preview of the current state that finds nothing means nothing is unsent.
        if (!d.stale) h.m.unsent = false
      },
    },
    invalidate: { can: () => true, run: async (h) => { act(() => notifyInvalidated()); staleAll(h) } },
    timeout8: { can: () => true, run: async () => { await act(async () => { await vi.advanceTimersByTimeAsync(applyResultVisibleMs + 100) }) } },
    rec404: {
      can: (h) => h.m.recovering && h.ops.length > 0,
      run: async (h) => { next(h.ops).reject(new ApiError(404, 'apply operation not found')); await flush(); h.m.recovering = false; h.m.unsettled = false; h.m.opKnown = true; h.m.opLive = false; h.m.unsent = h.m.unsent || h.m.unsentBefore },
    },
    previewOk: {
      can: (h) => h.previews.length > 0,
      run: async (h) => {
        next(h.previews).resolve(preview([device()])); await flush()
        // A held plan becomes eligible for Apply only after the operator has seen it.
        await act(async () => h.flow!.openReview())
        await act(async () => h.flow!.closeReview())
      },
    },
    previewFail: { can: (h) => h.previews.length > 0, run: async (h) => { next(h.previews).reject(new Error('preview offline')); await flush() } },
    applySubmit: {
      can: (h) => Boolean(h.flow!.preview) && !h.flow!.applyDisabled && !h.m.inflightApply && !h.m.recovering,
      run: async (h) => {
        await act(async () => { void h.flow!.runApply() })
        h.m.unsentBefore = h.m.unsent; h.m.unsent = false; h.m.inflightApply = true; h.m.unsettled = false; h.m.opKnown = false; h.m.opLive = false
      },
    },
    applySuccess: { can: (h) => h.m.inflightApply && h.applies.length > 0, run: async (h) => { next(h.applies).resolve(result(false)); await flush(); staleAll(h); h.m.inflightApply = false; h.m.opKnown = true; h.m.opLive = false; h.m.hasApplied = true } },
    applyAborted: { can: (h) => h.m.inflightApply && h.applies.length > 0, run: async (h) => { next(h.applies).resolve(result(true)); await flush(); staleAll(h); h.m.inflightApply = false; h.m.opKnown = true; h.m.opLive = false; h.m.hasApplied = true } },
    applyPartial: { can: (h) => h.m.inflightApply && h.applies.length > 0, run: async (h) => { next(h.applies).resolve(result(true, true)); await flush(); staleAll(h); h.m.inflightApply = false; h.m.opKnown = true; h.m.opLive = false; h.m.hasApplied = true } },
    applyRefused: {
      can: (h) => h.m.inflightApply && h.applies.length > 0,
      run: async (h) => {
        next(h.applies).reject(new ApiError(409, 'refused; nothing was written', { write_state: 'none' })); await flush()
        staleAll(h); h.m.inflightApply = false; h.m.opKnown = true; h.m.opLive = false; h.m.unsent = h.m.unsent || h.m.unsentBefore
      },
    },
    applyLost: {
      can: (h) => h.m.inflightApply && h.applies.length > 0,
      run: async (h) => { next(h.applies).reject(new TypeError('Failed to fetch')); await flush(); staleAll(h); h.m.inflightApply = false; h.m.recovering = true; h.m.opKnown = false; h.m.opLive = true },
    },
    checkStatus: {
      can: (h) => !h.m.recovering && !h.m.inflightApply && Boolean(h.flow!.operationID),
      run: async (h) => { await act(async () => h.flow!.checkStatus()); h.m.recovering = true },
    },
    recRunning: { can: (h) => h.m.recovering && h.ops.length > 0, run: async (h) => { next(h.ops).resolve(op('running', 'possible')); await flush(); await pollAgain(); h.m.opKnown = false; h.m.opLive = true } },
    recStopped: { can: (h) => h.m.recovering && h.ops.length > 0, run: async (h) => { next(h.ops).reject(new Error('controller unreachable')); await flush(); h.m.recovering = false; h.m.unsettled = !h.m.opKnown } },
    recUnknownPossible: { can: (h) => h.m.recovering && h.ops.length > 0, run: async (h) => { next(h.ops).resolve(op('unknown', 'possible')); await flush(); h.m.recovering = false; h.m.unsettled = true; h.m.opKnown = false; h.m.opLive = false } },
    recUnknownNone: {
      can: (h) => h.m.recovering && h.ops.length > 0,
      run: async (h) => { next(h.ops).resolve(op('unknown', 'none')); await flush(); h.m.recovering = false; h.m.unsettled = false; h.m.opKnown = true; h.m.opLive = false; h.m.unsent = h.m.unsent || h.m.unsentBefore },
    },
    recCompleted: { can: (h) => h.m.recovering && h.ops.length > 0, run: async (h) => { next(h.ops).resolve(op('completed', 'possible', { result: result(false) })); await flush(); h.m.recovering = false; h.m.unsettled = false; h.m.opKnown = true; h.m.opLive = false; h.m.hasApplied = true } },
    recFailedPossible: { can: (h) => h.m.recovering && h.ops.length > 0, run: async (h) => { next(h.ops).resolve(op('failed', 'possible', { error: 'apply stopped' })); await flush(); h.m.recovering = false; h.m.unsettled = false; h.m.opKnown = true; h.m.opLive = false; h.m.hasApplied = true } },
    dismiss: { can: () => true, run: async (h) => { act(() => h.flow!.dismissResult()) } },
    reload: {
      can: () => true,
      run: async (h) => {
        h.unmount()
        h.flow = null; h.previews.length = 0; h.applies.length = 0; h.ops.length = 0
        const retained = localStorage.getItem('oonfee_last_apply_operation')
        await mount(h)
        h.m.unsent = false; h.m.unsentBefore = false; h.m.inflightApply = false
        h.m.recovering = Boolean(retained); h.m.unsettled = false; h.m.opKnown = false; h.m.hasApplied = false; h.m.opLive = false
      },
    },
  }
  const coverage: Record<string, number> = { steps: 0, staged: 0, applying: 0, unsettled: 0, rendered: 0 }
  const NAMES = Object.keys(EVENTS)
  const READY = ['edit', 'previewStart', 'previewOk']

  async function check(h: H, trail: string[]) {
    const flow = h.flow!
    const bar = barStatus(flow)
    const w = flow.writeState
    const inflight = h.m.inflightApply || h.m.recovering
    const barText = document.querySelector('.apply-bar')?.textContent ?? ''
    const siteText = screen.getByTestId('site-line').textContent ?? ''
    const why = `after ${trail.join(' > ')}: bar=${JSON.stringify(bar)} write=${JSON.stringify(w)} model=${JSON.stringify(h.m)} barText=${JSON.stringify(barText)} site=${JSON.stringify(siteText)}`
    const stagedShown = bar?.kind === 'staged' || w.staged || w.kind === 'staged'
    // Edits unsent, nothing applying or unsettled: the only time a "not sent" line is true.
    const notSent = h.m.unsent && !h.m.unsettled && !inflight
    if (stagedShown) { coverage.staged++; expect(notSent, why).toBe(true) }
    if (inflight) coverage.applying++
    if (h.m.unsettled && !inflight) coverage.unsettled++
    expect(bar?.kind === 'progress' || w.kind === 'applying', why).toBe(inflight)
    if (h.m.unsettled && !inflight) expect(w.kind, why).toBe('unsettled')

    // The rendered text, not only the derived state.
    for (const [place, text] of [['bar', barText], ['site', siteText]] as const) {
      if (text.includes('Nothing has been sent to a device')) { coverage.rendered++; expect(notSent && !h.m.hasApplied, `${place}: ${why}`).toBe(true) }
      if (text.includes('Settings changed since the last Apply. Not sent yet.')) { coverage.rendered++; expect(notSent && h.m.hasApplied, `${place}: ${why}`).toBe(true) }
    }
    if (barText.includes('An Apply is in progress.') || barText.includes('Applying…')) expect(inflight, why).toBe(true)
    if (barText.includes('Applying…')) expect(h.m.inflightApply, why).toBe(true)
    if (barText.includes('Refreshing the preview…')) expect(!h.m.inflightApply && !h.m.recovering, why).toBe(true)
    if (h.m.unsettled && !inflight) expect(barText, why).not.toMatch(/Preview first/)
    if (bar) expect(barText, why).toContain(bar.text)
    // Site: the running / checking sentences are exact.
    expect(siteText === 'An Apply is running.', why).toBe(h.m.inflightApply || (h.m.recovering && h.m.opLive))
    expect(siteText === 'Checking the status of the last Apply.', why).toBe(!h.m.inflightApply && h.m.recovering && !h.m.opLive)
    // The sheet's reason for a disabled Apply keeps the same distinction (carry-over 3d, 2).
    const reason = applyReason(flow, 'sheet')
    expect(reason === 'An Apply is in progress.', why).toBe(h.m.inflightApply || (h.m.recovering && h.m.opLive))
    expect(reason === 'Checking the status of the last Apply.', why).toBe(!h.m.inflightApply && h.m.recovering && !h.m.opLive)
  }

  async function walk(names: string[]) {
    const h = await fresh()
    const trail: string[] = []
    for (const name of names) {
      const event = EVENTS[name]
      if (!event.can(h)) continue
      trail.push(name)
      coverage.steps++
      ;coverage[name] = (coverage[name] ?? 0) + 1
      await event.run(h)
      await check(h, trail)
    }
    h.unmount()
  }

  beforeEach(() => { vi.useFakeTimers({ shouldAdvanceTime: true }) })

  it('holds for every pair of consecutive events, from a fresh start and from a previewed edit', async () => {
    for (const start of [[], READY]) {
      for (const a of NAMES) for (const b of NAMES) await walk([...start, a, b])
    }
  }, 300_000)

  it('holds for every three-step sequence from a previewed edit that ends in Dismiss or reload', async () => {
    for (const a of NAMES) for (const b of NAMES) for (const last of ['dismiss', 'reload']) await walk([...READY, a, b, last])
  }, 600_000)

  it('holds along 2500 seeded random walks of up to 14 legal events', async () => {
    let seed = 20260101
    const random = () => { seed = (seed * 1664525 + 1013904223) % 4294967296; return seed / 4294967296 }
    for (let walkNumber = 0; walkNumber < 2500; walkNumber++) {
      const h = await fresh()
      const trail: string[] = []
      for (let step = 0; step < 14; step++) {
        const legal = NAMES.filter((name) => EVENTS[name].can(h))
        const name = legal[Math.floor(random() * legal.length)]
        trail.push(name)
        coverage.steps++
        ;coverage[name] = (coverage[name] ?? 0) + 1
        await EVENTS[name].run(h)
        await check(h, [`walk ${walkNumber}`, ...trail])
      }
      h.unmount()
    }
  }, 900_000)

  it('actually reached the states it guards (staged, applying, unsettled)', () => {
    expect(coverage.steps).toBeGreaterThan(2000)
    expect(coverage.staged).toBeGreaterThan(50)
    expect(coverage.applying).toBeGreaterThan(50)
    expect(coverage.unsettled).toBeGreaterThan(10)
    expect(coverage.rendered).toBeGreaterThan(50)
    for (const name of ['previewNoChange', 'invalidate', 'rec404', 'timeout8', 'recStopped', 'applyPartial']) expect(coverage[name], name).toBeGreaterThan(0)
  })
})
