import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from '../lib/api'
import type { Client, ClientPage, Device } from '../lib/api'
import {
  Status,
  Unknown,
  Banner,
  PageHeader,
} from '../components/ui'
import { DataGrid } from '../components/DataGrid'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import type { Column } from '../components/DataGrid'
import { dbm, decimal, percent } from '../lib/format'
import { Age, Quantity } from '../components/Quantity'
import { focusPageHeading } from '../lib/pageHeading'
import { ClientObservability } from './ClientObservability'
import { DeviceGlyph } from '../components/DeviceGlyph'
import './Inventory.css'

/** The list's filters and their value on a bare URL (`/clients`). */
const CLIENT_FILTERS = { presence: 'online', connection: '', scope: 'local' }
const REFRESH_SECONDS = 30

/**
 * The Client Devices grid.
 *
 * The honest part of this screen is the columns that may be empty. Association,
 * access point and signal come from hostapd on every baseline poll; TX retries
 * alone require the focused iwinfo tier. A row no managed AP reports stays
 * unknown rather than being called wired or given a made-up zero.
 *
 * Fetches its own page, like the log. It used to be handed the whole inventory
 * and filter it here, which is correct only while one response holds the whole
 * table: past that, filtering the fetched window selects from the newest N
 * clients overall rather than the newest N matching, and the rail counts the
 * page instead of the table.
 */
export function Clients({
  openClient = null,
  onOpenClientHandled,
}: {
  /** A request from outside (the command palette) to open one client's observability. */
  openClient?: Client | null
  /** Called once when `openClient` has been taken, so the caller can clear it. */
  onOpenClientHandled?: () => void
} = {}) {
  // Applied filters live in the URL. Network defaults to the one this
  // controller manages.
  //
  // A gateway's neighbour tables cover every interface, so an unscoped list
  // mixes the operator's devices with whatever is on the other side of the WAN
  // port — measured 11 of 14 on the reference device, including the upstream
  // router itself. Those are not this network's clients by any definition a
  // user has. They stay reachable through the filter rather than being dropped,
  // because "where did my device go" needs an answer that is not silence.
  const [{ presence, connection, scope }, setFilters] = useUrlFilters(CLIENT_FILTERS)
  const [limit, setLimit] = useState(500)
  const [offset, setOffset] = useState(0)
  const [loaded, setLoaded] = useState<{ query: string; page: ClientPage; at: number } | null>(null)
  const [failure, setFailure] = useState<{ query: string; message: string } | null>(null)
  const requestGeneration = useRef(0)
  const inFlight = useRef<{ query: string; generation: number } | null>(null)
  const [colPrefs, setColPrefs] = useColumnPrefs('clients')
  // Only to turn the AP id on a client row into a name. Fetched once rather
  // than per refresh: the client list reloads every 30s and the fleet roster
  // does not change on that timescale.
  const [devices, setDevices] = useState<Device[]>([])
  const [selectedClient, setSelectedClient] = useState<Client | null>(openClient)
  const pageRef = useRef<HTMLDivElement>(null)
  const takenRequest = useRef<Client | null>(null)
  const requestedOpen = useRef(false)
  const shownClient = useRef<Client | null>(null)
  const handled = useRef(onOpenClientHandled)
  handled.current = onOpenClientHandled
  // The panel is already present on the first render when the request is set
  // at mount; this takes a request once, including a later change, and reports
  // it. The requested client may not be on the loaded page: the refresh in
  // `load` degrades it to connection 'unknown' like any client that left it.
  useEffect(() => {
    if (openClient == null) { takenRequest.current = null; return }
    if (takenRequest.current === openClient) return
    takenRequest.current = openClient
    requestedOpen.current = true
    setSelectedClient(openClient)
    handled.current?.()
  }, [openClient])
  // A panel opened by a request had no row focused when it mounted, so it has
  // nowhere to hand focus back to: give it to the client's own button, else the
  // page heading, rather than leaving it on <body>.
  useEffect(() => {
    if (selectedClient !== null) { shownClient.current = selectedClient; return }
    const was = shownClient.current
    shownClient.current = null
    if (!requestedOpen.current || was === null) return
    requestedOpen.current = false
    const active = document.activeElement
    if (active && active !== document.body && active.isConnected) return
    const label = `Open observability for ${was.name || was.mac}`
    const buttons = pageRef.current ? Array.from(pageRef.current.querySelectorAll('button')) : []
    const opener = buttons.find((b) => b.getAttribute('aria-label') === label)
    if (opener) { opener.focus(); return }
    focusPageHeading()
  }, [selectedClient])

  // Bind every response to the exact page and filters that started it. A slow
  // periodic refresh must not replace a newer filtered page when it completes.
  const query = JSON.stringify([limit, offset, presence, connection, scope])
  const load = useCallback(async () => {
    if (inFlight.current?.query === query) return
    const generation = ++requestGeneration.current
    inFlight.current = { query, generation }
    try {
      const next = await api.clients({ limit, offset, presence, connection, scope })
      if (generation !== requestGeneration.current) return
      setLoaded({ query, page: next, at: Math.floor(Date.now() / 1000) })
      setSelectedClient((selected) => {
        if (selected == null) return null
        const current = (next.clients ?? []).find((candidate) =>
          candidate.mac.toLowerCase() === selected.mac.toLowerCase())
        if (current) return current
        return {
          ...selected,
          connection: 'unknown',
          device_id: undefined,
          signal: undefined,
          tx_retry_pct: undefined,
          association_ambiguous: undefined,
        }
      })
      setFailure(null)
    } catch (e) {
      if (generation !== requestGeneration.current) return
      // A same-query refresh keeps its last good page. A page fetched with
      // different filters is hidden below because it does not answer this query.
      setFailure({ query, message: e instanceof Error ? e.message : String(e) })
    } finally {
      if (inFlight.current?.generation === generation) inFlight.current = null
    }
  }, [limit, offset, presence, connection, scope, query])

  useEffect(() => {
    void load()
    const t = setInterval(() => void load(), REFRESH_SECONDS * 1000)
    return () => {
      clearInterval(t)
      requestGeneration.current++
      inFlight.current = null
    }
  }, [load])

  useEffect(() => {
    // A failure here costs the AP column its names, not its answers — the row
    // falls back to the device id — so it is deliberately not surfaced as an
    // error over the client list.
    api
      .devices()
      .then((r) => setDevices(r.devices))
      .catch(() => {})
  }, [])

  // Changing a filter resets the offset: page 4 of the unfiltered list is not
  // page 4 of the filtered one, and keeping it lands on an empty page that
  // reads as "no matches".
  const setFilter = (key: keyof typeof CLIENT_FILTERS) => (v: string) => {
    setFilters({ [key]: v })
    setOffset(0)
  }

  const page = loaded?.query === query ? loaded.page : null
  const err = failure?.query === query ? failure.message : ''
  const loading = page === null && err === ''
  const rows = page?.clients ?? []
  const withRF = rows.filter((c) => c.signal != null).length

  const columns: Column<Client>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (c) => (
        <button
          type="button"
          className="inventory-identity"
          aria-label={`Open observability for ${c.name || c.mac}`}
          title={c.fixed_ip ? 'Address reservation configured' : c.name ? 'Reported hostname' : 'Unnamed client'}
          onClick={(event) => {
            event.stopPropagation()
            setSelectedClient(c)
          }}
        >
          <span className="inventory-identity-glyph"><DeviceGlyph kind={c.connection === 'wireless' ? 'wireless' : 'client'} size={16} /></span>
          <span className="inventory-identity-copy"><strong>{c.name || c.mac}</strong></span>
        </button>
      ),
      sortBy: (c) => c.name || c.mac,
    },
    {
      key: 'online',
      header: 'Status',
      kind: 'state',
      render: (c) => <Status value={c.online ? 'online' : 'offline'} />,
      sortBy: (c) => (c.online ? 0 : 1),
    },
    { key: 'mac', header: 'MAC', kind: 'mac', priority: 2, render: (c) => c.mac, sortBy: (c) => c.mac },
    {
      key: 'ip',
      header: 'IPv4',
      kind: 'ip',
      render: (c) => c.ipv4 || <Unknown why="no address seen for this client" />,
      sortBy: (c) => c.ipv4 ?? '',
    },
    {
      key: 'conn',
      header: 'Connection',
      kind: 'state',
      width: 108,
      priority: 3,
      render: (c) =>
        c.connection === 'wireless' ? (
          <Status value="wireless" />
        ) : (
          <Unknown why="no access point this controller manages currently reports this client. Association is read from hostapd on every baseline poll; absence of wireless evidence is still not evidence of a cable." />
        ),
      sortBy: (c) => c.connection,
    },
    {
      key: 'signal',
      header: 'Signal',
      kind: 'number',
      width: 116,
      render: (c) =>
        c.signal == null ? (
          <Unknown why={c.association_ambiguous
            ? 'multiple managed AP or BSS observations currently report this MAC, so no single RSSI is attributed'
            : "no access point this controller manages is reporting this client, so nothing has measured its signal. Associated clients are read from hostapd on every poll — a client on another network's access point will never have a reading here."} />
        ) : (
          <span className="inventory-signal" style={{ color: signalTone(c.signal) }}>
            <span className="inventory-signal-bars" aria-hidden="true">{[-90, -80, -70, -60].map((threshold, index) =>
              <i key={threshold} data-active={c.signal! >= threshold} style={{ height: 4 + index * 4 }} />)}</span>
            <Quantity text={dbm(c.signal)} />
          </span>
        ),
      sortBy: (c) => c.signal ?? -999,
    },
    {
      key: 'ap',
      header: 'Access point',
      kind: 'name',
      width: 168,
      render: (c) => {
        if (c.device_id == null) {
          return (
            <Unknown why={c.association_ambiguous
              ? 'multiple managed access points currently report this MAC; no single access point is selected'
              : 'no access point this controller manages is reporting this client. It reached this list through ARP or DHCP, which sees every host on the network — including ones served by equipment oonfeeWRT does not run.'} />
          )
        }
        const ap = devices.find((d) => d.id === c.device_id)
        // The id is a real answer even when the name is not to hand: the device
        // may have been unadopted since the reading, and printing nothing would
        // claim we do not know which AP it was.
        return ap ? ap.name : `device ${c.device_id}`
      },
      sortBy: (c) =>
        c.device_id == null ? '' : (devices.find((d) => d.id === c.device_id)?.name ?? ''),
    },
    {
      key: 'retry',
      header: 'TX retries',
      kind: 'number',
      priority: 3,
      render: (c) =>
        c.tx_retry_pct == null ? (
          <Unknown why="the retry rate is the one radio figure hostapd does not report, so it comes from the focused poll tier. Open this client's access point from the Devices screen to start one; the figure appears after the next five-minute flush." />
        ) : (
          percent(c.tx_retry_pct, 1)
        ),
      sortBy: (c) => c.tx_retry_pct ?? -1,
    },
    {
      key: 'scope',
      header: 'Network',
      width: 120,
      priority: 3,
      render: (c) =>
        c.scope === 'local' ? (
          'this network'
        ) : c.scope === 'upstream' ? (
          <span
            style={{ color: 'var(--text-muted)' }}
            title="On the subnet of the interface carrying the default route — a neighbour on the uplink, not a client of this network."
          >
            upstream
          </span>
        ) : (
          <Unknown why="placement is unknown because no address was seen, the address matched none of the successfully read subnets, or a device's network-interface or installed-route evidence could not be read. Open Devices and check ‘What the controller cannot read here’; re-probe transient failures and re-adopt only for a permanent permission gap." />
        ),
      sortBy: (c) => c.scope,
    },
    {
      key: 'seen',
      header: 'Last seen',
      kind: 'age',
      render: (c) => <Age seconds={c.last_seen} />,
      sortBy: (c) => c.last_seen ?? 0,
    },
  ]

  return (
    <div ref={pageRef} className="inventory-page">
      <PageHeader
        purpose="Current wired and wireless clients with scoped network and access-point evidence."
      />
      <div className="inventory-summary inventory-client-summary" aria-label="Client inventory summary">
        <div className="inventory-summary-item"><span>Matching clients</span><strong>{page ? decimal(page.total) : '—'}</strong><small>All pages · current filters</small></div>
        <div className="inventory-summary-item"><span>On this page</span><strong>{page ? decimal(rows.length) : '—'}</strong><small>Inventory records loaded</small></div>
        <div className="inventory-summary-item"><span>Signal readings</span><strong>{page ? decimal(withRF) : '—'}</strong><small>On this page · measured RSSI</small></div>
      </div>
      {/* The server decides what this says: the remedy differs by cause, and
          "Open a device to populate them" used to be appended to all of them.
          On a fleet whose radios have no associated stations at all, opening a
          device runs a focused poll against an empty assoclist and changes
          nothing. */}
      {withRF === 0 && rows.length > 0 && page && (
        <Banner tone="accent">{page.note}.</Banner>
      )}
      <div className={`client-observability-workspace${selectedClient ? ' is-open' : ''}`}>
        <div className="client-observability-list" role="region" aria-label="Client list">
          <DataGrid
            tableLabel="Client devices"
            noun="clients"
            count={page ? `${decimal(page.total)} ${page.total === 1 ? 'client' : 'clients'}` : undefined}
            totalRows={page?.total}
            rowOffset={offset}
            rows={rows}
            columns={columns}
            prefs={colPrefs}
            onPrefsChange={setColPrefs}
            rowKey={(c) => c.mac}
            onRowClick={setSelectedClient}
            // The counts come from an aggregate over the whole filtered
            // table rather than from the rows on screen.
            filters={{
              counted: 'all',
              fields: [
                { key: 'scope', label: 'Network', options: page?.facets.scope ?? [], selected: scope, onChange: setFilter('scope') },
                { key: 'presence', label: 'Presence', options: page?.facets.presence ?? [], selected: presence, onChange: setFilter('presence') },
                { key: 'connection', label: 'Connection', options: page?.facets.connection ?? [], selected: connection, onChange: setFilter('connection') },
              ],
            }}
            status={{
              loading,
              error: err,
              onRetry: () => void load(),
              loadedAt: page ? loaded?.at : undefined,
              staleAfter: 2 * REFRESH_SECONDS,
            }}
            paging={page ? {
              total: page.total,
              limit,
              offset,
              onLimit: (next) => { setLimit(next); setOffset(0) },
              onPrevious: offset > 0 ? () => setOffset(Math.max(0, offset - limit)) : undefined,
              onNext: offset + limit < page.total ? () => setOffset(offset + limit) : undefined,
            } : undefined}
            list={{ state: 'online', facts: ['ip', 'signal'] }}
            empty="No clients seen yet. The inventory is built from the baseline poll, so it fills in within a minute of a device coming online."
          />
          {page && rows.some((c) => c.scope === 'unknown') && (
            <div
              role="note"
              style={{ padding: '8px 12px', fontSize: 12, color: 'var(--text-muted)' }}
            >
              {page.scope_note}
            </div>
          )}
        </div>
        {selectedClient && (
          <ClientObservability
            key={selectedClient.mac}
            client={selectedClient}
            onClose={() => setSelectedClient(null)}
          />
        )}
      </div>
    </div>
  )
}

/** RSSI colouring. Additive only — the number is always shown (UI-SPEC §5). */
function signalTone(dbm: number): string {
  if (dbm >= -60) return 'var(--good)'
  if (dbm >= -70) return 'var(--warning)'
  return 'var(--critical)'
}
