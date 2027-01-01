import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { SNMPDevices, portLink, portPoE } from './SNMPDevices'
import { ApiError } from '../lib/api'
import type { SessionInfo } from '../lib/api'
import type { SNMPPort, SNMPTarget, SNMPTargets } from '../lib/snmp'

const mocks = vi.hoisted(() => ({ snmp: vi.fn(), addSnmp: vi.fn(), saveSnmp: vi.fn(), deleteSnmp: vi.fn(), reauthenticate: vi.fn() }))
vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), api: mocks }))

const port = (values: Partial<SNMPPort>): SNMPPort => ({ index: 1, name: 'Port 1', physical: true, admin: 'up', oper: 'up', speed_mbps: 1000, rx_bps: null, tx_bps: null,
  rx_errors: 0, tx_errors: 0, ...values })
const target = (values: Partial<SNMPTarget> = {}): SNMPTarget => ({ id: 4, name: 'Example switch', host: 'switch.example', port: 161, enabled: true, readable: true, revision: 3,
  changed_at: 1, changed_by: 'owner', state: 'ok', attempted_at: 2, reading: { read_at: 2, sys_name: 'sw', sys_descr: 'Example', uptime_s: 90, cpu_percent: null, memory_used_bytes: null,
    memory_total_bytes: null, poe_budget_w: 240, poe_used_w: 44, notes: [],
    ports: [port({ speed_mbps: 100, duplex: 'full', rx_bps: 1_000_000, tx_bps: 0, poe: { enabled: true, state: 'delivering', class: 4 } }),
      port({ index: 2, name: 'Port 2', oper: 'down', speed_mbps: null }), port({ index: 90, name: 'VLAN 1', physical: false, speed_mbps: null })] }, ...values })
const list = (...targets: SNMPTarget[]): SNMPTargets => ({ targets, max_targets: 16, interval_s: 60 })
const show = (role = 'owner') => render(<SNMPDevices session={{ role } as SessionInfo} />)

describe('SNMP devices', () => {
  beforeEach(() => { vi.clearAllMocks(); mocks.snmp.mockResolvedValue(list(target())); mocks.reauthenticate.mockResolvedValue({}) })

  it('shows ports with the negotiated speed, and unknown figures as unknown, not zero', async () => {
    show()
    const table = await screen.findByRole('region', { name: 'Ports of Example switch' })
    expect(screen.getByText('Monitored over SNMP, not adopted')).toBeTruthy()
    const [, one, two] = within(table).getAllByRole('row')
    expect(one.textContent).toMatch(/Port 1.*Up.*100.Mbps full.*1.*Mbps.*Powering, class 4/)
    expect(within(two).getAllByText('—').length).toBeGreaterThanOrEqual(4)
    expect(within(table).queryByText('VLAN 1')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Show 1 other interface' }))
    expect(within(table).getByText('VLAN 1')).toBeTruthy()
    // Processor and memory were not reported: no row claims a value.
    expect(screen.queryByText('Processor')).toBeNull()
  })
  it('says a kept reading is old while the device does not answer', async () => {
    mocks.snmp.mockResolvedValue(list(target({ state: 'failing', error: 'no SNMP answer' })))
    show('viewer')
    expect((await screen.findByRole('alert')).textContent).toBe('no SNMP answer')
    expect(screen.getByText(/old: the device is not answering now/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Edit|Remove|Add/ })).toBeNull()
  })
  it('adds a device only after reauthentication, and never shows the community', async () => {
    mocks.snmp.mockResolvedValue(list())
    mocks.addSnmp.mockResolvedValue(list(target({ state: 'waiting', reading: null })))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Add SNMP device' }))
    fireEvent.change(screen.getByLabelText('Device name'), { target: { value: 'Example switch' } })
    fireEvent.change(screen.getByLabelText('Address'), { target: { value: 'switch.example' } })
    const community = screen.getByLabelText('Read-only community')
    expect(community).toHaveProperty('type', 'password')
    fireEvent.change(community, { target: { value: 'fixture-community' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save device' }))
    await screen.findByText('Waiting for the first reading')
    expect(mocks.reauthenticate).toHaveBeenCalledWith('fixture-reauth')
    expect(mocks.addSnmp).toHaveBeenCalledWith({ name: 'Example switch', host: 'switch.example', port: 161, enabled: true, community: 'fixture-community' })
    expect(document.body.textContent).not.toContain('fixture-community')
  })
  it('keeps the saved community on a rename and asks for it when the address changes', async () => {
    mocks.saveSnmp.mockResolvedValue(list(target({ name: 'Renamed' })))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Edit Example switch' }))
    expect(screen.queryByLabelText('Read-only community')).toBeNull()
    fireEvent.change(screen.getByLabelText('Address'), { target: { value: 'other.example' } })
    expect(screen.getByLabelText('Read-only community')).toHaveProperty('required', true)
    fireEvent.change(screen.getByLabelText('Address'), { target: { value: 'switch.example' } })
    fireEvent.change(screen.getByLabelText('Device name'), { target: { value: 'Renamed' } })
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save device' }))
    await screen.findByRole('heading', { name: 'Renamed' })
    expect(mocks.saveSnmp).toHaveBeenCalledWith(4, 3, { name: 'Renamed', host: 'switch.example', port: 161, enabled: true })
  })
  it('closes a form that is out of date and shows the current devices', async () => {
    mocks.deleteSnmp.mockRejectedValue(new ApiError(409, 'changed since the form was opened'))
    show()
    fireEvent.click(await screen.findByRole('button', { name: 'Remove Example switch' }))
    fireEvent.change(screen.getByLabelText('Your controller password'), { target: { value: 'fixture-reauth' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm removal' }))
    await screen.findByText('changed since the form was opened')
    expect(mocks.deleteSnmp).toHaveBeenCalledWith(4, 3)
    expect(screen.queryByRole('button', { name: 'Confirm removal' })).toBeNull()
    await waitFor(() => expect(mocks.snmp).toHaveBeenCalledTimes(2))
  })
  it('names link and PoE states in words', () => {
    expect([portLink(port({})), portLink(port({ oper: 'down' })), portLink(port({ admin: 'down', oper: 'down' })), portLink(port({ oper: 'unknown' }))]).toEqual(['Up', 'Down', 'Turned off', 'Unknown'])
    const poe = (state: string, enabled: boolean | null = true) => portPoE(port({ poe: { enabled, state, class: null } }))
    expect([portPoE(port({})), poe('searching'), poe('delivering'), poe('fault'), poe('searching', false)]).toEqual(['—', 'No powered device', 'Powering', 'Fault', 'Off'])
  })
})
