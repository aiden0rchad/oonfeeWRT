import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '../lib/api'
import { Tokens } from './Tokens'

const api = vi.hoisted(() => ({
  apiTokens: vi.fn(),
  createAPIToken: vi.fn(),
  revokeAPIToken: vi.fn(),
  reauthenticate: vi.fn(),
  mcpAccess: vi.fn(),
  setMCPAccess: vi.fn(),
}))

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  api,
}))

const now = Math.floor(Date.now() / 1000)
const grafana = {
  id: 4, name: 'grafana', role: 'viewer' as const, role_label: 'Read only',
  owner_admin_id: 1, owner_username: 'owner', created_at: now - 600, expires_at: now + 86_400, last_used_at: null, assistant: false,
}
const listing = (tokens = [grafana]) => ({ tokens, max_per_account: 25, default_days: 90, max_days: 365 })
const access = (enabled: boolean) => ({
  enabled, changed_at: enabled ? now : null, changed_by: enabled ? 'owner' : '', endpoint: '/mcp',
  disclosure: 'Your assistant\u2019s provider receives whatever the assistant reads.',
  caveat: 'Names you typed are sent as they are.',
  tools: [{ name: 'get_network_summary', title: 'Network summary', sees: 'Counts only, never a client\u2019s name, MAC or address.' }],
})
const SECRET = 'oft_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'

describe('Tokens', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.apiTokens.mockResolvedValue(listing())
    api.mcpAccess.mockResolvedValue(access(false))
  })

  it('creates a read-only token by default and shows its secret only until the panel closes', async () => {
    api.createAPIToken.mockResolvedValue({ token: { ...grafana, id: 5, name: 'ci' }, secret: SECRET })
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    const panel = screen.getByRole('dialog', { name: 'Create a token' })
    expect((within(panel).getByRole('combobox', { name: 'Role' }) as HTMLSelectElement).value).toBe('viewer')
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: ' ci ' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Create token' }))

    await waitFor(() => expect(api.createAPIToken).toHaveBeenCalledWith('ci', 'viewer', 90, false))
    const shown = await screen.findByDisplayValue(SECRET)
    expect(screen.getByText('This is the only time the controller shows this token.')).toBeTruthy()
    expect(shown.hasAttribute('readonly')).toBe(true)

    fireEvent.click(screen.getByRole('button', { name: 'I have stored the token' }))
    expect(screen.queryByDisplayValue(SECRET)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Create a token' }))
    expect(screen.queryByDisplayValue(SECRET)).toBeNull()
  })

  it('asks for the password on 428 and creates nothing until the owner retries', async () => {
    api.createAPIToken
      .mockRejectedValueOnce(new ApiError(428, 'recent password confirmation is required'))
      .mockResolvedValueOnce({ token: { ...grafana, id: 6, name: 'nightly', role: 'admin', role_label: 'Administrator' }, secret: SECRET })
    api.reauthenticate.mockResolvedValue({ reauthenticated_until: now + 300 })
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    const panel = screen.getByRole('dialog', { name: 'Create a token' })
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: 'nightly' } })
    fireEvent.change(within(panel).getByRole('combobox', { name: 'Role' }), { target: { value: 'admin' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Create token' }))

    const password = await screen.findByLabelText('Current password')
    expect(document.activeElement).toBe(password)
    // The disabled form gives way to what will be created.
    expect(screen.queryByLabelText('Name')).toBeNull()
    expect(within(screen.getByRole('dialog', { name: 'Create a token' })).getByText('Administrator')).toBeTruthy()
    fireEvent.change(password, { target: { value: 'owner password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm identity' }))
    await waitFor(() => expect(api.reauthenticate).toHaveBeenCalledWith('owner password'))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Retry create “nightly”' })))
    expect(api.createAPIToken).toHaveBeenCalledOnce()

    fireEvent.click(await screen.findByRole('button', { name: 'Retry create “nightly”' }))
    await waitFor(() => expect(api.createAPIToken).toHaveBeenLastCalledWith('nightly', 'admin', 90, false))
    expect(await screen.findByDisplayValue(SECRET)).toBeTruthy()
  })

  it('starts every create form as a fresh read-only draft', async () => {
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    let panel = screen.getByRole('dialog', { name: 'Create a token' })
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: 'abandoned' } })
    fireEvent.change(within(panel).getByRole('combobox', { name: 'Role' }), { target: { value: 'admin' } })
    fireEvent.click(within(panel).getByRole('button', { name: /close/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Create a token' }))
    panel = screen.getByRole('dialog', { name: 'Create a token' })
    expect((within(panel).getByRole('combobox', { name: 'Role' }) as HTMLSelectElement).value).toBe('viewer')
    expect((within(panel).getByLabelText('Name') as HTMLInputElement).value).toBe('')
  })

  it('asks before a close discards the one-time secret, and selects it when copying is refused', async () => {
    api.createAPIToken.mockResolvedValue({ token: { ...grafana, id: 5, name: 'ci' }, secret: SECRET })
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) } })
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    const panel = screen.getByRole('dialog', { name: 'Create a token' })
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: 'ci' } })
    fireEvent.click(within(panel).getByRole('button', { name: 'Create token' }))
    const field = await screen.findByDisplayValue(SECRET) as HTMLInputElement

    fireEvent.click(screen.getByRole('button', { name: 'Copy token' }))
    expect(await screen.findByText(/The whole token is selected/)).toBeTruthy()
    expect(document.activeElement).toBe(field)

    fireEvent.click(within(screen.getByRole('dialog', { name: 'ci' })).getByRole('button', { name: /^close/i }))
    expect(screen.getByDisplayValue(SECRET)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Keep it open' }))
    expect(screen.getByDisplayValue(SECRET)).toBeTruthy()
    fireEvent.click(within(screen.getByRole('dialog', { name: 'ci' })).getByRole('button', { name: /^close/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Close and lose the token' }))
    expect(screen.queryByDisplayValue(SECRET)).toBeNull()
  })

  it('asks before Create a token or a section change drops the secret, then does what was asked', async () => {
    api.createAPIToken.mockResolvedValue({ token: { ...grafana, id: 5, name: 'ci' }, secret: SECRET })
    const guards: unknown[] = []
    render(<Tokens onLeaveGuard={(guard) => guards.push(guard)} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    fireEvent.change(within(screen.getByRole('dialog', { name: 'Create a token' })).getByLabelText('Name'), { target: { value: 'ci' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create token' }))
    await screen.findByDisplayValue(SECRET)

    fireEvent.click(screen.getByRole('button', { name: 'Create a token' }))
    expect(screen.getByDisplayValue(SECRET)).toBeTruthy()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Keep it open' }))
    fireEvent.click(screen.getByRole('button', { name: 'Close and lose the token' }))
    expect(screen.queryByDisplayValue(SECRET)).toBeNull()
    expect((within(screen.getByRole('dialog', { name: 'Create a token' })).getByLabelText('Name') as HTMLInputElement).value).toBe('')
    expect(guards.at(-1)).toBeNull()

    fireEvent.change(within(screen.getByRole('dialog', { name: 'Create a token' })).getByLabelText('Name'), { target: { value: 'ci' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create token' }))
    await screen.findByDisplayValue(SECRET)
    const guard = guards.at(-1) as (leave: () => void) => void
    const leave = vi.fn()
    act(() => guard(leave))
    expect(leave).not.toHaveBeenCalled()
    expect(screen.getByDisplayValue(SECRET)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Close and lose the token' }))
    expect(leave).toHaveBeenCalledOnce()
    expect(guards.at(-1)).toBeNull()
  })

  it('turns a token Expired when its time comes on an idle screen', async () => {
    const soon = { ...grafana, expires_at: Math.floor(Date.now() / 1000) + 1 }
    api.apiTokens.mockResolvedValue(listing([soon]))
    render(<Tokens />)
    expect(await screen.findByText('Active')).toBeTruthy()
    expect(await screen.findByText('Expired', {}, { timeout: 4000 })).toBeTruthy()
    expect(api.apiTokens).toHaveBeenCalledOnce()
  })

  it('revokes only after a named confirmation', async () => {
    api.revokeAPIToken.mockResolvedValue({ token: grafana })
    render(<Tokens />)
    fireEvent.click(await screen.findByText('grafana'))
    const panel = screen.getByRole('dialog', { name: 'grafana' })
    fireEvent.click(within(panel).getByRole('button', { name: 'Revoke' }))
    expect(api.revokeAPIToken).not.toHaveBeenCalled()
    api.apiTokens.mockResolvedValue(listing([]))
    fireEvent.click(within(panel).getByRole('button', { name: 'Revoke “grafana”' }))
    await waitFor(() => expect(api.revokeAPIToken).toHaveBeenCalledWith(4))
    expect(await screen.findByText(/Anything using it is refused from now on/)).toBeTruthy()
  })

  it('turns assistant access on only after the password, and says what an assistant will see', async () => {
    api.reauthenticate.mockResolvedValue({ reauthenticated_until: now + 300 })
    api.setMCPAccess.mockResolvedValue({ ...access(true), changed: true })
    render(<Tokens />)
    expect(await screen.findByText('Off (default)')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Turn assistant access on' }))
    expect(api.setMCPAccess).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'owner password' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn assistant access on' }))
    await waitFor(() => expect(api.setMCPAccess).toHaveBeenCalledWith(true))
    expect(api.reauthenticate).toHaveBeenCalledWith('owner password')
    expect(await screen.findByText(/Assistant access is on/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Turn assistant access off' })).toBeTruthy()
  })

  // Another tab can create an assistant token after this list loaded, so even a count of zero is no promise.
  it('warns that any assistant token reads as soon as access is turned on, even when none was found', async () => {
    render(<Tokens />)
    expect(await screen.findByText('None found at last check')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Turn assistant access on' }))
    expect(screen.getByText(/lets any unexpired assistant token read immediately/)).toBeTruthy()
    expect(screen.getByText('MCP address unavailable while access is off')).toBeTruthy()
  })

  it('keeps the load failure and Retry after the create panel opens and closes', async () => {
    api.apiTokens.mockRejectedValue(new Error('controller unreachable'))
    render(<Tokens />)
    expect(await screen.findByText('The token list did not load.')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Create a token' }))
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Create a token' })).getByRole('button', { name: 'Close' }))
    expect(screen.queryByText('Loading API tokens…')).toBeNull()
    expect(screen.getByText('The token list did not load.')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Retry' }).length).toBeGreaterThan(0)
  })

  it('creates an assistant token as read only, whatever role was picked before', async () => {
    api.createAPIToken.mockResolvedValue({ token: { ...grafana, id: 7, name: 'claude', assistant: true }, secret: SECRET })
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    const panel = screen.getByRole('dialog', { name: 'Create a token' })
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: 'claude' } })
    fireEvent.change(within(panel).getByRole('combobox', { name: 'Role' }), { target: { value: 'admin' } })
    fireEvent.change(within(panel).getByRole('combobox', { name: 'For' }), { target: { value: 'assistant' } })
    expect(within(panel).queryByRole('combobox', { name: 'Role' })).toBeNull()
    fireEvent.click(within(panel).getByRole('button', { name: 'Create token' }))
    await waitFor(() => expect(api.createAPIToken).toHaveBeenCalledWith('claude', 'viewer', 90, true))
    expect(await screen.findByText(/only while assistant access is on \(it is off now\)/)).toBeTruthy()
  })

  it('does not promise that nothing can read when the list failed to refresh after a new assistant token', async () => {
    api.createAPIToken.mockResolvedValue({ token: { ...grafana, id: 7, name: 'claude', assistant: true }, secret: SECRET })
    render(<Tokens />)
    fireEvent.click(await screen.findByRole('button', { name: 'Create a token' }))
    const panel = screen.getByRole('dialog', { name: 'Create a token' })
    fireEvent.change(within(panel).getByLabelText('Name'), { target: { value: 'claude' } })
    fireEvent.change(within(panel).getByRole('combobox', { name: 'For' }), { target: { value: 'assistant' } })
    api.apiTokens.mockRejectedValue(new Error('controller unreachable'))
    fireEvent.click(within(panel).getByRole('button', { name: 'Create token' }))
    fireEvent.click(await screen.findByRole('button', { name: 'I have stored the token' }))
    fireEvent.click(screen.getByRole('button', { name: 'Turn assistant access on' }))
    expect(screen.getByText(/Count unavailable/)).toBeTruthy()
    expect(screen.getByLabelText('Current password').getAttribute('aria-describedby')).toBeTruthy()
    expect(screen.getByText(/token list did not load\. Turning this on lets any unexpired assistant token read/)).toBeTruthy()
    expect(screen.queryByText(/nothing can read until you create one/)).toBeNull()
  })
})
