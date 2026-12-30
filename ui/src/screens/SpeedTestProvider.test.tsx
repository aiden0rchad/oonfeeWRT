import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../lib/api'
import type { SpeedTestProviderSetting } from '../lib/api'
import { SpeedTestProvider } from './SpeedTestProvider'

const mocks = vi.hoisted(() => ({ reauthenticate: vi.fn(), setSpeedTestProvider: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))

const unchosen: SpeedTestProviderSetting = { provider: 'cloudflare', server_url: '', revision: 0, changed_at: null, changed_by: '' }

describe('SpeedTestProvider', () => {
  beforeEach(() => vi.clearAllMocks())

  it('lets the Owner choose a LibreSpeed server, confirming identity first, then reads the disclosure again', async () => {
    mocks.reauthenticate.mockResolvedValue({ reauthenticated_until: 9e9 })
    mocks.setSpeedTestProvider.mockResolvedValue({ provider: 'librespeed', server_url: 'https://speed.example.net/', revision: 1, changed_at: 5, changed_by: 'owner', changed: true })
    const saved = vi.fn()
    render(<SpeedTestProvider setting={unchosen} owner locked={false} onSaved={saved} />)
    expect(screen.getByText(/the default/)).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    const form = screen.getByRole('form', { name: 'Change speed-test provider' })
    fireEvent.click(within(form).getByRole('radio', { name: /LibreSpeed server you run/ }))
    fireEvent.change(within(form).getByLabelText('LibreSpeed server address'), { target: { value: 'https://speed.example.net' } })
    fireEvent.change(within(form).getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Save provider' }))

    await waitFor(() => expect(saved).toHaveBeenCalledOnce())
    expect(mocks.reauthenticate).toHaveBeenCalledWith('fixture-reauth')
    expect(mocks.setSpeedTestProvider).toHaveBeenCalledWith('librespeed', 'https://speed.example.net', 0)
    expect(mocks.reauthenticate.mock.invocationCallOrder[0]).toBeLessThan(mocks.setSpeedTestProvider.mock.invocationCallOrder[0])
    expect(screen.getByRole('status').textContent).toMatch(/Provider changed to LibreSpeed\. Nothing was sent to it/)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Change provider' })))
  })

  it('sends no server address for Cloudflare, even one typed before switching back', async () => {
    mocks.reauthenticate.mockResolvedValue({})
    mocks.setSpeedTestProvider.mockResolvedValue({ ...unchosen, revision: 3, changed: true })
    const setting = { provider: 'librespeed', server_url: 'https://speed.example.net/', revision: 2, changed_at: 1, changed_by: 'owner' } as const
    render(<SpeedTestProvider setting={setting} owner locked={false} onSaved={() => {}} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    fireEvent.click(screen.getByRole('radio', { name: /Cloudflare/ }))
    expect(screen.queryByLabelText('LibreSpeed server address')).toBeNull()
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'p' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }))
    await waitFor(() => expect(mocks.setSpeedTestProvider).toHaveBeenCalledWith('cloudflare', '', 2))
  })

  it('on a stale form changes nothing, says so and reads the provider again', async () => {
    mocks.reauthenticate.mockResolvedValue({})
    mocks.setSpeedTestProvider.mockRejectedValue(new ApiError(409, 'the speed-test provider was changed since this form was opened; nothing was changed'))
    const saved = vi.fn()
    render(<SpeedTestProvider setting={unchosen} owner locked={false} onSaved={saved} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'p' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }))
    await waitFor(() => expect(saved).toHaveBeenCalledOnce())
    expect(screen.queryByRole('form')).toBeNull()
    expect(screen.getByRole('status').textContent).toMatch(/^Nothing was changed: /)
  })

  it('keeps the form and the choice when the controller refuses the address', async () => {
    mocks.reauthenticate.mockResolvedValue({})
    mocks.setSpeedTestProvider.mockRejectedValue(new ApiError(400, 'the LibreSpeed server address must be an http:// or https:// address'))
    const saved = vi.fn()
    render(<SpeedTestProvider setting={unchosen} owner locked={false} onSaved={saved} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    fireEvent.click(screen.getByRole('radio', { name: /LibreSpeed/ }))
    fireEvent.change(screen.getByLabelText('LibreSpeed server address'), { target: { value: 'https://u:p@speed.example.net' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'p' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save provider' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/must be an http/)
    expect((screen.getByLabelText('LibreSpeed server address') as HTMLInputElement).value).toBe('https://u:p@speed.example.net')
    expect(saved).not.toHaveBeenCalled()
  })

  it('shows everyone else the provider, with no way to change it, and an unusable setting as a blocking error', () => {
    const error = 'The saved speed-test provider is not one the controller accepts, so no test can run until an Owner chooses a provider again'
    render(<SpeedTestProvider setting={{ ...unchosen, error }} owner={false} locked={false} onSaved={() => {}} />)
    expect(screen.queryByRole('button', { name: 'Change provider' })).toBeNull()
    expect(screen.getByText('Only the Owner can change it.')).toBeTruthy()
    expect(screen.getByRole('alert').textContent).toBe(`${error}. Ask an Owner to choose the provider again.`)
  })

  it('reopens an unusable LibreSpeed setting on LibreSpeed, so saving only the password never switches to Cloudflare', () => {
    render(<SpeedTestProvider setting={{ provider: 'librespeed', server_url: '', revision: 4, changed_at: 1, changed_by: 'owner', error: 'unusable' }}
      owner locked={false} onSaved={() => {}} />)
    expect(screen.getByRole('alert').textContent).toMatch(/Choose Change provider and enter the address again, without a user name or password/)
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    expect((screen.getByRole('radio', { name: /LibreSpeed/ }) as HTMLInputElement).checked).toBe(true)
    expect((screen.getByLabelText('LibreSpeed server address') as HTMLInputElement).value).toBe('')
    expect(screen.getAllByRole('alert')[0].textContent).toMatch(/Enter the LibreSpeed server address again, or choose Cloudflare\.$/)
  })

  it('waits for an explicit choice when the saved provider is not one it recognises', async () => {
    mocks.reauthenticate.mockResolvedValue({})
    render(<SpeedTestProvider setting={{ provider: 'retired' as never, server_url: '', revision: 4, changed_at: 1, changed_by: 'owner', error: 'unusable' }}
      owner locked={false} onSaved={() => {}} />)
    fireEvent.click(screen.getByRole('button', { name: 'Change provider' }))
    expect(screen.getAllByRole('radio').some((radio) => (radio as HTMLInputElement).checked)).toBe(false)
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'p' } })
    fireEvent.submit(screen.getByRole('form', { name: 'Change speed-test provider' }))
    expect((await screen.findByText('Choose where tests run against')).textContent).toBeTruthy()
    expect(mocks.reauthenticate).not.toHaveBeenCalled()
    expect(mocks.setSpeedTestProvider).not.toHaveBeenCalled()
  })

  it('does not open while a test is starting', () => {
    render(<SpeedTestProvider setting={unchosen} owner locked onSaved={() => {}} />)
    expect((screen.getByRole('button', { name: 'Change provider' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('names the Owner who chose the server and when, from the controller’s unix seconds', () => {
    const at = Date.UTC(2026, 10, 24, 12) / 1000
    render(<SpeedTestProvider setting={{ provider: 'librespeed', server_url: 'https://speed.example.net/', revision: 1, changed_at: at, changed_by: 'owner' }}
      owner={false} locked={false} onSaved={() => {}} />)
    const line = screen.getByText(/^Provider:/).textContent ?? ''
    expect(line).toContain('LibreSpeed at https://speed.example.net/ · chosen by owner')
    expect(line).toMatch(/2[45] Nov/)
  })
})
