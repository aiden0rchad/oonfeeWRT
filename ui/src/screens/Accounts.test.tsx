import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError, type SessionInfo } from '../lib/api'
import { Accounts } from './Accounts'

/** Opens an account's panel by its row, and returns the panel: its buttons are queried inside it, not the table header's. */
function openAccount(name: string) {
  fireEvent.click(screen.getByText(name))
  return screen.getByRole('dialog', { name })
}


const api = vi.hoisted(() => ({
  accounts: vi.fn(),
  createAccount: vi.fn(),
  setAccountRole: vi.fn(),
  setAccountEnabled: vi.fn(),
  deleteAccount: vi.fn(),
  resetAccountPassword: vi.fn(),
  managedAccountSessions: vi.fn(),
  revokeManagedAccountSession: vi.fn(),
  revokeManagedAccountSessions: vi.fn(),
  reauthenticate: vi.fn(),
}))

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  api,
}))

const session: SessionInfo = {
  admin_id: 1,
  username: 'owner',
  role: 'owner',
  role_label: 'Owner',
  csrf: 'csrf-token',
  reauthenticated_until: null,
}

const owner = {
  id: 1,
  username: 'owner',
  role: 'owner' as const,
  role_label: 'Owner',
  enabled: true,
  created_at: 1_725_000_000,
  last_login_at: 1_725_000_900,
  active_session_count: 1,
}

const operator = {
  id: 2,
  username: 'router-operator',
  role: 'operator' as const,
  role_label: 'Operator',
  enabled: true,
  created_at: 1_725_000_000,
  last_login_at: null,
  active_session_count: 0,
}

const second = { ...owner, id: 3, username: 'second-owner', last_login_at: 1_725_000_500 }

const roles = [
  { value: 'owner' as const, label: 'Owner', description: 'Full controller access.' },
  { value: 'admin' as const, label: 'Administrator', description: 'Manage the network.' },
  { value: 'operator' as const, label: 'Operator', description: 'Operate the network.' },
  { value: 'viewer' as const, label: 'Read only', description: 'View controller state.' },
]

function renderAccounts() {
  return render(<Accounts
    session={session}
    onSessionChange={vi.fn()}
    onCurrentSessionRevoked={vi.fn()}
  />)
}

describe('Accounts', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.accounts.mockResolvedValue({ accounts: [owner, operator], roles })
    api.managedAccountSessions.mockResolvedValue({ sessions: [] })
  })

  it('lists the accounts on the standard table: name, role, state, last sign-in; a state mark only for Disabled', async () => {
    api.accounts.mockResolvedValue({ accounts: [owner, operator, { ...operator, id: 4, username: 'front-desk', enabled: false }], roles })
    renderAccounts()
    await screen.findByText('router-operator')
    expect(screen.getByRole('heading', { name: 'Accounts · 3' })).toBeTruthy()
    const table = screen.getByRole('table', { name: 'Controller accounts' })
    expect(within(table).getAllByRole('columnheader').map((cell) => cell.textContent?.trim())).toEqual(
      expect.arrayContaining(['Name', 'Role', 'State', 'Last sign-in']))
    expect(within(table).getByText('You')).toBeTruthy()
    expect(within(table).getByText('Disabled').closest('.ui-status')).toBeTruthy()
    expect(table.querySelectorAll('tbody button')).toHaveLength(0) // the row is the target: no per-row buttons
  })

  it('labels role selectors separately from their changing descriptions', async () => {
    renderAccounts()

    await screen.findByText('router-operator')
    fireEvent.click(screen.getByRole('button', { name: 'Add an account' }))
    const createRole = screen.getByRole('combobox', { name: 'Role' })
    const createDescriptionID = createRole.getAttribute('aria-describedby')
    expect(createDescriptionID).toBeTruthy()
    expect(document.getElementById(createDescriptionID!)?.textContent).toBe('View controller state.')

    for (const role of roles) {
      fireEvent.change(createRole, { target: { value: role.value } })
      expect(screen.getByRole('combobox', { name: 'Role' })).toBe(createRole)
      expect(document.getElementById(createDescriptionID!)?.textContent).toBe(role.description)
    }
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))

    const panel = openAccount('router-operator')
    fireEvent.click(within(panel).getByRole('button', { name: 'Role' }))
    const newRole = screen.getByRole('combobox', { name: 'New role' })
    const newDescriptionID = newRole.getAttribute('aria-describedby')
    expect(newDescriptionID).toBeTruthy()
    expect(newDescriptionID).not.toBe(createDescriptionID)
    expect(document.getElementById(newDescriptionID!)?.textContent).toBe('Operate the network.')
    expect(api.createAccount).not.toHaveBeenCalled()
    expect(api.setAccountRole).not.toHaveBeenCalled()
  })

  it('runs a named role change and requires a username-specific delete confirmation', async () => {
    api.setAccountRole.mockResolvedValue({
      account: { ...operator, role: 'admin', role_label: 'Administrator' },
    })
    renderAccounts()

    await screen.findByText('router-operator')
    const panel = openAccount('router-operator')
    fireEvent.click(within(panel).getByRole('button', { name: 'Role' }))
    fireEvent.change(screen.getByLabelText(/new role/i), { target: { value: 'admin' } })
    fireEvent.click(screen.getByRole('button', { name: /change.*router-operator.*admin/i }))

    await waitFor(() => expect(api.setAccountRole).toHaveBeenCalledWith(2, 'admin'))
    fireEvent.click(await within(panel).findByRole('button', { name: 'Delete' }))

    expect(screen.getByRole('button', { name: /^delete.*router-operator/i })).toBeTruthy()
    expect(api.deleteAccount).not.toHaveBeenCalled()
  })

  it('creates an account with the selected role and clears its password', async () => {
    api.createAccount.mockResolvedValue({
      account: { ...operator, id: 3, username: 'auditor', role: 'viewer', role_label: 'Read only' },
    })
    renderAccounts()

    await screen.findByText('router-operator')
    fireEvent.click(screen.getByRole('button', { name: 'Add an account' }))
    const username = screen.getByLabelText(/^username/i)
    const password = screen.getByLabelText(/^password/i) as HTMLInputElement
    const confirm = screen.getByLabelText(/repeat password/i) as HTMLInputElement
    fireEvent.change(username, { target: { value: 'auditor' } })
    fireEvent.change(password, { target: { value: 'auditor correct horse staple' } })
    fireEvent.change(confirm, { target: { value: 'auditor correct horse staple' } })
    fireEvent.change(screen.getByLabelText(/^role/i), { target: { value: 'viewer' } })
    fireEvent.click(screen.getByRole('button', { name: /create account/i }))

    await waitFor(() => expect(api.createAccount).toHaveBeenCalledWith(
      'auditor',
      'auditor correct horse staple',
      'viewer',
    ))
    // The form is gone with its panel, and no field still holds the password.
    await waitFor(() => expect(screen.queryByLabelText(/^username/i)).toBeNull())
    expect(screen.queryByDisplayValue('auditor correct horse staple')).toBeNull()
    expect(password.isConnected).toBe(false)
  })

  it('does not carry a finished action’s notice into the next panel it opens', async () => {
    api.createAccount.mockResolvedValue({
      account: { ...operator, id: 3, username: 'auditor', role: 'viewer', role_label: 'Read only' },
    })
    renderAccounts()

    await screen.findByText('router-operator')
    fireEvent.click(screen.getByRole('button', { name: 'Add an account' }))
    fireEvent.change(screen.getByLabelText(/^username/i), { target: { value: 'auditor' } })
    fireEvent.change(screen.getByLabelText(/^password/i), { target: { value: 'auditor correct horse staple' } })
    fireEvent.change(screen.getByLabelText(/repeat password/i), { target: { value: 'auditor correct horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /create account/i }))
    expect(await screen.findByText('create “auditor” completed.')).toBeTruthy()

    const panel = openAccount('router-operator')
    expect(within(panel).queryByText(/completed\./)).toBeNull()
    expect(screen.queryByText(/completed\./)).toBeNull()
  })

  it('requires reauthentication and an explicit retry without retaining either password', async () => {
    api.resetAccountPassword
      .mockRejectedValueOnce(new ApiError(428, 'reauth_required', { error: 'reauth_required' }))
      .mockResolvedValueOnce({ ok: true, revoked_sessions: 0 })
    api.reauthenticate.mockResolvedValue({ reauthenticated_until: 1_725_004_600 })
    renderAccounts()

    await screen.findByText('router-operator')
    const panel = openAccount('router-operator')
    fireEvent.click(within(panel).getByRole('button', { name: /reset password/i }))
    const next = screen.getByLabelText(/^new password/i) as HTMLInputElement
    const confirm = screen.getByLabelText(/repeat new password/i) as HTMLInputElement
    fireEvent.change(next, { target: { value: 'replacement correct horse staple' } })
    fireEvent.change(confirm, { target: { value: 'replacement correct horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /reset password for.*router-operator/i }))

    await waitFor(() => expect(api.resetAccountPassword).toHaveBeenCalledTimes(1))
    expect(next.value).toBe('')
    expect(confirm.value).toBe('')

    const ownerPassword = screen.getByLabelText(/current password/i) as HTMLInputElement
    fireEvent.change(ownerPassword, { target: { value: 'owner correct horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /confirm identity/i }))

    await waitFor(() => expect(api.reauthenticate).toHaveBeenCalledWith('owner correct horse staple'))
    await waitFor(() => expect(screen.queryByDisplayValue('owner correct horse staple')).toBeNull())
    expect(api.resetAccountPassword).toHaveBeenCalledTimes(1)

    expect((screen.getByRole('button', {
      name: /retry reset.*router-operator/i,
    }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.change(next, { target: { value: 'second replacement horse staple' } })
    fireEvent.change(confirm, { target: { value: 'second replacement horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /retry reset.*router-operator/i }))

    await waitFor(() => expect(api.resetAccountPassword).toHaveBeenNthCalledWith(
      2,
      2,
      'second replacement horse staple',
    ))
  })

  it('asks for the step-up password before a create the controller will not run yet, and does not retry by itself', async () => {
    api.createAccount.mockRejectedValueOnce(new ApiError(428, 'reauth_required', { error: 'reauth_required' }))
    api.reauthenticate.mockResolvedValue({ reauthenticated_until: 1_725_004_600 })
    renderAccounts()
    await screen.findByText('router-operator')
    fireEvent.click(screen.getByRole('button', { name: 'Add an account' }))
    fireEvent.change(screen.getByLabelText(/^username/i), { target: { value: 'auditor' } })
    fireEvent.change(screen.getByLabelText(/^password/i), { target: { value: 'auditor correct horse staple' } })
    fireEvent.change(screen.getByLabelText(/repeat password/i), { target: { value: 'auditor correct horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /create account/i }))
    await waitFor(() => expect(api.createAccount).toHaveBeenCalledTimes(1))
    expect(await screen.findByText(/needs your current password/)).toBeTruthy()
    fireEvent.change(screen.getByLabelText(/current password/i), { target: { value: 'owner correct horse staple' } })
    fireEvent.click(screen.getByRole('button', { name: /confirm identity/i }))
    await waitFor(() => expect(api.reauthenticate).toHaveBeenCalledWith('owner correct horse staple'))
    expect(api.createAccount).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('button', { name: /retry create.*auditor/i })).toBeTruthy()
  })

  it('requires a named confirmation before revoking a managed session', async () => {
    api.managedAccountSessions.mockResolvedValue({ sessions: [{
      id: 'opaque-session-id', current: false, created_at: 1_725_000_000,
      last_seen_at: 1_725_000_900, expires_at: 1_725_004_600,
      peer_address: '192.168.1.22',
    }] })
    api.revokeManagedAccountSession.mockResolvedValue({ ok: true, revoked: 1, signed_out: false })
    renderAccounts()

    await screen.findByText('router-operator')
    const panel = openAccount('router-operator')
    fireEvent.click(within(panel).getByRole('button', { name: 'Sessions' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke 192.168.1.22' }))

    expect(api.revokeManagedAccountSession).not.toHaveBeenCalled()
    fireEvent.click(await screen.findByRole('button', { name: /revoke 192\.168\.1\.22 for.*router-operator/i }))
    await waitFor(() => expect(api.revokeManagedAccountSession).toHaveBeenCalledWith(2, 'opaque-session-id'))
  })

  describe('the last enabled owner', () => {
    it('cannot be disabled or deleted, nor demoted: the buttons are off with the reason beside them', async () => {
      renderAccounts()
      await screen.findByText('router-operator')
      const panel = openAccount('owner')
      expect((within(panel).getByRole('button', { name: 'Disable' }) as HTMLButtonElement).disabled).toBe(true)
      expect((within(panel).getByRole('button', { name: 'Delete' }) as HTMLButtonElement).disabled).toBe(true)
      expect(within(panel).getByRole('note').textContent).toMatch(/last enabled owner, so it cannot be demoted, disabled or deleted/)
      fireEvent.click(within(panel).getByRole('button', { name: 'Role' }))
      fireEvent.change(screen.getByLabelText(/new role/i), { target: { value: 'admin' } })
      expect((screen.getByRole('button', { name: /change.*owner.*admin/i }) as HTMLButtonElement).disabled).toBe(true)
      expect(api.setAccountRole).not.toHaveBeenCalled()
      expect(api.setAccountEnabled).not.toHaveBeenCalled()
      expect(api.deleteAccount).not.toHaveBeenCalled()
    })

    it('is a plain account again once a second enabled owner exists', async () => {
      api.accounts.mockResolvedValue({ accounts: [owner, second], roles })
      renderAccounts()
      await screen.findByText('second-owner')
      const panel = openAccount('owner')
      expect((within(panel).getByRole('button', { name: 'Disable' }) as HTMLButtonElement).disabled).toBe(false)
      expect((within(panel).getByRole('button', { name: 'Delete' }) as HTMLButtonElement).disabled).toBe(false)
      expect(within(panel).queryByRole('note')).toBeNull()
    })

    it('still shows the controller\'s refusal when its roster was stale, and removes nothing', async () => {
      api.accounts.mockResolvedValue({ accounts: [owner, second], roles })
      api.deleteAccount.mockRejectedValue(new ApiError(409, 'the last enabled owner cannot be disabled, demoted, or deleted'))
      renderAccounts()
      await screen.findByText('second-owner')
      const panel = openAccount('owner')
      fireEvent.click(within(panel).getByRole('button', { name: 'Delete' }))
      fireEvent.click(within(panel).getByRole('button', { name: /^delete.*owner/i }))
      expect((await screen.findByRole('alert')).textContent).toContain('the last enabled owner cannot be disabled, demoted, or deleted')
      expect(screen.getByRole('dialog', { name: 'owner' })).toBeTruthy()
      expect(screen.getByText('second-owner')).toBeTruthy()
    })
  })
})
