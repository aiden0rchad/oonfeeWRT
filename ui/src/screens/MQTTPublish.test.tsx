import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { MQTTPublish } from './MQTTPublish'
import type { SessionInfo } from '../lib/api'
import type { MQTTSetting } from '../lib/integrations'

const mocks = vi.hoisted(() => ({ mqtt: vi.fn(), saveMqtt: vi.fn(), deleteMqtt: vi.fn(), setMqttEnabled: vi.fn(), setMqttDiscovery: vi.fn(), testMqtt: vi.fn(), reauthenticate: vi.fn() }))
const errors = vi.hoisted(() => ({
  ApiError: class extends Error { constructor(public status: number, message: string, public body?: unknown) { super(message) } },
}))
vi.mock('../lib/api', () => ({ api: mocks, isDemo: false, ApiError: errors.ApiError }))

const owner = { role: 'owner' } as SessionInfo
const saved: MQTTSetting = {
  configured: true, host: 'mqtt.home.example', port: 8883, tls: true, tls_fingerprint: '', username: 'publisher', has_password: true,
  topic_prefix: 'oonfeewrt', client_id: 'oonfeewrt0a1b2c3d4e5f', enabled: false, revision: 4, changed_at: 100, changed_by: 'owner',
  topics: { status: 'oonfeewrt/status', devices: 'oonfeewrt/devices/+/state', wan: 'oonfeewrt/wan/state', alerts: 'oonfeewrt/alerts', test: 'oonfeewrt/test' },
  status: { state: 'off', last_error: '', last_error_at: null, connected_at: null, last_publish_at: null, published: 0, queued_alerts: 0, dropped_alerts: 0 },
  disclosure: ['Each adopted router\'s name and status.', 'No client MAC address, client name or address is ever sent.'],
  caveats: ['Nothing is sent until you turn publishing on.'], default_topic_prefix: 'oonfeewrt',
  discovery: { enabled: false, prefix: 'homeassistant', default_prefix: 'homeassistant', topic: 'homeassistant/device/+/config', retained_prefix: '',
    disclosure: ['One kept message per adopted router, keyed by a fixed identifier.'], caveats: ['Any Home Assistant on the broker adds these devices.'] },
}

describe('MQTT publishing', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.mqtt.mockResolvedValue(saved)
    mocks.reauthenticate.mockResolvedValue({})
  })

  it('is not loaded for anyone but the Owner', () => {
    render(<MQTTPublish session={{ role: 'admin' } as SessionInfo} />)
    expect(screen.getByText('Only the Owner can see and change MQTT publishing.')).toBeTruthy()
    expect(mocks.mqtt).not.toHaveBeenCalled()
  })

  it('says what the broker receives and turns publishing on only after the password is confirmed', async () => {
    mocks.setMqttEnabled.mockResolvedValue({ ...saved, enabled: true, changed: true })
    render(<MQTTPublish session={owner} />)
    await screen.findByText('No client MAC address, client name or address is ever sent.')
    expect(screen.getByText('Off (default): no state or alert is sent')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Turn publishing on' }))
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn publishing on' }))
    await waitFor(() => expect(mocks.setMqttEnabled).toHaveBeenCalledWith(true, 4))
    expect(mocks.reauthenticate).toHaveBeenCalledWith('fixture-reauth')
    expect(mocks.reauthenticate.mock.invocationCallOrder[0]).toBeLessThan(mocks.setMqttEnabled.mock.invocationCallOrder[0])
  })

  it('does not change anything when the password is refused', async () => {
    mocks.reauthenticate.mockRejectedValue(new errors.ApiError(401, 'Password not accepted', { code: 'incorrect_password' }))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Turn publishing on' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn publishing on' }))
    await screen.findByText('Password not accepted')
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(screen.getByLabelText('Your controller password'))
    expect(screen.getByLabelText('Your controller password').getAttribute('aria-invalid')).toBe('true')
  })

  it('does not call a password wrong when the server was only too busy to check it', async () => {
    mocks.reauthenticate.mockRejectedValue(new errors.ApiError(503, 'busy; try again shortly', { code: 'password_hash_capacity' }))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Turn publishing on' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn publishing on' }))
    await screen.findByText('busy; try again shortly')
    expect(screen.getByLabelText('Your controller password').getAttribute('aria-invalid')).toBeNull()
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
  })

  it('keeps a replacement broker password through a refused controller password, so the retry cannot save it empty', async () => {
    mocks.reauthenticate.mockRejectedValueOnce(new errors.ApiError(401, 'Password not accepted', { code: 'incorrect_password' }))
    mocks.saveMqtt.mockResolvedValue({ ...saved, changed: true })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit broker' }))
    fireEvent.click(screen.getByLabelText('Replace the saved broker password'))
    fireEvent.change(screen.getByLabelText('Broker password (optional)'), { target: { value: 'new-broker-pass' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save broker' }))
    await screen.findByText('Password not accepted')
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save broker' }))
    await waitFor(() => expect(mocks.saveMqtt).toHaveBeenCalledWith(expect.objectContaining({ password: 'new-broker-pass' })))
  })

  it('opens a form at its first field and Cancel returns to the button that opened it', async () => {
    render(<MQTTPublish session={owner} />)
    const edit = await screen.findByRole('button', { name: 'Edit broker' })
    edit.focus()
    fireEvent.click(edit)
    expect(document.activeElement).toBe(screen.getByLabelText('Broker host name or IP address'))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Edit broker' }))
  })

  it('keeps the saved broker password unless the Owner replaces it, and names the form it was opened from', async () => {
    mocks.saveMqtt.mockResolvedValue({ ...saved, changed: true })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit broker' }))
    fireEvent.change(screen.getByLabelText('Topic prefix'), { target: { value: 'home/net' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save broker' }))
    await waitFor(() => expect(mocks.saveMqtt).toHaveBeenCalledWith({ host: 'mqtt.home.example', port: 8883, tls: true,
      tls_fingerprint: '', username: 'publisher', topic_prefix: 'home/net', expected_revision: 4 }))
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
  })

  it('drops an outdated form and shows what is saved now when the server refuses it as stale', async () => {
    mocks.saveMqtt.mockRejectedValue(new errors.ApiError(409, 'the MQTT settings changed since this form was opened; nothing was saved', { code: 'stale' }))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Edit broker' }))
    mocks.mqtt.mockResolvedValue({ ...saved, enabled: true, revision: 5, changed_at: 160 })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save broker' }))
    await screen.findByText('the MQTT settings changed since this form was opened; nothing was saved')
    expect(screen.queryByLabelText('Broker host name or IP address')).toBeNull()
    await screen.findByRole('button', { name: 'Turn publishing off' })
    expect(mocks.mqtt).toHaveBeenCalledTimes(2)
  })

  it('tells the Owner a test while off sends nothing', async () => {
    mocks.testMqtt.mockResolvedValue({ state: 'connected', checked_at: 200 })
    render(<MQTTPublish session={owner} />)
    await screen.findByText('Publishing is off, so Test connection only connects and disconnects: it sends no message.')
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }))
    await screen.findByText('Broker login succeeded. No MQTT message was published.')
    expect(mocks.testMqtt).toHaveBeenCalledWith(4)
  })

  it('shows what is saved now when a test is refused as stale', async () => {
    mocks.testMqtt.mockRejectedValue(new errors.ApiError(409, 'the MQTT settings changed since this form was opened; nothing was tested', { code: 'stale' }))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Test connection' }))
    mocks.mqtt.mockResolvedValue({ ...saved, host: 'other.home.example', revision: 5 })
    await screen.findByText('the MQTT settings changed since this form was opened; nothing was tested')
    await screen.findByText('other.home.example:8883 over TLS')
  })

  it('turns discovery on only after the password is confirmed, keeping the saved prefix and the revision the form was opened at', async () => {
    mocks.setMqttDiscovery.mockResolvedValue({ ...saved, revision: 5, discovery: { ...saved.discovery, enabled: true }, changed: true })
    render(<MQTTPublish session={owner} />)
    await screen.findByText('Off (default): nothing is announced to Home Assistant')
    fireEvent.click(screen.getByRole('button', { name: 'Turn discovery on' }))
    expect(screen.getByText(/nothing is sent while publishing is off/)).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn discovery on' }))
    await waitFor(() => expect(mocks.setMqttDiscovery).toHaveBeenCalledWith(true, 'homeassistant', 4))
    expect(mocks.reauthenticate.mock.invocationCallOrder[0]).toBeLessThan(mocks.setMqttDiscovery.mock.invocationCallOrder[0])
    await screen.findByText('On, but publishing is off: nothing is sent until publishing is on')
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Turn discovery off' }))
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
  })

  it('changes the discovery prefix without turning discovery on', async () => {
    mocks.setMqttDiscovery.mockResolvedValue({ ...saved, revision: 5, discovery: { ...saved.discovery, prefix: 'ha', topic: 'ha/device/+/config' }, changed: true })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change discovery prefix' }))
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'ha' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save discovery prefix' }))
    await waitFor(() => expect(mocks.setMqttDiscovery).toHaveBeenCalledWith(false, 'ha', 4))
    // The next step is the discovery switch, so the keyboard lands on the first discovery button.
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Turn discovery on' })))
  })

  it('refuses a malformed discovery prefix beside the field, before the password is spent', async () => {
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change discovery prefix' }))
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'home/+' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save discovery prefix' }))
    const field = screen.getByLabelText('Discovery prefix')
    expect(document.activeElement).toBe(field)
    expect(field.getAttribute('aria-invalid')).toBe('true')
    expect(field.getAttribute('aria-describedby')?.split(' ').map((id) => document.getElementById(id)?.getAttribute('role'))).toContain('alert')
    expect(mocks.reauthenticate).not.toHaveBeenCalled()
    expect(mocks.setMqttDiscovery).not.toHaveBeenCalled()
  })

  it('takes the keyboard to the prefix, not the password, when the server refuses the prefix', async () => {
    mocks.setMqttDiscovery.mockRejectedValue(new errors.ApiError(400, 'the discovery prefix is not allowed'))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change discovery prefix' }))
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'ha' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save discovery prefix' }))
    await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Discovery prefix')))
    expect(screen.getByLabelText('Discovery prefix').getAttribute('aria-invalid')).toBe('true')
    expect(screen.getByLabelText('Your controller password').getAttribute('aria-invalid')).toBeNull()
  })

  it('does not promise a send while publishing is off, and says what turning publishing on adds with discovery on', async () => {
    mocks.mqtt.mockResolvedValue({ ...saved, discovery: { ...saved.discovery, enabled: true } })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change discovery prefix' }))
    const consequence = () => document.getElementById(screen.getByLabelText('Your controller password').getAttribute('aria-describedby') ?? '')?.textContent ?? ''
    expect(consequence()).toMatch(/^This is the saved prefix/)
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'ha' } })
    expect(consequence()).toMatch(/^Nothing is sent now, because publishing is off/)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Turn discovery off' }))
    expect(consequence()).not.toMatch(/still published/)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    fireEvent.click(screen.getByRole('button', { name: 'Turn publishing on' }))
    expect(consequence()).toContain('homeassistant/device/+/config')
  })

  it('names the prefix the broker still holds, not the saved one, and warns on removal even with discovery off', async () => {
    // Paused, the prefix moved from "a" to "b": the broker still holds what was announced under "a".
    mocks.mqtt.mockResolvedValue({ ...saved, discovery: { ...saved.discovery, enabled: true, prefix: 'b', retained_prefix: 'a' } })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Change discovery prefix' }))
    const consequence = () => document.getElementById(screen.getByLabelText('Your controller password').getAttribute('aria-describedby') ?? '')?.textContent ?? ''
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'c' } })
    expect(consequence()).toContain('clears the discovery messages still kept under "a" and announces under "c"')
    // Back to the prefix the broker still holds: nothing to clear first, announced again there.
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'a' } })
    expect(consequence()).toMatch(/^Nothing is sent now, because publishing is off\. On the next successful connection, the controller announces again under "a"\./)
    // The saved prefix again: nothing changes, so no audit entry is promised.
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'b' } })
    expect(consequence()).not.toContain('audit log')
    fireEvent.change(screen.getByLabelText('Discovery prefix'), { target: { value: 'home/+' } })
    expect(consequence()).toMatch(/^This prefix can’t be saved\. Nothing changes until it is valid\./)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    cleanup()

    mocks.mqtt.mockResolvedValue({ ...saved, discovery: { ...saved.discovery, enabled: false, retained_prefix: 'a' } })
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Remove broker' }))
    expect(consequence()).toContain('Any discovery messages still on the broker also stay there until you clear them on the broker.')
  })

  it('shows a change refused after the password was accepted in the form, without marking the password wrong', async () => {
    mocks.setMqttEnabled.mockRejectedValue(new errors.ApiError(500, 'the MQTT setting could not be saved'))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Turn publishing on' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn publishing on' }))
    expect((await screen.findByRole('alert')).textContent).toBe('the MQTT setting could not be saved')
    const password = screen.getByLabelText('Your controller password')
    expect(password.getAttribute('aria-invalid')).toBeNull()
    expect(password.getAttribute('aria-describedby')?.split(' ').map((id) => document.getElementById(id)?.getAttribute('role'))).toContain('alert')
  })

  it('warns when the topic prefix would put the controller status on Home Assistant’s own status topic', async () => {
    mocks.mqtt.mockResolvedValue({ ...saved, topic_prefix: 'homeassistant' })
    render(<MQTTPublish session={owner} />)
    expect(await screen.findByText(/makes the controller’s status topic “homeassistant\/status”/)).toBeTruthy()
  })

  it('draws nothing for a quick first load, a placeholder after 150 ms, and "Still loading" after 10 s', async () => {
    vi.useFakeTimers()
    try {
      mocks.mqtt.mockReturnValue(new Promise(() => {}))
      render(<MQTTPublish session={owner} />)
      act(() => { vi.advanceTimersByTime(149) })
      expect(screen.queryByRole('status')).toBeNull()
      act(() => { vi.advanceTimersByTime(1) })
      expect(screen.getByRole('status').textContent).toBe('Loading the MQTT settings…')
      act(() => { vi.advanceTimersByTime(10_000) })
      expect(screen.getByRole('status').textContent).toBe('Still loading the MQTT settings…')
    } finally { vi.useRealTimers() }
  })

  it('says what failed on a load error, offers removal only for unreadable settings, and Retry loads again', async () => {
    mocks.mqtt.mockRejectedValueOnce(new errors.ApiError(500, 'database is locked'))
    render(<MQTTPublish session={owner} />)
    expect((await screen.findByRole('alert')).textContent).toContain('Couldn’t load the MQTT settings.database is locked')
    expect(screen.queryByRole('button', { name: 'Remove saved broker' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByText('mqtt.home.example:8883 over TLS')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('offers removal when the saved settings cannot be decrypted, and Cancel returns to that button', async () => {
    mocks.mqtt.mockRejectedValue(new errors.ApiError(503, 'the MQTT settings could not be decrypted'))
    render(<MQTTPublish session={owner} />)
    const remove = await screen.findByRole('button', { name: 'Remove saved broker' })
    remove.focus()
    fireEvent.click(remove)
    expect(screen.getByRole('heading', { name: 'Remove the saved broker?' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove saved broker' }))
  })
})
