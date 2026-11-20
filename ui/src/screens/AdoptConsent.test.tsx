import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { Adopt } from './Adopt'

const api = vi.hoisted(() => ({
  devices: vi.fn(),
  scanPlan: vi.fn(),
  scan: vi.fn(),
  inspectDevice: vi.fn(),
  adopt: vi.fn(),
}))

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  api,
}))

/**
 * Phase 3f moved adoption into a sheet and rebuilt its form. The consent did not change: these are the words of the
 * previous screen, character for character, and the conditions that unlock Adopt. They are pinned here so that a
 * later restyle cannot reword them or move them away from the checkbox they govern.
 */
const CONSENT_LABEL = 'Install the oonfeeWRT controller access payload?'
const CONSENT_SUMMARY = 'Adds a dedicated login and permissions file—no packages or firmware. Network changes still require Preview and Apply.'
const DETAILS_INTRO = 'Adoption adds one scoped rpcd ACL file and login. It installs no package, binary, daemon, service, or firmware. Leaving this acknowledgement unchecked or cancelling leaves the router unchanged and keeps Adopt unavailable.'
const EXACT_CHANGES = [
  'Writes /usr/share/rpcd/acl.d/oonfeewrt.json and creates the scoped rpcd.oonfeewrt login.',
  'Registers the ACL in /etc/sysupgrade.conf so firmware upgrades that keep settings preserve controller access.',
  'Grants read access for supported inventory, topology, radio/scan, OpenWrt log, and fixed-target 1.1.1.1 ICMP observations.',
  'Grants writes only for controller-owned network, wireless, firewall, and DHCP sections after a separate Preview and acknowledged Apply.',
  'Allows runtime 802.11k neighbour-list updates on managed WLANs that request them. It cannot disconnect or steer clients.',
  'Adoption itself does not change network, WLAN, firewall, or DHCP settings. Those changes require Preview and Apply later.',
]
const ROLLBACK = 'Rollback asks for the device administrator login again, removes only this ACL file and scoped login, and leaves controller-managed network configuration for a separately reviewed rollback.'
const CONNECT_TEXT = 'Enter the OpenWrt device address and its existing administrator login. The controller uses these credentials only for inspection and this adoption attempt; it never stores them.'
const KEY_TEXT = 'The ubus sign-in still uses the password; the SSH key does not replace it. Leave the key blank when Dropbear accepts password authentication, including a passwordless lab router. Supply it when SSH password authentication is disabled. The key is used only for the one-time SSH bootstrap. Neither credential is stored.'
const MANAGED = 'Include this device in the site model and allow separately reviewed Preview and Apply operations to configure it.'
const MONITOR = 'Collect health, inventory and topology evidence, but never include this device in desired-state Preview or Apply.'
const INSPECT_NOTE = 'Recommended before adoption. Uses read-only ubus calls and creates no account or configuration on the router.'
const NO_CONSENT_ERROR = 'Confirm the required, opt-in oonfeeWRT controller capability installation before adopting this device.'
const SCAN_SAFETY = 'No password is sent and no session is created.'
const SCAN_FULL = 'Probes each address for an OpenWrt management endpoint. No password is sent and no session is created — the check is a single unauthenticated request that asks the device what it can do, which stock OpenWrt answers to anyone who can reach it.'

const text = (element: Element | null) => (element?.textContent ?? '').replace(/\s+/g, ' ').trim()

describe('adoption consent (unchanged by the sheet)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.devices.mockResolvedValue({ devices: [] })
    api.scanPlan.mockResolvedValue({ networks: ['192.0.2.0/24'], hosts: 254 })
    api.adopt.mockResolvedValue({
      device_id: 7, mac: 'aa:bb:cc:dd:ee:07', name: 'bench-ap', model: 'OpenWrt bench', class: 'C', firmware: 'OpenWrt',
      features: [], unobservable: [], notes: [],
    })
  })

  it('keeps every consent text, verbatim, in the same place: the checkbox, its summary, the details beside them', async () => {
    render(<Adopt onAdopted={vi.fn()} />)
    await screen.findByText(/Will probe/)
    const group = screen.getByRole('group', { name: 'Controller access' })
    const checkbox = within(group).getByRole('checkbox')
    expect(text(checkbox.closest('label'))).toBe(CONSENT_LABEL)
    expect(checkbox.getAttribute('aria-describedby')).toBe('adopt-access-summary')
    expect(text(document.getElementById('adopt-access-summary'))).toBe(CONSENT_SUMMARY)
    // The summary is visible beside the control; the details are one disclosure away, in the same group, closed by default.
    const details = group.querySelector('details') as HTMLDetailsElement
    expect(details.open).toBe(false)
    expect(text(details.querySelector('summary'))).toBe('View access details')
    expect(details.contains(checkbox)).toBe(false)
    const paragraphs = Array.from(details.querySelectorAll('.adopt-consent-detail-body > p')).map(text)
    expect(paragraphs).toEqual([DETAILS_INTRO, ROLLBACK])
    expect(within(details).getByText('Exact adoption changes').tagName).toBe('STRONG')
    expect(Array.from(details.querySelectorAll('li')).map(text)).toEqual(EXACT_CHANGES)
  })

  it('keeps the wording of the fields and choices the consent depends on', async () => {
    render(<Adopt onAdopted={vi.fn()} />)
    await screen.findByText(/Will probe/)
    const sheet = screen.getByRole('dialog', { name: 'Adopt a device' })
    const all = text(sheet)
    for (const sentence of [CONNECT_TEXT, KEY_TEXT, MANAGED, MONITOR, INSPECT_NOTE]) expect(all).toContain(sentence)
    // The scan's safety claim is visible beside the Scan button; the full explanation is one disclosure away.
    expect(text(document.getElementById('adopt-scan-note'))).toBe(SCAN_SAFETY)
    const scanDisclosure = screen.getByText('What does a scan do?').closest('details') as HTMLDetailsElement
    expect(scanDisclosure.open).toBe(false)
    expect(text(scanDisclosure.querySelector('.settings-disclosure-body'))).toBe(SCAN_FULL)
  })

  it('does not adopt, and sends nothing, until the box is checked; then sends acknowledge_router_changes: true', async () => {
    render(<Adopt onAdopted={vi.fn()} />)
    await screen.findByText(/Will probe/)
    fireEvent.change(screen.getByLabelText('Address'), { target: { value: '192.0.2.7' } })
    fireEvent.change(screen.getByLabelText('Device password (for ubus)'), { target: { value: 'router-password' } })
    const adopt = screen.getByRole('button', { name: 'Adopt' }) as HTMLButtonElement
    expect(adopt.disabled).toBe(true)
    // The reason is one line beside the button; submitting anyway (Enter in a field) still says what the old screen said.
    expect(text(document.getElementById('adopt-submit-reason'))).toBe('Confirm the controller access above first.')
    fireEvent.submit(adopt.closest('form')!)
    expect(await screen.findByText(NO_CONSENT_ERROR)).toBeTruthy()
    expect(api.adopt).not.toHaveBeenCalled()

    const consent = screen.getByRole('checkbox', { name: /Install the oonfeeWRT controller access payload/ }) as HTMLInputElement
    fireEvent.click(consent)
    expect(adopt.disabled).toBe(false)
    expect(document.getElementById('adopt-submit-reason')).toBeNull()
    fireEvent.click(adopt)
    await waitFor(() => expect(api.adopt).toHaveBeenCalledTimes(1))
    expect(api.adopt.mock.calls[0][0]).toMatchObject({ host: '192.0.2.7', acknowledge_router_changes: true })
  })

  it('takes the consent back whenever the target or the way in changes', async () => {
    render(<Adopt onAdopted={vi.fn()} />)
    await screen.findByText(/Will probe/)
    const consent = screen.getByRole('checkbox', { name: /Install the oonfeeWRT controller access payload/ }) as HTMLInputElement
    const check = () => { if (!consent.checked) fireEvent.click(consent); expect(consent.checked).toBe(true) }
    check(); fireEvent.change(screen.getByLabelText('Address'), { target: { value: '192.0.2.8' } }); expect(consent.checked).toBe(false)
    check(); fireEvent.click(screen.getByRole('radio', { name: 'https' })); expect(consent.checked).toBe(false)
    check(); fireEvent.change(screen.getByLabelText('Management port (optional)'), { target: { value: '8443' } }); expect(consent.checked).toBe(false)
  })

  it('never closes while the adoption request is running, so its result cannot be lost', async () => {
    let finish!: (value: unknown) => void
    api.adopt.mockReturnValue(new Promise((resolve) => { finish = resolve }))
    const onClose = vi.fn()
    render(<Adopt onAdopted={vi.fn()} onClose={onClose} />)
    await screen.findByText(/Will probe/)
    fireEvent.change(screen.getByLabelText('Address'), { target: { value: '192.0.2.7' } })
    fireEvent.click(screen.getByRole('checkbox', { name: /Install the oonfeeWRT controller access payload/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Adopt' }))
    await screen.findByRole('button', { name: 'Probing and adopting…' })
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Close' }).getAttribute('aria-disabled')).toBe('true')
    finish({ device_id: 7, mac: 'aa', name: 'bench-ap', model: 'm', class: 'C', firmware: 'f', features: [], unobservable: [], notes: [] })
    await screen.findByText(/is now managed/)
    fireEvent.click(screen.getByRole('button', { name: 'Done' }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('closes with Escape and the close button when nothing is running', async () => {
    const onClose = vi.fn()
    render(<Adopt onAdopted={vi.fn()} onClose={onClose} />)
    await screen.findByText(/Will probe/)
    fireEvent.keyDown(window, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(onClose).toHaveBeenCalledTimes(2)
  })
})
