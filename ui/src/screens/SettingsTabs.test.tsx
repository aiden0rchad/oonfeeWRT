import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SessionInfo } from '../lib/api'
import { Settings } from './Settings'

const mocks = vi.hoisted(() => ({
  site: vi.fn(),
  diagnostics: vi.fn(),
  backups: vi.fn(),
  firmware: vi.fn(),
  checkFirmware: vi.fn(),
  adguard: vi.fn(),
  checkAdguard: vi.fn(),
  checkWireGuard: vi.fn(),
  saveAdguard: vi.fn(),
  mqtt: vi.fn(),
  lastNeighbours: vi.fn(),
  meshHealth: vi.fn(),
  roamingStatus: vi.fn(),
  accounts: vi.fn(),
  speedTests: vi.fn(),
  setInternetPlan: vi.fn(),
}))

vi.mock('../lib/api', async (importOriginal) => {
  const original = await importOriginal<typeof import('../lib/api')>()
  return { ...original, api: { ...original.api, ...mocks } }
})

const owner: SessionInfo = {
  admin_id: 1,
  username: 'owner',
  role: 'owner',
  role_label: 'Owner',
  csrf: 'token',
  reauthenticated_until: null,
}

describe('Settings sections', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.mqtt.mockReturnValue(new Promise(() => {}))
    mocks.site.mockResolvedValue({
      name: 'Default', uuid: 'site-uuid', wlans: [], meshes: [], uplinks: [], groups: [],
      networks: [], zones: [], problems: [], overrides: [], overridable: [], override_note: '',
    })
    mocks.lastNeighbours.mockResolvedValue({ ran: false })
    mocks.meshHealth.mockResolvedValue({ links: [], note: 'No configured mesh links.' })
    mocks.roamingStatus.mockResolvedValue({ ssids: [], skipped: [], note: '' })
    mocks.speedTests.mockResolvedValue({
      jobs: [], active: null,
      contracted_plan: { download_mbps: 500, upload_mbps: 50, updated_at: 1_788_000_000_000, updated_by: 'owner' },
    })
    mocks.firmware.mockResolvedValue({
      devices: [{
        device_id: 7, name: 'Gateway', status: 'online', management_mode: 'managed',
        identity: { board_name: 'vendor,board', release: 'OpenWrt 24.10.1' },
      }],
      checking: { note: 'Checks run only when requested.' },
      installation: { enabled: false, required_checks: ['Validate the image on the device.'] },
      agent: { note: 'No helper is installed automatically.', package_path: 'deploy/openwrt-agent' },
    })
    mocks.adguard.mockResolvedValue({
      configured: true, url: 'https://dns.example', username: 'service', has_password: true,
      tls_fingerprint: '', revision: 1,
    })
    mocks.diagnostics.mockResolvedValue({
      mode: 'stored', router_management_calls: false, router_changes: false,
      sections: [{ id: 'controller', label: 'Controller', description: 'Stored controller state.' }],
      excluded_secret_classes: ['passwords'],
      limits: {
        devices: 100, sources: 100, events: 1_000,
        controller_log_input_bytes: 1_000_000, controller_log_output_bytes: 250_000,
        archive_bytes: 10_000_000, history: 10, retention_seconds: 86_400,
        collection_timeout_seconds: 30,
      },
      controller_log: { available: true, gaps: [] }, jobs: [],
    })
    mocks.backups.mockResolvedValue({
      descriptor: {
        plan_id: 'controller-backup-export-v1', format: 'oonfeewrt-portable-backup',
        format_version: 1, file_extension: '.oowrtbak', snapshot: 'Online snapshot.',
        encryption: 'Encrypted artifact.', includes: ['one', 'two', 'three'],
        excludes: ['one', 'two', 'three'],
      },
      disclosure: {
        router_management_calls: false, router_changes: false, automatic_router_apply: false,
        separate_export_passphrase: true, export_passphrase_recoverable: false, summary: 'Sensitive.',
      },
      limits: {
        history: 5, retention_seconds: 900, export_timeout_seconds: 1800,
        min_export_passphrase_characters: 16, max_export_passphrase_bytes: 4096,
      },
      jobs: [],
    })
  })

  const sectionNames = () => within(screen.getByRole('navigation', { name: 'Settings sections' }))
    .getAllByRole('link').map((link) => link.textContent)
  const current = () => within(screen.getByRole('navigation', { name: 'Settings sections' }))
    .getByRole('link', { current: 'page' }).textContent

  it('keeps Site first and separates controller settings under their own heading', async () => {
    render(<Settings devices={[]} devicesLoaded={false} session={owner} />)

    expect(current()).toBe('Site')
    expect(sectionNames()).toEqual([
      'Site', 'Networks', 'Wireless', 'Access point groups', 'Integrations', 'Firmware',
      'Updates', 'Diagnostics', 'Backup and restore', 'Accounts', 'API tokens',
    ])
    expect(screen.getByText('Controller')).toBeTruthy()

    fireEvent.click(screen.getByRole('link', { name: 'Updates' }))
    expect(current()).toBe('Updates')
    expect(screen.getByRole('region', { name: 'Updates' }).id).toBe('settings-panel-updates')
    expect(screen.getByText('Checking…')).toBeTruthy()
    fireEvent.click(screen.getByRole('link', { name: 'Firmware' }))
    await waitFor(() => expect(mocks.firmware).toHaveBeenCalledOnce())
    expect(screen.getByRole('region', { name: 'Firmware' }).id).toBe('settings-panel-firmware')
  })

  it('links every section to its own URL, so the browser can open it elsewhere', () => {
    render(<Settings devices={[]} devicesLoaded={false} session={owner} />)
    const hrefs = Object.fromEntries(
      within(screen.getByRole('navigation', { name: 'Settings sections' })).getAllByRole('link')
        .map((link) => [link.textContent, link.getAttribute('href')]),
    )
    expect(hrefs).toEqual({
      Site: '/settings',
      Networks: '/settings?section=networks',
      Wireless: '/settings?section=wireless',
      'Access point groups': '/settings?section=groups',
      Integrations: '/settings?section=integrations',
      Firmware: '/settings?section=firmware',
      Updates: '/settings?section=updates',
      Diagnostics: '/settings?section=diagnostics',
      'Backup and restore': '/settings?section=backups',
      Accounts: '/settings?section=accounts',
      'API tokens': '/settings?section=tokens',
    })
  })

  it('saves the internet plan with an emptied rate as null, which stops comparing that rate', async () => {
    mocks.setInternetPlan.mockResolvedValue({ download_mbps: 300, upload_mbps: null, updated_at: 1_788_000_100_000, updated_by: 'owner' })
    render(<Settings devices={[]} devicesLoaded session={owner} />)
    const download = await screen.findByLabelText('Download (Mbps), optional') as HTMLInputElement
    const upload = screen.getByLabelText('Upload (Mbps), optional') as HTMLInputElement
    expect([download.value, upload.value]).toEqual(['500', '50'])

    fireEvent.change(download, { target: { value: '300' } })
    fireEvent.change(upload, { target: { value: '' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save plan' }))

    await waitFor(() => expect(mocks.setInternetPlan).toHaveBeenCalledWith({ download_mbps: 300, upload_mbps: null }))
    expect(await screen.findByText('Saved. Results are compared with this plan from the next speed test on.')).toBeTruthy()
    expect([download.value, upload.value]).toEqual(['300', ''])
  })

  it('shows the internet plan read-only to an operator and offers no Save', async () => {
    render(<Settings devices={[]} devicesLoaded session={{ ...owner, role: 'operator', role_label: 'Operator' }} />)
    expect(await screen.findByText('500 Mbps')).toBeTruthy()
    expect(screen.getByText('50 Mbps')).toBeTruthy()
    // Editing guidance is for those who can edit.
    expect(screen.queryByText(/Leave either rate blank/)).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save plan' })).toBeNull()
    expect(mocks.setInternetPlan).not.toHaveBeenCalled()
  })

  it('shows Diagnostics to administrators while hiding owner-only backups', async () => {
    render(<Settings
      devices={[]}
      devicesLoaded={false}
      session={{ ...owner, role: 'admin', role_label: 'Administrator' }}
    />)

    expect(sectionNames()).toContain('Diagnostics')
    expect(sectionNames()).not.toContain('Backup and restore')
    expect(sectionNames()).not.toContain('Accounts')
  })

  it('opens Accounts for an owner on the standard table; an administrator\'s deep link lands on Site and asks the controller for nothing', async () => {
    mocks.accounts.mockResolvedValue({
      accounts: [{ id: 1, username: 'owner', role: 'owner', role_label: 'Owner', enabled: true, created_at: 1, last_login_at: 2, active_session_count: 1 }],
      roles: [],
    })
    const view = render(<Settings devices={[]} devicesLoaded={false} session={owner} initialTab="accounts" />)
    expect(current()).toBe('Accounts')
    expect(await screen.findByRole('table', { name: 'Controller accounts' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Accounts · 1' })).toBeTruthy()
    expect(mocks.accounts).toHaveBeenCalledOnce()
    view.unmount()

    mocks.accounts.mockClear()
    render(<Settings devices={[]} devicesLoaded={false} session={{ ...owner, role: 'admin', role_label: 'Administrator' }} initialTab="accounts" />)
    expect(current()).toBe('Site')
    expect(screen.queryByRole('table', { name: 'Controller accounts' })).toBeNull()
    expect(mocks.accounts).not.toHaveBeenCalled()
  })

  it('hides Diagnostics from operators without treating visibility as authorization', async () => {
    render(<Settings
      devices={[]}
      devicesLoaded={false}
      session={{ ...owner, role: 'operator', role_label: 'Operator' }}
    />)

    expect(sectionNames()).toEqual([
      'Site', 'Networks', 'Wireless', 'Access point groups', 'Integrations', 'Firmware', 'Updates',
    ])
  })

  it('returns to Site when an active privileged section is no longer available', async () => {
    const onTabChange = vi.fn()
    const view = render(<Settings devices={[]} devicesLoaded={false} session={owner} onTabChange={onTabChange} />)
    fireEvent.click(screen.getByRole('link', { name: 'Diagnostics' }))
    await waitFor(() => expect(mocks.diagnostics).toHaveBeenCalledOnce())

    view.rerender(<Settings devices={[]} devicesLoaded={false} session={{ ...owner, role: 'viewer' }} onTabChange={onTabChange} />)

    expect(sectionNames()).not.toContain('Backup and restore')
    expect(sectionNames()).not.toContain('Diagnostics')
    expect(current()).toBe('Site')
    expect(screen.getByRole('region', { name: 'Site' }).id).toBe('settings-panel-network')
    expect(onTabChange).toHaveBeenLastCalledWith('network', 'replace')
  })

  it('opens embedded Firmware directly without loading network settings or checking the catalogue', async () => {
    render(<Settings devices={[]} devicesLoaded={false} session={owner} initialTab="firmware" />)

    await screen.findAllByText('Gateway')
    expect(screen.queryAllByRole('heading', { level: 1 })).toHaveLength(0) // the shell owns the page's h1
    expect(current()).toBe('Firmware')
    expect(screen.getByRole('button', { name: 'Refresh inventory' })).toBeTruthy()
    expect(mocks.site).not.toHaveBeenCalled()
    expect(mocks.checkFirmware).not.toHaveBeenCalled()
    expect(mocks.adguard).not.toHaveBeenCalled()
  })

  it('follows routed section changes and loads only saved integration configuration', async () => {
    const onTabChange = vi.fn()
    const view = render(<Settings devices={[]} session={owner} initialTab="firmware" onTabChange={onTabChange} />)
    await screen.findAllByText('Gateway')

    view.rerender(<Settings devices={[]} session={owner} initialTab="integrations" onTabChange={onTabChange} />)

    await screen.findByText('https://dns.example')
    expect(screen.queryAllByRole('heading', { level: 1 })).toHaveLength(0) // the shell owns the page's h1
    expect(screen.getByRole('region', { name: 'Integrations' }).id).toBe('settings-panel-integrations')
    expect(mocks.site).not.toHaveBeenCalled()
    expect(mocks.checkAdguard).not.toHaveBeenCalled()
    expect(mocks.checkWireGuard).not.toHaveBeenCalled()
    expect(mocks.saveAdguard).not.toHaveBeenCalled()
    expect(onTabChange).not.toHaveBeenCalled()
  })

  it('opens Updates for every signed-in role without depending on device inventory', () => {
    render(<Settings
      devices={[]}
      devicesLoaded={false}
      devicesError="inventory offline"
      session={{ ...owner, role: 'viewer', role_label: 'Read-only' }}
      initialTab="updates"
      updateStatus={{
        install_kind: 'unknown', state: 'unknown', current_version: 'dev', update_available: false,
        message: 'Development build; no release request was made.',
      }}
    />)

    expect(current()).toBe('Updates')
    expect(screen.getByText("Can't tell which version this is")).toBeTruthy()
    expect(screen.queryByText(/Device inventory is unavailable/)).toBeNull()
    expect(mocks.site).not.toHaveBeenCalled()
    expect(mocks.firmware).not.toHaveBeenCalled()
  })

  it('retains viewer restrictions inside Firmware and Integrations', async () => {
    const viewer: SessionInfo = { ...owner, role: 'viewer', role_label: 'Read-only' }
    const view = render(<Settings devices={[]} session={viewer} initialTab="firmware" />)
    await screen.findAllByText('Gateway')
    expect(screen.queryByRole('button', { name: 'Check OpenWrt catalogue' })).toBeNull()

    view.rerender(<Settings devices={[]} session={viewer} initialTab="integrations" />)
    await screen.findByText('https://dns.example')
    for (const name of ['Edit connection', 'Check AdGuard', 'Check WireGuard']) {
      expect(screen.queryByRole('button', { name })).toBeNull()
    }
  })

  it('announces selected sections through the routing callback', async () => {
    const onTabChange = vi.fn()
    render(<Settings devices={[]} devicesLoaded={false} session={{ ...owner, role: 'admin' }} onTabChange={onTabChange} />)
    fireEvent.click(screen.getByRole('link', { name: 'Integrations' }))
    await screen.findByText('https://dns.example')
    expect(onTabChange).toHaveBeenLastCalledWith('integrations')

    fireEvent.click(screen.getByRole('link', { name: 'Site' }))
    expect(onTabChange).toHaveBeenLastCalledWith('network')
    expect(current()).toBe('Site')
  })

  it('leaves a modified click on a section link to the browser', () => {
    const onTabChange = vi.fn()
    render(<Settings devices={[]} devicesLoaded={false} session={owner} onTabChange={onTabChange} />)
    fireEvent.click(screen.getByRole('link', { name: 'Firmware' }), { ctrlKey: true })
    expect(onTabChange).not.toHaveBeenCalled()
    expect(current()).toBe('Site')
  })

  it('never mounts an unauthorized privileged deep link', async () => {
    const onTabChange = vi.fn()
    render(<Settings devices={[]} devicesLoaded={false} session={{ ...owner, role: 'viewer' }} initialTab="backups" onTabChange={onTabChange} />)

    expect(screen.getByRole('region', { name: 'Site' }).id).toBe('settings-panel-network')
    await waitFor(() => expect(onTabChange).toHaveBeenCalledWith('network', 'replace'))
    expect(mocks.backups).not.toHaveBeenCalled()
    expect(mocks.diagnostics).not.toHaveBeenCalled()
  })

  describe('search', () => {
    it('finds a section and a control from a static index, without asking the server', async () => {
      const onTabChange = vi.fn()
      render(<Settings devices={[]} devicesLoaded={false} session={owner} onTabChange={onTabChange} />)
      const search = screen.getByRole('searchbox', { name: 'Search settings' })

      fireEvent.change(search, { target: { value: 'passphrase' } })
      const results = within(screen.getByRole('list', { name: 'Search results' }))
      expect(results.getByRole('button', { name: /Wireless passphrase/ })).toBeTruthy()
      fireEvent.click(results.getByRole('button', { name: /Wireless passphrase/ }))
      expect(onTabChange).toHaveBeenLastCalledWith('wireless')
      expect((search as HTMLInputElement).value).toBe('')
      expect(mocks.site).not.toHaveBeenCalled()
    })

    it('offers only the sections this role can open, and says when nothing matches', () => {
      render(<Settings devices={[]} devicesLoaded={false} session={{ ...owner, role: 'viewer' }} />)
      const search = screen.getByRole('searchbox', { name: 'Search settings' })

      fireEvent.change(search, { target: { value: 'restore' } })
      expect(screen.queryByRole('button', { name: /Restore the controller/ })).toBeNull()
      expect(screen.getByText('No setting matches “restore”.')).toBeTruthy()
    })

    it('goes to the first result on Enter and clears on Escape', () => {
      const onTabChange = vi.fn()
      render(<Settings devices={[]} devicesLoaded={false} session={owner} onTabChange={onTabChange} />)
      const search = screen.getByRole('searchbox', { name: 'Search settings' })

      fireEvent.change(search, { target: { value: 'vlan' } })
      fireEvent.keyDown(search, { key: 'Enter' })
      expect(onTabChange).toHaveBeenLastCalledWith('networks')

      fireEvent.change(search, { target: { value: 'mesh' } })
      fireEvent.keyDown(search, { key: 'Escape' })
      expect((search as HTMLInputElement).value).toBe('')
    })

    it('marks the control it found for two seconds, then removes the mark', async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true })
      try {
        render(<Settings devices={[]} session={owner} initialTab="wireless" initialAnchor="wlan-list" />)
        const target = await waitFor(() => {
          const found = document.querySelector('[data-setting="wlan-list"]')
          if (!found) throw new Error('not drawn yet')
          return found
        })
        await waitFor(() => expect(target.getAttribute('data-highlight')).toBe('true'))
        await act(async () => { vi.advanceTimersByTime(2100) })
        expect(target.getAttribute('data-highlight')).toBeNull()
      } finally {
        vi.useRealTimers()
      }
    })
  })
})
