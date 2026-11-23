import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { MQTTPublish } from './MQTTPublish'
import type { SessionInfo } from '../lib/api'
import type { MQTTSetting } from '../lib/integrations'

const mocks = vi.hoisted(() => ({ mqtt: vi.fn(), saveMqtt: vi.fn(), deleteMqtt: vi.fn(), setMqttEnabled: vi.fn(), testMqtt: vi.fn(), reauthenticate: vi.fn() }))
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
  caveat: 'Nothing is sent until you turn publishing on.', default_topic_prefix: 'oonfeewrt',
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
    mocks.reauthenticate.mockRejectedValue(new Error('Password not accepted'))
    render(<MQTTPublish session={owner} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Turn publishing on' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm: turn publishing on' }))
    await screen.findByText('Password not accepted')
    expect(mocks.setMqttEnabled).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(screen.getByLabelText('Your controller password'))
  })

  it('keeps a replacement broker password through a refused controller password, so the retry cannot save it empty', async () => {
    mocks.reauthenticate.mockRejectedValueOnce(new Error('Password not accepted'))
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
})
