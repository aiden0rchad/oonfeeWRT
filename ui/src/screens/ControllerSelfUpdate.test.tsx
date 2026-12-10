import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api, ApiError, type ControllerInstallPlan, type ControllerUpdateStatus, type SessionInfo } from '../lib/api'
import { ControllerUpdates } from './ControllerUpdates'

const owner: SessionInfo = {
  admin_id: 1, username: 'owner', role: 'owner', role_label: 'Owner', csrf: 'token',
  reauthenticated_until: Math.floor(Date.now() / 1000) + 600,
}

const plan: ControllerInstallPlan = {
  ready: true, plan_id: 'sha256:abc', target_tag: 'v0.1.9', source: 'https://github.com/aiden0rchad/oonfeeWRT',
  source_overridden: false, key_fingerprint: 'aaaa:bbbb', executable: '/opt/oonfee/oonfeewrtd',
  health_timeout_seconds: 120, min_export_passphrase_characters: 16,
}

const status: ControllerUpdateStatus = {
  install_kind: 'binary', state: 'available', current_version: 'v0.1.8', latest_version: '0.1.9', latest_tag: 'v0.1.9',
  release_url: 'https://github.com/aiden0rchad/oonfeeWRT/releases/tag/v0.1.9', update_available: true,
  message: 'A newer published stable release is available.', install: plan,
}

describe('ControllerSelfUpdate', () => {
  // The progress view looks at the controller directly; never reach a real server.
  beforeEach(() => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ status: 200, headers: { get: () => 'same' } }))
  })
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('is shown only to the owner of a binary install', () => {
    const view = render(<ControllerUpdates status={status} session={owner} />)
    expect(screen.getByRole('button', { name: 'Review update to v0.1.9' })).toBeTruthy()
    for (const kind of ['container', 'unknown'] as const) {
      view.rerender(<ControllerUpdates status={{ ...status, install_kind: kind }} session={owner} />)
      expect(screen.queryByRole('button', { name: /Update now/ })).toBeNull()
    }
    view.rerender(<ControllerUpdates status={status} session={{ ...owner, role: 'admin', role_label: 'Admin' }} />)
    expect(screen.queryByRole('button', { name: /Update now/ })).toBeNull()
  })

  it('keeps the button off and says why when no key is pinned', () => {
    const reason = "This build has no trusted release-signing key, so it can't verify updates."
    render(<ControllerUpdates status={{ ...status, install: { ...plan, ready: false, plan_id: undefined, target_tag: undefined, reason_code: 'no_signing_key', reason } }} session={owner} />)
    expect((screen.getByRole('button', { name: 'Update now' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText(reason)).toBeTruthy()
  })

  it('asks for a fresh password before the confirmation when step-up has lapsed', () => {
    render(<ControllerUpdates status={status} session={{ ...owner, reauthenticated_until: null }} />)
    fireEvent.click(screen.getByRole('button', { name: 'Review update to v0.1.9' }))
    expect(screen.getByLabelText('Current password')).toBeTruthy()
    expect(screen.queryByLabelText('Export passphrase for the backup')).toBeNull()
  })

  it('sends exactly the reviewed plan and shows progress', async () => {
    const install = vi.spyOn(api, 'installUpdate').mockResolvedValue({ job: {
      id: 'j1', state: 'running', phase: 'downloading', message: 'Downloading v0.1.9.', progress_percent: 30, tag: 'v0.1.9', started_at: 1,
    } })
    vi.spyOn(api, 'updates').mockResolvedValue(status)
    render(<ControllerUpdates status={status} session={owner} />)
    fireEvent.click(screen.getByRole('button', { name: 'Review update to v0.1.9' }))
    expect(screen.getByText(/restarts and signs everyone out\. No router is contacted\./)).toBeTruthy()
    expect(screen.getByText(/signed by the key above/)).toBeTruthy()
    const submit = screen.getByRole('button', { name: 'Back up and update to v0.1.9' }) as HTMLButtonElement
    fireEvent.change(screen.getByLabelText('Export passphrase for the backup'), { target: { value: 'a-long-export-passphrase' } })
    fireEvent.change(screen.getByLabelText('Repeat export passphrase'), { target: { value: 'a-long-export-passphrase' } })
    expect(submit.disabled).toBe(true)
    fireEvent.click(screen.getByRole('checkbox'))
    fireEvent.click(submit)
    await waitFor(() => expect(install).toHaveBeenCalledWith({
      plan_id: 'sha256:abc', tag: 'v0.1.9', acknowledge_restart: true,
      export_passphrase: 'a-long-export-passphrase', confirm_export_passphrase: 'a-long-export-passphrase',
    }))
    const bar = await screen.findByRole('progressbar', { name: 'Controller update progress' })
    expect(bar.getAttribute('aria-valuenow')).toBe('30')
    expect(screen.getByRole('button', { name: 'Cancel update' })).toBeTruthy()
  })

  it('keeps the form and asks for the password again when step-up lapses on submit', async () => {
    vi.spyOn(api, 'installUpdate').mockRejectedValue(new ApiError(428, 'recent password confirmation is required', { code: 'reauth_required', error: 'recent password confirmation is required' }))
    render(<ControllerUpdates status={status} session={owner} />)
    fireEvent.click(screen.getByRole('button', { name: 'Review update to v0.1.9' }))
    fireEvent.change(screen.getByLabelText('Export passphrase for the backup'), { target: { value: 'a-long-export-passphrase' } })
    fireEvent.change(screen.getByLabelText('Repeat export passphrase'), { target: { value: 'a-long-export-passphrase' } })
    fireEvent.click(screen.getByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Back up and update to v0.1.9' }))
    expect(await screen.findByLabelText('Current password')).toBeTruthy()
    expect(screen.getByRole('alert').textContent).toMatch(/password confirmation expired/)
  })

  it('says a failed update changed nothing', () => {
    render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'failed', phase: 'downloading', message: '', progress_percent: 2, tag: 'v0.1.9', started_at: 1,
      error_code: 'signature_invalid', error: "The release manifest isn't signed by the pinned release-signing key, so the update was refused.",
    } } }} session={owner} />)
    expect(screen.getByRole('alert').textContent).toMatch(/stopped\..*isn't signed.*was not replaced or restarted.*Running now: v0\.1\.8.*Releases come from https:\/\/github\.com/)
  })

  it('asks the owner to wait for signing when the signature is missing', () => {
    render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'failed', phase: 'downloading', message: '', progress_percent: 0, tag: 'v0.1.9', started_at: 1,
      error_code: 'not_signed_yet', error: 'This release has not been signed yet.',
    } } }} session={owner} />)
    const message = screen.getByRole('alert').textContent
    expect(message).toMatch(/Wait until the release has been signed, then try again/)
    expect(message).not.toMatch(/connection to the release source/)
  })

  it('reports a rollback in plain words', () => {
    render(<ControllerUpdates status={{ ...status, install: { ...plan, last: {
      id: 'j1', state: 'rolled_back', from_version: 'v0.1.8', to_tag: 'v0.1.9', reason_code: 'exited',
      reason: 'v0.1.9 stopped during startup (exit status 3) before it came up healthy. The controller went back to v0.1.8 on its own.',
      backup_file: '/data/updates/backups/before-update-j1.oowrtbak', started_at: 1, finished_at: 2,
    } } }} session={owner} />)
    const alert = screen.getByRole('alert')
    expect(alert.textContent).toMatch(/The update to v0\.1\.9 was rolled back\..*went back to v0\.1\.8 on its own.*Running now: v0\.1\.8.*audit log/)
    expect(alert.textContent).toContain('before-update-j1.oowrtbak')
  })

  it('treats a sign-out by the restarted controller as the new instance answering', async () => {
    // 200 is the old instance still up, 503 a version on trial, 401 a new instance that never saw this session.
    const fetchMock = vi.fn().mockResolvedValueOnce({ status: 200 }).mockResolvedValueOnce({ status: 503 }).mockResolvedValue({ status: 401 })
    vi.stubGlobal('fetch', fetchMock)
    render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'restarting', phase: 'restarting', message: '', progress_percent: 80, tag: 'v0.1.9', started_at: 1,
    } } }} session={owner} />)
    expect(screen.getByText('Restarting into v0.1.9')).toBeTruthy()
    expect(await screen.findByText(/Sign in again to see whether v0\.1\.9 is running/, {}, { timeout: 6000 })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Controller is answering' })).toBeTruthy()
    expect(fetchMock.mock.calls.every(([url]) => url === '/api/v1/session')).toBe(true)
  }, 10000)

  it('notices a restart that no poll reported, by a different controller instance answering', async () => {
    vi.spyOn(api, 'updates').mockRejectedValue(new ApiError(0, 'Failed to fetch'))
    const header = (id: string) => ({ get: (name: string) => name === 'X-OonfeeWRT-Instance' ? id : null })
    // The instance that accepted the update, then nothing, then a new instance that signed everyone out.
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ status: 200, headers: header('old') })
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValue({ status: 401, headers: header('new') })
    vi.stubGlobal('fetch', fetchMock)
    render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'running', phase: 'backing_up', message: 'Writing the backup.', progress_percent: 75, tag: 'v0.1.9', started_at: 1,
    } } }} session={owner} />)
    expect(await screen.findByRole('heading', { name: 'Controller is answering' }, { timeout: 8000 })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Cancel update' })).toBeNull()
  }, 12000)

  it('a same-instance sign-out is not taken for the restart', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ status: 401, headers: { get: () => 'old' } })
    vi.stubGlobal('fetch', fetchMock)
    vi.spyOn(api, 'updates').mockResolvedValue({ ...status, install: { ...plan, job: {
      id: 'j1', state: 'restarting', phase: 'restarting', message: '', progress_percent: 80, tag: 'v0.1.9', started_at: 1,
    } } })
    const view = render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'running', phase: 'backing_up', message: '', progress_percent: 75, tag: 'v0.1.9', started_at: 1,
    } } }} session={owner} />)
    await waitFor(() => expect(fetchMock).toHaveBeenCalled())
    view.rerender(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'restarting', phase: 'restarting', message: '', progress_percent: 80, tag: 'v0.1.9', started_at: 1,
    } } }} session={owner} />)
    await new Promise((resolve) => setTimeout(resolve, 2500))
    expect(screen.getByRole('heading', { name: 'Restarting into v0.1.9' })).toBeTruthy()
  }, 8000)

  it('treats a brief outage as reconnecting, not a restart, and keeps following the job', async () => {
    vi.spyOn(api, 'updates').mockRejectedValue(new ApiError(0, 'Failed to fetch'))
    const header = (id: string) => ({ get: (name: string) => name === 'X-OonfeeWRT-Instance' ? id : null })
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ status: 200, headers: header('old') })
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValue({ status: 200, headers: header('old') })
    vi.stubGlobal('fetch', fetchMock)
    render(<ControllerUpdates status={{ ...status, install: { ...plan, job: {
      id: 'j1', state: 'running', phase: 'backing_up', message: 'Writing the backup.', progress_percent: 75, tag: 'v0.1.9', started_at: 1,
    } } }} session={owner} />)
    expect(await screen.findByText(/Reconnecting to the controller:/, {}, { timeout: 4000 })).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Cancel update' }) as HTMLButtonElement).disabled).toBe(true)
    await waitFor(() => expect(screen.queryByText(/Reconnecting to the controller:/)).toBeNull(), { timeout: 4000 })
    expect(screen.getByRole('heading', { name: 'Updating to v0.1.9' })).toBeTruthy()
    expect(screen.queryByRole('heading', { name: /Restarting into/ })).toBeNull()
  }, 12000)
})
