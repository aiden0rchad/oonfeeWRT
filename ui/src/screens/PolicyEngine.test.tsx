import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'

const api = {
  site: vi.fn(),
  saveZonePolicy: vi.fn(),
  resetZonePolicy: vi.fn(),
  policies: vi.fn(),
  savePolicy: vi.fn(),
  deletePolicy: vi.fn(),
  savePolicySet: vi.fn(),
  deletePolicySet: vi.fn(),
  clients: vi.fn(),
  saveClientPolicy: vi.fn(),
  compilePolicyObjects: vi.fn(),
}

vi.mock('../lib/api', () => ({ api }))

const { PolicyEngine } = await import('./PolicyEngine')

function zone(name: string, forwardTo: string[], explicit = true) {
  return { name, forward_to: forwardTo, explicit }
}

function site(zones: ReturnType<typeof zone>[]) {
  return {
    name: 'Lab', uuid: '12345678-0000-0000-0000-000000000000',
    wlans: [], meshes: [], uplinks: [], groups: [], networks: [], zones,
    policy_sets: [],
    problems: [], overrides: [], overridable: [], override_note: '',
  }
}

beforeEach(() => {
  vi.clearAllMocks()
  window.history.replaceState(null, '', '/policy')
  api.policies.mockResolvedValue({ rows: [], capabilities: [] })
  api.clients.mockResolvedValue({
    clients: [], total: 0, limit: 5000, offset: 0,
    facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
  })
})

describe('Policy Engine', () => {
  it('shows the views as page tabs with their own URL, one tab stop, and arrow, Home and End movement', async () => {
    api.site.mockResolvedValue(site([zone('Office', ['wan'], false)]))
    render(<PolicyEngine />)

    expect(await screen.findByRole('table', { name: 'Zone policy matrix' })).toBeTruthy()
    expect(screen.queryAllByRole('heading', { level: 1 })).toHaveLength(0) // the shell owns the page's h1
    const objects = screen.getByRole('tab', { name: 'Objects' })
    const master = screen.getByRole('tab', { name: 'Master table' })
    const zones = screen.getByRole('tab', { name: 'Zone matrix' })
    expect(zones.getAttribute('aria-selected')).toBe('true')
    expect(zones.tabIndex).toBe(0)
    expect(objects.tabIndex).toBe(-1)
    expect(master.tabIndex).toBe(-1)
    expect(screen.getByRole('tabpanel').getAttribute('aria-labelledby')).toBe(zones.id)

    zones.focus()
    fireEvent.keyDown(zones, { key: 'ArrowRight' })
    expect(screen.getByRole('tab', { name: 'Objects' }).getAttribute('aria-selected')).toBe('true')
    expect(window.location.search).toBe('?tab=objects')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'Objects' })))

    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'End' })
    expect(screen.getByRole('tab', { name: 'Zone matrix' }).getAttribute('aria-selected')).toBe('true')
    expect(window.location.search).toBe('')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('tab', { name: 'Zone matrix' })))

    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Home' })
    expect(screen.getByRole('tab', { name: 'Objects' }).getAttribute('aria-selected')).toBe('true')
    fireEvent.keyDown(screen.getByRole('tab', { name: 'Objects' }), { key: 'ArrowLeft' })
    expect(screen.getByRole('tab', { name: 'Zone matrix' }).getAttribute('aria-selected')).toBe('true')

    fireEvent.click(screen.getByRole('tab', { name: 'Master table' }))
    expect(window.location.search).toBe('?tab=master')
    expect(await screen.findByRole('table', { name: 'Policy records' })).toBeTruthy()
  })

  it('opens the view named in the URL', async () => {
    window.history.replaceState(null, '', '/policy?tab=master')
    api.site.mockResolvedValue(site([zone('Office', ['wan'], false)]))
    render(<PolicyEngine />)
    expect((await screen.findByRole('tab', { name: 'Master table' })).getAttribute('aria-selected')).toBe('true')
    expect(screen.queryByRole('table', { name: 'Zone policy matrix' })).toBeNull()
  })

  it('renders asymmetric forwarding as allow-all in one direction and return-only in the other', async () => {
    api.site.mockResolvedValue(site([
      zone('Office', ['Guest']),
      zone('Guest', []),
    ]))
    const reviewChanges = vi.fn()
    render(<PolicyEngine onReviewChanges={reviewChanges} />)

    expect(await screen.findByRole('button', {
      name: 'Office to Guest: Allowed. Edit Office policy',
    })).toBeTruthy()
    const returnOnly = screen.getByRole('button', {
      name: 'Guest to Office: Return only. Edit Guest policy',
    })
    expect(returnOnly.textContent).toBe('Return only')
    // Only Blocked and Custom carry a state colour.
    expect(returnOnly.getAttribute('data-tone')).toBeNull()
    expect(screen.getByRole('button', { name: 'Guest to Internet / WAN: Blocked. Edit Guest policy' }).getAttribute('data-tone')).toBe('blocked')
    const diagonal = screen.getByLabelText('Office to Office: Same zone')
    expect(diagonal.closest('button')).toBeNull()
    expect(diagonal.getAttribute('title')).toMatch(/Not firewall-controlled/i)
    expect(screen.getByText(/No router changes until you Preview and Apply/i)).toBeTruthy()
    const review = screen.getByRole('button', { name: 'Review changes' })
    fireEvent.click(review)
    expect(reviewChanges).toHaveBeenCalledTimes(1)
    const why = screen.getByRole('button', { name: 'Why? About policy changes' })
    expect(why.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(why)
    expect(screen.getByText(/Forwarded firewall and NAT changes govern new flows; existing tracked sessions and NAT mappings may persist until conntrack expiry/i)).toBeTruthy()
  })

  it('reads Custom where explicit rules refine a zone pair, keeping the zone verdict in the cell name', async () => {
    api.site.mockResolvedValue({
      ...site([zone('Office', ['Guest', 'wan']), zone('Guest', [])]),
      policies: [
        { id: 'policy:1', record_id: 1, origin: 'manual', kind: 'firewall_rule', name: 'Printer', enabled: true,
          order: 1, order_scope: 'firewall', effective_scope: { source_zone: 'Guest', destination_zone: 'Office' },
          mutable: true, renderable: true, rule: {} },
        { id: 'policy:2', record_id: 2, origin: 'manual', kind: 'firewall_rule', name: 'Off rule', enabled: false,
          order: 2, order_scope: 'firewall', effective_scope: { source_zone: 'Office', destination_zone: 'Guest' },
          mutable: true, renderable: true, rule: {} },
      ],
    })
    render(<PolicyEngine />)
    const custom = await screen.findByRole('button', {
      name: 'Guest to Office: Custom (zone forwarding: Return only; 1 explicit rule in Master table). Edit Guest policy',
    })
    expect(custom.textContent).toBe('Custom')
    expect(custom.getAttribute('data-tone')).toBe('custom')
    // Sighted users get the zone-level state too.
    expect(custom.getAttribute('title')).toBe('Zone forwarding: Return only; 1 explicit rule in Master table')
    // A disabled rule refines nothing.
    expect(screen.getByRole('button', { name: 'Office to Guest: Allowed. Edit Office policy' })).toBeTruthy()
  })

  it('keeps an explicit empty forwarding list distinct from the legacy default', async () => {
    api.site.mockResolvedValue(site([zone('Guest', [])]))
    render(<PolicyEngine />)

    const outbound = await screen.findByRole('button', {
      name: 'Guest to Internet / WAN: Blocked. Edit Guest policy',
    })
    expect(screen.getByLabelText(
      'Internet / WAN to Guest: Blocked. Read only',
    )).toBeTruthy()
    fireEvent.click(outbound)
    const dialog = screen.getByRole('dialog', { name: 'Traffic from Guest' })
    expect((within(dialog).getByRole('checkbox', { name: 'Internet / WAN' }) as HTMLInputElement).checked).toBe(false)
    expect(within(dialog).getByRole('button', { name: 'Reset policy' })).toBeTruthy()
  })

  it('shows the effective legacy WAN default and does not offer a meaningless reset', async () => {
    api.site.mockResolvedValue(site([zone('Office', ['wan'], false)]))
    render(<PolicyEngine />)

    const outbound = await screen.findByRole('button', {
      name: 'Office to Internet / WAN: Allowed. Edit Office policy',
    })
    expect(screen.getByLabelText(
      'Internet / WAN to Office: Return only. Read only',
    )).toBeTruthy()
    expect(screen.getAllByText(/legacy default/i).length).toBeGreaterThan(0)
    fireEvent.click(outbound)
    const dialog = screen.getByRole('dialog', { name: 'Traffic from Office' })
    expect(within(dialog).queryByRole('button', { name: 'Reset policy' })).toBeNull()
    expect(within(dialog).getByText(/already uses the legacy default/i)).toBeTruthy()
  })

  it('keeps every WAN-source matrix cell read-only and points to explicit rules', async () => {
    api.site.mockResolvedValue(site([
      zone('Office', ['wan'], false),
      zone('Guest', []),
    ]))
    render(<PolicyEngine />)

    const inbound = await screen.findByLabelText(
      'Internet / WAN to Office: Return only. Read only',
    )
    expect(inbound.closest('button')).toBeNull()
    expect(inbound.getAttribute('title')).toMatch(/created as an explicit firewall rule or port forward/i)
    expect(screen.queryByRole('button', { name: /Edit Internet \/ WAN policy/i })).toBeNull()
    expect(screen.getByText(/Whole-zone forwarding only/i)).toBeTruthy()
    const why = screen.getByRole('button', { name: 'Why? About Zone matrix scope' })
    expect(why.getAttribute('aria-expanded')).toBe('false')
    fireEvent.click(why)
    expect(why.getAttribute('aria-expanded')).toBe('true')
    const scopeDetails = screen.getByRole('dialog', { name: 'Zone matrix scope' })
    expect(scopeDetails.textContent).toMatch(/Same-zone traffic is not controlled here/i)
    expect(scopeDetails.textContent).toMatch(
      /WAN-initiated allow rules, port forwards, per-client or per-port rules, application filtering, QoS, and DPI are not implemented by this Zone matrix editor/i,
    )
    expect(scopeDetails.textContent).toMatch(
      /explicit gateway policies it also reads active nftables transit hooks and reachable rules/i,
    )
    expect(scopeDetails.textContent).toMatch(
      /terse runtime view cannot prove include-file provenance or inspect set contents/i,
    )
    expect(scopeDetails.textContent).toMatch(
      /!fw4: attribution comments can be imitated by direct custom rules/i,
    )
  })

  it('saves the complete source forwarding list from the slide-over', async () => {
    api.site.mockResolvedValue(site([
      zone('Office', ['wan'], false),
      zone('Guest', []),
    ]))
    api.saveZonePolicy.mockResolvedValue(zone('Office', ['Guest', 'wan']))
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('button', {
      name: 'Office to Guest: Blocked. Edit Office policy',
    }))
    const dialog = screen.getByRole('dialog', { name: 'Traffic from Office' })
    expect((within(dialog).getByRole('checkbox', { name: 'Internet / WAN' }) as HTMLInputElement).checked).toBe(true)
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Guest' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save source policy' }))

    await waitFor(() => expect(api.saveZonePolicy).toHaveBeenCalledWith(
      'Office', ['Guest', 'wan'],
    ))
    expect(await screen.findByText(/Office policy saved as desired state/i)).toBeTruthy()
    expect(screen.getByText(/Preview and Apply are still required/i)).toBeTruthy()
  })

  it('warns that reset restores source-to-WAN, then renders the returned legacy state', async () => {
    api.site.mockResolvedValue(site([
      zone('Office', ['Guest']),
      zone('Guest', []),
    ]))
    api.resetZonePolicy.mockResolvedValue(zone('Office', ['wan'], false))
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('button', {
      name: 'Office to Internet / WAN: Blocked. Edit Office policy',
    }))
    const dialog = screen.getByRole('dialog', { name: 'Traffic from Office' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Reset policy' }))
    expect(within(dialog).getByText(/Office → Internet \/ WAN is allowed/i)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Restore legacy default' }))

    await waitFor(() => expect(api.resetZonePolicy).toHaveBeenCalledWith('Office'))
    expect(await screen.findByRole('button', {
      name: 'Office to Internet / WAN: Allowed. Edit Office policy',
    })).toBeTruthy()
  })

  it('shows load errors instead of an empty policy verdict', async () => {
    api.site.mockRejectedValue(new Error('controller unavailable'))
    render(<PolicyEngine />)

    expect((await screen.findByRole('alert')).textContent).toContain('controller unavailable')
    expect(screen.queryByRole('table', { name: 'Zone policy matrix' })).toBeNull()
  })

  it('surfaces site validation problems instead of presenting the matrix as deployable', async () => {
    const invalid = {
      ...site([zone('Office', ['wan'], false)]),
      problems: ['zone policy "Guest" is not an active managed zone'],
    }
    api.site.mockResolvedValue(invalid)
    render(<PolicyEngine />)

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('Preview and Apply will refuse it')
    expect(alert.textContent).toContain('zone policy "Guest" is not an active managed zone')
    expect(screen.getByRole('table', { name: 'Zone policy matrix' })).toBeTruthy()
  })

  it('keeps the editor and last effective matrix visible when save fails', async () => {
    api.site.mockResolvedValue(site([zone('Office', ['wan'], false)]))
    api.saveZonePolicy.mockRejectedValue(new Error('policy conflict'))
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('button', {
      name: 'Office to Internet / WAN: Allowed. Edit Office policy',
    }))
    const dialog = screen.getByRole('dialog', { name: 'Traffic from Office' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save source policy' }))

    expect((await within(dialog).findByRole('alert')).textContent).toContain('policy conflict')
    expect(screen.getByRole('table', { name: 'Zone policy matrix' })).toBeTruthy()
    expect(screen.getByRole('dialog', { name: 'Traffic from Office' })).toBeTruthy()
  })

  it('shows a unified gated master table and creates strict desired rules without claiming precedence', async () => {
    const master = {
      ...site([zone('Guest', [])]),
      networks: [{ id: 7, name: 'Guest', vlan: 20, cidr: '192.168.20.1/24', zone: 'Guest', enabled: true }],
      policies: [{
        id: 'policy:4', record_id: 4, origin: 'manual', kind: 'port_forward',
        name: 'Camera HTTPS', enabled: true, order: 200, order_scope: 'firewall',
        effective_scope: { source_zone: 'wan', destination_zone: 'Guest', destination_ip: '192.168.20.10' },
        mutable: true, renderable: false,
        gated_reason: 'Gateway WRT reports firewall4 unknown; re-probe after restoring the nft read grant',
        rule: {
          source_zone: 'wan', destination_zone: 'Guest', protocols: ['tcp'],
          external_port: 443, destination_ip: '192.168.20.10', destination_port: 443,
        },
      }],
      policy_capabilities: [{ kind: 'firewall', available: false, reason: 'firewall backend unknown' }],
    }
    api.site.mockResolvedValue(master)
    api.savePolicy.mockResolvedValue({
      id: 9, order: 0, name: 'Block WAN input', kind: 'firewall_rule',
      origin: 'manual', enabled: true,
      firewall: { action: 'reject', source_zone: 'wan', destination_zone: '', protocols: ['all'] },
    })
    api.policies.mockResolvedValue({ rows: master.policies, capabilities: master.policy_capabilities })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Master table' }))
    expect(await screen.findByText('Camera HTTPS')).toBeTruthy()
    expect(screen.getByText(/Gateway WRT reports firewall4 unknown/i)).toBeTruthy()
    expect(screen.getByText(/address families: ipv4/i)).toBeTruthy()
    expect(screen.getByText(/Display order groups records for inspection; it is not UCI evaluation precedence/i)).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
    const dialog = screen.getByRole('dialog', { name: 'Create policy rule' })
    expect(within(dialog).getByText(/explicit firewall rule is IPv4-only. IPv6 traffic is unaffected/i)).toBeTruthy()
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Block WAN input' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))

    await waitFor(() => expect(api.savePolicy).toHaveBeenCalledWith(expect.objectContaining({
      id: undefined,
      name: 'Block WAN input',
      kind: 'firewall_rule',
      enabled: true,
      firewall: expect.objectContaining({
        action: 'reject', source_zone: 'wan', destination_zone: '', protocols: ['all'],
      }),
    })))
    expect(await screen.findByText(/Block WAN input saved as desired state/i)).toBeTruthy()
  })

  it('edits master rows at their source and confirms desired-rule deletion', async () => {
    const row = {
      id: 'policy:4', record_id: 4, origin: 'manual', kind: 'static_route',
      name: 'Lab route', enabled: true, order: 300, order_scope: 'network_route',
      effective_scope: { target: '10.40.0.0/16', via: 'wan', gateway: '192.168.1.2' },
      mutable: true, renderable: true,
      rule: { network_id: 0, target: '10.40.0.0/16', gateway: '192.168.1.2', metric: 10 },
    }
    api.site.mockResolvedValue({ ...site([zone('Guest', [])]), policies: [row], policy_capabilities: [] })
    api.deletePolicy.mockResolvedValue({ deleted: 4, note: 'desired state removed' })
    api.policies.mockResolvedValue({ rows: [], capabilities: [] })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Master table' }))
    const edit = await screen.findByRole('button', { name: 'Edit Lab route' })
    fireEvent.click(edit)
    const dialog = screen.getByRole('dialog', { name: 'Edit Lab route' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete rule' }))
    expect(within(dialog).getByText(/Existing router state remains unchanged until Preview and Apply/i)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete desired rule' }))

    await waitFor(() => expect(api.deletePolicy).toHaveBeenCalledWith(4))
    expect(await screen.findByText(/Lab route removed from desired state/i)).toBeTruthy()
  })

  it('compiles Object Manager drafts and verbatim QoS gates without persisting, then saves only by a separate action', async () => {
    const objectSite = {
      ...site([zone('Guest', [])]),
      networks: [{ id: 7, name: 'Guest', vlan: 20, cidr: '192.168.20.1/24', zone: 'Guest', enabled: true }],
      policies: [],
      policy_capabilities: [
        { kind: 'firewall', available: true },
        { kind: 'qos', available: false, reason: 'unavailable: no observed SQM/tc backend' },
        { kind: 'application', available: false, reason: 'unavailable: DPI capability is not observed' },
      ],
    }
    const compiled = {
      id: 0, order: 0, name: 'Secure network 7', kind: 'firewall_rule',
      origin: 'object_manager', enabled: true,
      firewall: { action: 'reject', source_zone: 'Guest', destination_zone: 'wan', protocols: ['all'] },
    }
    api.site.mockResolvedValue(objectSite)
    api.compilePolicyObjects.mockResolvedValue({
      drafts: [compiled],
      gates: [{
        object: { kind: 'network', id: '7' }, outcome: 'qos',
        reason: 'QoS is unavailable: this build does not observe or own an SQM/tc backend; no rate-limit rule was invented',
      }],
      persisted: false, applied: false,
      note: 'Object Manager only compiled inspectable drafts.',
    })
    api.savePolicy.mockResolvedValue({ ...compiled, id: 11, order: 100 })
    api.policies.mockResolvedValue({ rows: [], capabilities: objectSite.policy_capabilities })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    const objectSelect = await screen.findByLabelText('Object')
    fireEvent.change(objectSelect, { target: { value: '7' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add object' }))
    expect(screen.getByRole('checkbox', {
      name: /Secure.*affects new routed flows; existing conntrack sessions may continue until expiry/i,
    })).toBeTruthy()
    fireEvent.click(screen.getByRole('checkbox', { name: /QoS/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Compile visible drafts' }))

    await waitFor(() => expect(api.compilePolicyObjects).toHaveBeenCalledWith(
      [{ kind: 'network', id: '7' }],
      [
        { kind: 'secure', destination_zone: 'wan' },
        { kind: 'qos', rate_kbps: 10000 },
      ],
    ))
    expect(await screen.findByText(/Not persisted · Not applied/i)).toBeTruthy()
    expect(screen.getByText(/QoS is unavailable: this build does not observe or own an SQM\/tc backend; no rate-limit rule was invented/i)).toBeTruthy()
    expect(screen.getByLabelText('Concrete rule for Secure network 7').textContent).toContain('"destination_zone": "wan"')
    expect(screen.getByText(/Concrete scope:/).textContent).toMatch(/IPv4 only.*Guest.*wan/i)
    expect(api.savePolicy).not.toHaveBeenCalled()

    fireEvent.click(screen.getByRole('button', { name: 'Save this draft' }))
    await waitFor(() => expect(api.savePolicy).toHaveBeenCalledWith(expect.objectContaining({
      id: undefined, name: 'Secure network 7', origin: 'object_manager',
    })))
    expect(await screen.findByRole('button', { name: 'Saved to desired state' })).toBeTruthy()
  })

  it('creates named client sets from observed online and offline inventory and refreshes site state', async () => {
    const camera = {
      mac: '00:11:22:33:44:55', name: 'Garage camera', ipv4: '192.168.20.22',
      first_seen: 1, last_seen: 2, blocked: false, connection: 'wireless',
      online: false, scope: 'local',
    }
    const initial = site([zone('Guest', [])])
    const created = { id: 4, name: 'Cameras', members: [camera.mac] }
    api.site
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce({ ...initial, policy_sets: [created] })
    api.clients.mockResolvedValue({
      clients: [camera], total: 2, limit: 5000, offset: 0,
      facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
    })
    api.savePolicySet.mockResolvedValue({ policy_set: created, note: 'saved' })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    expect((await screen.findByRole('alert')).textContent).toMatch(/named-set member.*subset/i)
    fireEvent.click(screen.getByRole('button', { name: 'Create named set' }))
    const dialog = screen.getByRole('dialog', { name: 'Create named client set' })
    fireEvent.change(within(dialog).getByLabelText('Set name'), { target: { value: ' Cameras ' } })
    const cameraChoice = within(dialog).getByRole('checkbox', { name: /Garage camera.*offline.*retained inventory/i })
    fireEvent.click(cameraChoice)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save named set' }))

    await waitFor(() => expect(api.savePolicySet).toHaveBeenCalledWith({
      id: undefined,
      name: 'Cameras',
      members: [camera.mac.toLowerCase()],
    }))
    expect(await screen.findByText(/Cameras named client set saved as desired state/i)).toBeTruthy()
    const set = screen.getByRole('region', { name: 'Named client set Cameras' })
    expect(set.textContent).toMatch(/1 resolved member/i)
    expect(set.textContent).toMatch(/Garage camera.*offline/i)
  })

  it('edits and deletes named sets while retaining members outside a partial response', async () => {
    const visible = {
      mac: '00:11:22:33:44:66', name: 'Door camera', first_seen: 1, last_seen: 2,
      blocked: false, connection: 'wireless', online: true, scope: 'local',
    }
    const original = {
      id: 4, name: 'Cameras', members: ['00:11:22:33:44:55'],
    }
    const updated = {
      id: 4, name: 'Security cameras', members: ['00:11:22:33:44:55', visible.mac],
    }
    const initial = { ...site([zone('Guest', [])]), policy_sets: [original] }
    api.site
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce({ ...initial, policy_sets: [updated] })
      .mockResolvedValueOnce({ ...initial, policy_sets: [] })
    api.clients.mockResolvedValue({
      clients: [visible], total: 3, limit: 5000, offset: 0,
      facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
    })
    api.savePolicySet.mockResolvedValue({ policy_set: updated, note: 'saved' })
    api.deletePolicySet.mockResolvedValue({ deleted: 4 })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Edit set' }))
    const dialog = screen.getByRole('dialog', { name: 'Edit named set · Cameras' })
    const retained = within(dialog).getByRole('checkbox', { name: /existing member.*outside returned inventory/i }) as HTMLInputElement
    expect(retained.checked).toBe(true)
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /Door camera.*online/i }))
    fireEvent.change(within(dialog).getByLabelText('Set name'), { target: { value: 'Security cameras' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save named set' }))

    await waitFor(() => expect(api.savePolicySet).toHaveBeenCalledWith({
      id: 4,
      name: 'Security cameras',
      members: ['00:11:22:33:44:55', '00:11:22:33:44:66'],
    }))
    const set = await screen.findByRole('region', { name: 'Named client set Security cameras' })
    fireEvent.click(within(set).getByRole('button', { name: 'Delete set' }))
    expect(within(set).getByText(/refused while a saved policy references this set/i)).toBeTruthy()
    fireEvent.click(within(set).getByRole('button', { name: 'Delete Security cameras' }))
    await waitFor(() => expect(api.deletePolicySet).toHaveBeenCalledWith(4))
    expect(await screen.findByText(/Security cameras named client set deleted/i)).toBeTruthy()
    expect(screen.queryByRole('region', { name: 'Named client set Security cameras' })).toBeNull()
  })

  it('uses named sets as Secure objects and shows their resolved draft scope', async () => {
    const policySet = {
      id: 4, name: 'Cameras', members: ['00:11:22:33:44:55', '00:11:22:33:44:66'],
    }
    const objectSite = {
      ...site([zone('Guest', [])]),
      networks: [{ id: 7, name: 'Guest', vlan: 20, cidr: '192.168.20.1/24', zone: 'Guest', enabled: true }],
      policy_sets: [policySet], policies: [], policy_capabilities: [{ kind: 'policy_set', available: true }],
    }
    const compiled = {
      id: 0, order: 0, name: 'Secure policy_set Cameras', kind: 'firewall_rule',
      origin: 'object_manager', enabled: true,
      firewall: {
        action: 'reject', source_zone: 'Guest', destination_zone: 'wan', protocols: ['all'],
        source_set_id: 4,
      },
    }
    api.site.mockResolvedValue(objectSite)
    api.compilePolicyObjects.mockResolvedValue({
      drafts: [compiled], gates: [], persisted: false, applied: false, note: 'Inspectable draft.',
    })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    fireEvent.change(screen.getByLabelText('Object type'), { target: { value: 'policy_set' } })
    const object = await screen.findByLabelText('Object')
    await waitFor(() => expect((object as HTMLSelectElement).value).toBe('4'))
    fireEvent.click(screen.getByRole('button', { name: 'Add object' }))
    expect((screen.getByRole('checkbox', { name: /^Route\b/ }) as HTMLInputElement).disabled).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Compile visible drafts' }))

    await waitFor(() => expect(api.compilePolicyObjects).toHaveBeenCalledWith(
      [{ kind: 'policy_set', id: '4' }],
      [{ kind: 'secure', destination_zone: 'wan' }],
    ))
    const scope = await screen.findByText(/Concrete scope:/)
    expect(scope.textContent).toMatch(/named set Cameras \(#4\).*resolved MACs 00:11:22:33:44:55, 00:11:22:33:44:66/i)
    expect(screen.getByLabelText('Concrete rule for Secure policy_set Cameras').textContent).toContain('"source_set_id": 4')
  })

  it('makes named-set and direct-MAC firewall sources mutually exclusive and names effective members', async () => {
    const policySet = { id: 4, name: 'Cameras', members: ['00:11:22:33:44:55'] }
    const row = {
      id: 'policy:8', record_id: 8, origin: 'manual', kind: 'firewall_rule',
      name: 'Camera isolation', enabled: true, order: 10, order_scope: 'firewall',
      effective_scope: {
        source_zone: 'Guest', destination_zone: 'wan', source_macs: policySet.members,
        source_set: { id: 4, name: 'Cameras' }, address_families: ['ipv4'],
      },
      mutable: true, renderable: true,
      rule: { action: 'reject', source_zone: 'Guest', destination_zone: 'wan', protocols: ['all'], source_set_id: 4 },
    }
    const current = {
      ...site([zone('Guest', [])]), policy_sets: [policySet], policies: [row], policy_capabilities: [],
    }
    api.site.mockResolvedValue(current)
    api.policies.mockResolvedValue({ rows: [row], capabilities: [] })
    api.savePolicy.mockImplementation(async (policy) => ({ ...policy, id: 9 }))
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Master table' }))
    expect(await screen.findByText(/source set: Cameras \(#4\)/i)).toBeTruthy()
    expect(screen.getByText(/source macs: 00:11:22:33:44:55/i)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
    const dialog = screen.getByRole('dialog', { name: 'Create policy rule' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Set-backed rule' } })
    fireEvent.change(within(dialog).getByLabelText('Source MACs (comma separated, optional)'), {
      target: { value: 'aa:bb:cc:dd:ee:ff' },
    })
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Named client set' }))
    expect(within(dialog).queryByLabelText('Source MACs (comma separated, optional)')).toBeNull()
    expect(within(dialog).getByText(/Resolved members: 00:11:22:33:44:55/i)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))

    await waitFor(() => expect(api.savePolicy).toHaveBeenCalledWith(expect.objectContaining({
      name: 'Set-backed rule',
      firewall: expect.objectContaining({ source_set_id: 4, source_macs: undefined }),
    })))
  })

  it('removes compiled drafts after source, outcome, or parameter changes so stale output cannot be saved', async () => {
    const objectSite = {
      ...site([zone('Guest', [])]),
      networks: [{ id: 7, name: 'Guest', vlan: 20, cidr: '192.168.20.1/24', zone: 'Guest', enabled: true }],
      policies: [], policy_capabilities: [],
    }
    const compiled = {
      id: 0, order: 0, name: 'Secure network 7', kind: 'firewall_rule',
      origin: 'object_manager', enabled: true,
      firewall: { action: 'reject', source_zone: 'Guest', destination_zone: 'wan', protocols: ['all'] },
    }
    api.site.mockResolvedValue(objectSite)
    api.compilePolicyObjects.mockResolvedValue({
      drafts: [compiled], gates: [], persisted: false, applied: false, note: 'Inspectable draft.',
    })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    fireEvent.change(await screen.findByLabelText('Object'), { target: { value: '7' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add object' }))
    fireEvent.click(screen.getByRole('button', { name: 'Compile visible drafts' }))
    expect(await screen.findByRole('button', { name: 'Save this draft' })).toBeTruthy()

    fireEvent.change(screen.getByLabelText('Secure against destination'), { target: { value: 'Guest' } })
    expect(screen.queryByRole('button', { name: 'Save this draft' })).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Compile visible drafts' }))
    expect(await screen.findByRole('button', { name: 'Save this draft' })).toBeTruthy()
    fireEvent.click(screen.getByRole('checkbox', { name: /Secure/i }))
    expect(screen.queryByRole('button', { name: 'Save this draft' })).toBeNull()

    fireEvent.click(screen.getByRole('checkbox', { name: /Secure/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Compile visible drafts' }))
    expect(await screen.findByRole('button', { name: 'Save this draft' })).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Remove network 7' }))
    expect(screen.queryByRole('button', { name: 'Save this draft' })).toBeNull()
    expect(api.savePolicy).not.toHaveBeenCalled()
  })

  it('marks capped client and group choices as an incomplete subset', async () => {
    const client = {
      mac: 'aa:bb:cc:dd:ee:ff', name: 'Tablet', ipv4: '192.168.20.22', group: 'Kids',
      first_seen: 1, last_seen: 2, blocked: false, connection: 'wireless',
      online: true, scope: 'local',
    }
    api.site.mockResolvedValue(site([zone('Guest', [])]))
    api.clients.mockResolvedValue({
      clients: [client], total: 6001, limit: 5000, offset: 0,
      facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
    })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    const warning = await screen.findByRole('alert')
    expect(warning.textContent).toMatch(/incomplete: 1 of 6,001 clients were returned/i)
    expect(warning.textContent).toMatch(/absence from these lists does not mean a client or group does not exist/i)
    fireEvent.change(screen.getByLabelText('Object type'), { target: { value: 'device' } })
    expect(await screen.findByLabelText('Object (partial client inventory)')).toBeTruthy()
    expect(screen.getByLabelText('Client (partial client inventory)')).toBeTruthy()
  })

  it('replaces and then clears site validation problems on policy refresh', async () => {
    const initial = { ...site([zone('Guest', [])]), problems: ['stale validation problem'] }
    const updated = { ...initial, problems: ['fresh validation problem'] }
    const clean = { ...initial, problems: [] }
    api.site
      .mockResolvedValueOnce(initial)
      .mockResolvedValueOnce(updated)
      .mockResolvedValueOnce(clean)
    api.savePolicy.mockImplementation(async (policy) => ({ ...policy, id: 9 }))
    render(<PolicyEngine />)

    expect(await screen.findByText('stale validation problem')).toBeTruthy()
    fireEvent.click(screen.getByRole('tab', { name: 'Master table' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
    let dialog = screen.getByRole('dialog', { name: 'Create policy rule' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'First rule' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))

    expect(await screen.findByText('fresh validation problem')).toBeTruthy()
    expect(screen.queryByText('stale validation problem')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
    dialog = screen.getByRole('dialog', { name: 'Create policy rule' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: 'Second rule' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))

    await waitFor(() => expect(screen.queryByText('fresh validation problem')).toBeNull())
    expect(api.site).toHaveBeenCalledTimes(3)
  })

  it('keeps a saved rule editor open, reports a failed parent refresh, and retries as an update', async () => {
    const currentSite = site([zone('Guest', [])])
    const saved = {
      id: 12, order: 0, name: 'Resilient rule', kind: 'firewall_rule',
      origin: 'manual', enabled: true,
      firewall: { action: 'reject', source_zone: 'wan', destination_zone: '', protocols: ['all'] },
    }
    api.site.mockResolvedValue(currentSite)
    api.savePolicy.mockResolvedValue(saved)
    api.policies.mockRejectedValueOnce(new Error('policy refresh unavailable'))
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Master table' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create rule' }))
    let dialog = screen.getByRole('dialog', { name: 'Create policy rule' })
    fireEvent.change(within(dialog).getByLabelText('Name'), { target: { value: saved.name } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))

    dialog = await screen.findByRole('dialog', { name: `Edit ${saved.name}` })
    expect((await within(dialog).findByRole('alert')).textContent).toContain(
      'Rule saved, but the table could not refresh: policy refresh unavailable',
    )

    fireEvent.click(within(dialog).getByRole('button', { name: 'Save desired rule' }))
    await waitFor(() => expect(api.savePolicy).toHaveBeenCalledTimes(2))
    expect(api.savePolicy).toHaveBeenLastCalledWith(expect.objectContaining({ id: 12 }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: `Edit ${saved.name}` })).toBeNull())
  })

  it('labels Client Block scope honestly and saves block, fixed IP and group as desired state', async () => {
    const client = {
      mac: 'aa:bb:cc:dd:ee:ff', name: 'Tablet', ipv4: '192.168.20.22',
      first_seen: 1, last_seen: 2, blocked: false, connection: 'wireless',
      online: true, scope: 'local',
    }
    api.site.mockResolvedValue({
      ...site([zone('Guest', [])]),
      policies: [{
        id: `client:block:${client.mac}`, origin: 'client', kind: 'client_block',
        name: `Block ${client.mac}`, enabled: true, order: 1000000,
        order_scope: 'display_only', mutable: true, renderable: true,
        effective_scope: {
          client_mac: client.mac, source_zones: ['Guest'], traffic: 'routed_forwarding',
          destination_zones: 'any', address_families: ['ipv4', 'ipv6'],
          excludes: ['router_input', 'same_l2'],
        },
        rule: { blocked: true },
      }],
      policy_capabilities: [],
    })
    api.clients.mockResolvedValue({
      clients: [client], total: 1, limit: 5000, offset: 0,
      facets: { presence: [], connection: [], scope: [] }, note: '', scope_note: '',
    })
    api.saveClientPolicy.mockResolvedValue({
      client: { mac: client.mac, blocked: true, fixed_ip: '192.168.20.50', group: 'Kids' },
      note: 'desired state saved',
    })
    render(<PolicyEngine />)

    fireEvent.click(await screen.findByRole('tab', { name: 'Master table' }))
    expect(await screen.findByText(/including foreign management LAN; excludes DHCP\/DNS\/router input and same-L2; existing conntrack sessions may continue until expiry/i)).toBeTruthy()
    fireEvent.click(await screen.findByRole('tab', { name: 'Objects' }))
    expect(await screen.findByText(/Client Block covers IPv4 and IPv6 traffic routed from managed zones to every destination/i)).toBeTruthy()
    fireEvent.click(await screen.findByRole('button', { name: 'Edit selected client' }))
    const dialog = screen.getByRole('dialog', { name: 'Client policy · Tablet' })
    expect(within(dialog).getByText(/Covers every routed destination, including a foreign management LAN.*Router input such as DHCP\/DNS and same-L2 traffic are excluded/i)).toBeTruthy()
    expect(within(dialog).getByText(/Blocking affects new routed flows; existing conntrack sessions may continue until expiry/i)).toBeTruthy()
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Block IPv4 and IPv6 managed-zone forwarded traffic' }))
    fireEvent.change(within(dialog).getByLabelText('Fixed IPv4 (blank clears)'), { target: { value: '192.168.20.50' } })
    fireEvent.change(within(dialog).getByLabelText('Client group (blank clears)'), { target: { value: 'Kids' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save client policy' }))

    await waitFor(() => expect(api.saveClientPolicy).toHaveBeenCalledWith(client.mac, {
      blocked: true, fixed_ip: '192.168.20.50', group: 'Kids',
    }))
    expect(await screen.findByText(/client policy saved as desired state/i)).toBeTruthy()
  })
})
