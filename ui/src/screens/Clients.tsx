import { useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api } from '../lib/api'
import type { Client, ClientPage, Device, PolicyClient } from '../lib/api'
import { Banner, Button, PageHeader, Status, Unknown } from '../components/ui'
import { PanelSection, PropertyPanel, PropList, PropRow, useWidePanelMode } from '../components/PropertyPanel'
import { DataGrid } from '../components/DataGrid'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import type { Column } from '../components/DataGrid'
import { dateTime, dbm, decimal, percent } from '../lib/format'
import { Age, Quantity } from '../components/Quantity'
import { focusPageHeading, OpenPanelContext } from '../lib/pageHeading'
import { ClientObservability } from './ClientObservability'
import { ClientPolicyForm } from './ClientPolicyForm'
import { DeviceGlyph } from '../components/DeviceGlyph'
import './Inventory.css'

/**
 * The list's filters, the open client (by MAC) and its tab, with their value on
 * a bare URL (`/clients`). `wide=1` shows the Insights tab full width.
 */
const CLIENT_QUERY = { presence: 'online', connection: '', scope: 'local', open: '', tab: '', wide: '' }
type FilterKey = 'presence' | 'connection' | 'scope'
const REFRESH_SECONDS = 30

export type ClientTab = 'overview' | 'insights' | 'manage'
const CLIENT_TABS: { id: ClientTab; label: string }[] = [
  { id: 'overview', label: 'Overview' },
  { id: 'insights', label: 'Insights' },
  { id: 'manage', label: 'Manage' },
]
const isClientTab = (value: string): value is ClientTab => CLIENT_TABS.some((t) => t.id === value)
const sameMAC = (a: string, b: string) => a.toLowerCase() === b.toLowerCase()

/** What happens to a client nobody sees (`store.DefaultClientTTL`, `PruneClients`). */
const RETENTION_NOTE =
  'Forgotten 30 days after it was last seen, unless it is blocked, has a fixed IPv4, a group or a note, ' +
  'or is in a named client set. A client that returns after that is first seen again.'

/**
 * Clients: a fast table, and the client's detail in the property panel.
 *
 * The honest part of this screen is the cells that may be empty. Association,
 * access point and signal come from hostapd on every baseline poll; TX retries
 * alone require the focused iwinfo tier. A client no managed access point
 * reports stays unknown (never weak, never wired); an offline client has no
 * signal or access point at all, so those cells are empty: they do not apply.
 *
 * Fetches its own page: filtering and paging are done by the server, so the
 * counts and the pages describe the whole table, not the rows that arrived.
 */
export function Clients({
  openClient = null,
  onOpenClientHandled,
  onReviewChanges,
}: {
  /** A request from outside (the command palette) to open one client's panel. */
  openClient?: Client | null
  /** Called once when `openClient` has been taken, so the caller can clear it. */
  onOpenClientHandled?: () => void
  /** After a client policy save: where Preview and Apply are. */
  onReviewChanges?: () => void
} = {}) {
  // Network defaults to the one this controller manages.
  //
  // A gateway's neighbour tables cover every interface, so an unscoped list
  // mixes the operator's devices with whatever is on the other side of the WAN
  // port — measured 11 of 14 on the reference device, including the upstream
  // router itself. Those are not this network's clients by any definition a
  // user has. They stay reachable through the filter rather than being dropped,
  // because "where did my device go" needs an answer that is not silence.
  const [{ presence, connection, scope, open, tab, wide }, setQuery] = useUrlFilters(CLIENT_QUERY)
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
  const pageRef = useRef<HTMLDivElement>(null)

  // The open client. The URL holds its MAC; `subject` holds its last known
  // record, so a client that drops off the loaded page (it went offline, a
  // filter changed) keeps its panel, degraded to what is still known.
  const requestedAtMount = useRef(openClient)
  const openMAC = (open || requestedAtMount.current?.mac || '').toLowerCase()
  const [subject, setSubject] = useState<Client | null>(openClient)
  const panelTab: ClientTab = isClientTab(tab) ? tab : 'overview'
  const panelWide = wide === '1' && panelTab === 'insights'
  const mode = useWidePanelMode(panelWide)
  // While a client policy save runs the panel keeps its subject and stays open:
  // the same rule the Policy screen's editor applies (it cannot be closed while
  // saving), and moving away would lose the save's outcome.
  const pinned = useRef(false)
  const [focusRequest, setFocusRequest] = useState(0)
  const shown = useRef(openMAC)
  if (openMAC) shown.current = openMAC

  const show = useCallback((mac: string | null, nextTab: ClientTab | '' = '', nextWide = false) => {
    requestedAtMount.current = null
    setQuery({
      open: mac === null ? '' : mac.toLowerCase(),
      tab: mac === null || nextTab === 'overview' ? '' : nextTab,
      wide: mac !== null && nextTab === 'insights' && nextWide ? '1' : '',
    })
  }, [setQuery])
  const close = useCallback(() => {
    if (!pinned.current) show(null)
  }, [show])

  // A palette request: taken once (including a later change) and reported.
  // While a save is running the request is set aside, like a click on another row.
  const takenRequest = useRef<Client | null>(null)
  const handled = useRef(onOpenClientHandled)
  handled.current = onOpenClientHandled
  useEffect(() => {
    if (openClient == null) { takenRequest.current = null; return }
    if (takenRequest.current === openClient) return
    takenRequest.current = openClient
    if (!pinned.current) {
      setSubject(openClient)
      show(openClient.mac)
    }
    handled.current?.()
  }, [openClient, show])

  // Focus goes back to the open client's row; when that row is not drawn, to
  // the table's tab stop; with no rows at all, to the page heading.
  const focusRow = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const mac = shown.current
    const row = Array.from(page.querySelectorAll<HTMLElement>('[data-client]'))
      .find((el) => el.dataset.client === mac)?.closest<HTMLElement>('tr[data-row]')
      ?? page.querySelector<HTMLElement>('tr[data-row][tabindex="0"]')
    if (row) { row.focus({ preventScroll: true }); return true }
    return focusPageHeading()
  }, [])

  // Bind every response to the exact page and filters that started it. A slow
  // periodic refresh must not replace a newer filtered page when it completes.
  const query = JSON.stringify([limit, offset, presence, connection, scope])
  // The open client, for the refresh below; and whether it has already left the page.
  const subjectRef = useRef<Client | null>(null)
  subjectRef.current = openMAC && subject && sameMAC(subject.mac, openMAC) ? subject : null
  // The MAC whose off-page lookup has run (or is running); '' when none.
  const offPage = useRef('')
  const load = useCallback(async () => {
    if (inFlight.current?.query === query) return
    const generation = ++requestGeneration.current
    inFlight.current = { query, generation }
    try {
      const next = await api.clients({ limit, offset, presence, connection, scope })
      if (generation !== requestGeneration.current) return
      setLoaded({ query, page: next, at: Math.floor(Date.now() / 1000) })
      // The open client left this page (it went offline under the default
      // "online" filter, say): fetch its real record once, so the panel says
      // what it is now instead of the last state the page showed.
      const open = subjectRef.current
      const onPage = open != null && (next.clients ?? []).some((candidate) => sameMAC(candidate.mac, open.mac))
      if (open && !onPage && !sameMAC(offPage.current, open.mac)) {
        offPage.current = open.mac
        // Same rule as the list: a save (or newer request) since it started wins.
        const started = requestGeneration.current
        api.clients({ all: true, limit: 5000 })
          .then((all) => {
            if (started !== requestGeneration.current) { offPage.current = ''; return }
            const found = (all.clients ?? []).find((c) => sameMAC(c.mac, open.mac))
            if (found) setSubject((current) => (current && sameMAC(current.mac, open.mac) ? found : current))
          })
          // Tried again on the next refresh.
          .catch(() => { offPage.current = '' })
      }
      if (onPage) offPage.current = ''
      setSubject((current) => {
        if (current == null) return null
        const fresh = (next.clients ?? []).find((candidate) => sameMAC(candidate.mac, current.mac))
        if (fresh) return fresh
        // Off this page: what was measured live is no longer known.
        return {
          ...current,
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

  // Bumped after a save, so the list is fetched again for the filters in force then.
  const [reload, setReload] = useState(0)
  useEffect(() => {
    void load()
    const t = setInterval(() => void load(), REFRESH_SECONDS * 1000)
    return () => {
      clearInterval(t)
      requestGeneration.current++
      inFlight.current = null
    }
  }, [load, reload])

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
  const setFilter = (key: FilterKey) => (v: string) => {
    setQuery({ [key]: v })
    setOffset(0)
  }

  const page = loaded?.query === query ? loaded.page : null
  const err = failure?.query === query ? failure.message : ''
  const loading = page === null && err === ''
  const rows = page?.clients ?? []
  const withRF = rows.filter((c) => c.signal != null).length

  // The open client's record: the row on this page, else the last one known.
  const listed = openMAC ? rows.find((c) => sameMAC(c.mac, openMAC)) : undefined
  const record = listed ?? (subject && openMAC && sameMAC(subject.mac, openMAC) ? subject : null)
  useEffect(() => {
    if (listed) setSubject(listed)
  }, [listed])
  // A link to a client that is not on this page (offline, another network, a
  // later page): look it up once over every client the controller still holds.
  // Only an answer is remembered: a lookup cut short (the filters changed) or
  // one that failed is tried again, and a failure is never read as "no such client".
  const [missing, setMissing] = useState('')
  const [lookupFailed, setLookupFailed] = useState('')
  const [lookupAttempt, setLookupAttempt] = useState(0)
  const lookedUp = useRef('')
  useEffect(() => {
    if (!openMAC || record || !page || lookedUp.current === openMAC) return
    let current = true
    api.clients({ all: true, limit: 5000 })
      .then((all) => {
        if (!current) return
        lookedUp.current = openMAC
        setLookupFailed('')
        const found = (all.clients ?? []).find((c) => sameMAC(c.mac, openMAC))
        if (found) setSubject(found)
        else setMissing(openMAC)
      })
      .catch(() => { if (current) setLookupFailed(openMAC) })
    return () => { current = false }
  }, [openMAC, record, page, lookupAttempt])

  const [order, setOrder] = useState<string[]>([])
  const onOrder = useCallback((drawn: Client[]) => setOrder(drawn.map((c) => c.mac.toLowerCase())), [])
  const at = openMAC ? order.indexOf(openMAC) : -1
  const step = (delta: -1 | 1) => {
    const target = order[at + delta]
    return at < 0 || target === undefined ? undefined : () => {
      if (pinned.current) return
      setSubject(rows.find((c) => sameMAC(c.mac, target)) ?? null)
      show(target, panelTab, panelWide)
    }
  }

  const apName = (c: Client) => {
    if (c.device_id == null) return ''
    const ap = devices.find((d) => d.id === c.device_id)
    // The id is a real answer even when the name is not to hand: the device
    // may have been unadopted since the reading, and printing nothing would
    // claim we do not know which AP it was.
    return ap ? ap.name || ap.mac : `device ${c.device_id}`
  }

  const columns: Column<Client>[] = [
    {
      key: 'name',
      header: 'Name',
      render: (c) => <ClientFace client={c} />,
      sortBy: (c) => (c.name || c.mac).toLocaleLowerCase(),
    },
    { key: 'mac', header: 'MAC', kind: 'mac', render: (c) => c.mac, sortBy: (c) => c.mac },
    { key: 'ip', header: 'IPv4', kind: 'ip', render: (c) => c.ipv4 || <Unknown why={WHY.ip} />, sortBy: (c) => c.ipv4 ?? '' },
    {
      key: 'conn',
      header: 'Connection',
      width: 108,
      priority: 3,
      render: (c) => !c.online ? null : c.connection === 'wireless' ? 'Wi-Fi' : <Unknown why={WHY.connection} />,
      sortBy: (c) => c.connection,
    },
    { key: 'signal', header: 'Signal', kind: 'number', width: 116, render: (c) => <SignalValue client={c} />, sortBy: (c) => c.signal ?? -999 },
    {
      key: 'ap',
      header: 'Access point',
      kind: 'name',
      width: 168,
      priority: 2,
      render: (c) => !c.online ? null : c.device_id == null ? <Unknown why={whyNoAP(c)} /> : apName(c),
      sortBy: apName,
    },
    {
      key: 'retry',
      header: 'TX retries',
      kind: 'number',
      priority: 3,
      render: (c) => !c.online ? null : c.tx_retry_pct == null ? <Unknown why={WHY.retry} /> : percent(c.tx_retry_pct, 1),
      sortBy: (c) => c.tx_retry_pct ?? -1,
    },
    { key: 'scope', header: 'Network', width: 120, priority: 3, render: (c) => <ScopeValue client={c} />, sortBy: (c) => c.scope },
    {
      key: 'seen',
      header: 'Last seen',
      kind: 'age',
      render: (c) => <Age seconds={c.last_seen} />,
      sortBy: (c) => c.last_seen ?? 0,
    },
    {
      key: 'first',
      header: 'First seen',
      kind: 'age',
      priority: 3,
      render: (c) => c.first_seen == null ? <Unknown why={WHY.firstSeen} /> : <Age seconds={c.first_seen} />,
      sortBy: (c) => c.first_seen ?? 0,
    },
  ]

  return (
    <div ref={pageRef} className="inventory-page">
      <PageHeader purpose="Current wired and wireless clients with scoped network and access-point evidence." />
      {/* The server decides what this says: the remedy differs by cause, and
          "Open a device to populate them" used to be appended to all of them.
          On a fleet whose radios have no associated stations at all, opening a
          device runs a focused poll against an empty assoclist and changes
          nothing. */}
      {withRF === 0 && rows.length > 0 && page && (
        <Banner tone="accent">{page.note}.</Banner>
      )}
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
        onRowClick={(c) => {
          if (pinned.current && !sameMAC(c.mac, openMAC)) return
          setSubject(c)
          show(c.mac, sameMAC(c.mac, openMAC) ? panelTab : '', sameMAC(c.mac, openMAC) && panelWide)
          setFocusRequest((n) => n + 1)
        }}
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
        list={{ state: { header: 'State', render: (c) => <Status value={c.online ? 'online' : 'offline'} /> }, facts: ['ip', 'signal'] }}
        empty="No clients seen yet. The inventory is built from the baseline poll, so it fills in within a minute of a device coming online."
        panel={{
          key: listed?.mac ?? null,
          docked: mode === 'docked',
          onFollow: (c) => {
            if (pinned.current) return
            setSubject(c)
            show(c.mac, panelTab, panelWide)
          },
          onClose: close,
          onOrder,
        }}
      />
      {page && rows.some((c) => c.scope === 'unknown') && (
        <div role="note" style={{ padding: '8px 0', fontSize: 12, color: 'var(--text-muted)' }}>
          {page.scope_note}
        </div>
      )}
      {openMAC && (
        <ClientPanel
          key="client-panel"
          mac={openMAC}
          client={record}
          missing={missing === openMAC}
          lookupFailed={lookupFailed === openMAC}
          onRetryLookup={() => { setLookupFailed(''); setLookupAttempt((n) => n + 1) }}
          apName={apName}
          tab={panelTab}
          onTab={(next) => show(openMAC, next)}
          wide={panelWide}
          onWide={(next) => show(openMAC, 'insights', next)}
          onPrevious={step(-1)}
          onNext={step(1)}
          onPinned={(value) => { pinned.current = value }}
          focusRow={focusRow}
          focusRequest={focusRequest}
          onClose={close}
          onSaved={(saved) => {
            const apply = (c: Client): Client => sameMAC(c.mac, saved.mac)
              ? { ...c, blocked: saved.blocked, fixed_ip: saved.fixed_ip, group: saved.group }
              : c
            // A list request already in flight may carry the old policy: its answer is dropped.
            requestGeneration.current++
            inFlight.current = null
            setSubject((current) => current && apply(current))
            setLoaded((current) => current && { ...current, page: { ...current.page, clients: (current.page.clients ?? []).map(apply) } })
            // The dropped request may have been the first for new filters: reload from
            // state, so the current filters are fetched (this callback's values are stale).
            setReload((n) => n + 1)
          }}
          onReviewChanges={onReviewChanges}
        />
      )}
    </div>
  )
}

/** Why a cell reads "—". Each says what is not known and why, never just that it is missing. */
const WHY = {
  ip: 'no address seen for this client',
  connection: 'no access point this controller manages currently reports this client. Association is read from hostapd on every baseline poll; absence of wireless evidence is still not evidence of a cable.',
  signal: "no access point this controller manages is reporting this client, so nothing has measured its signal. Associated clients are read from hostapd on every poll — a client on another network's access point will never have a reading here.",
  signalAmbiguous: 'multiple managed AP or BSS observations currently report this MAC, so no single RSSI is attributed',
  retry: "the retry rate is the one radio figure hostapd does not report, so it comes from the focused poll tier. Open this client's access point from the Devices screen to start one; the figure appears after the next five-minute flush.",
  scope: 'placement is unknown because no address was seen, the address matched none of the successfully read subnets, or a device\'s network-interface or installed-route evidence could not be read. Open Devices and check ‘What the controller cannot read here’; re-probe transient failures and re-adopt only for a permanent permission gap.',
  firstSeen: 'the controller has no first-seen time stored for this client',
}

function whyNoAP(c: Client) {
  return c.association_ambiguous
    ? 'multiple managed access points currently report this MAC; no single access point is selected'
    : 'no access point this controller manages is reporting this client. It reached this list through ARP or DHCP, which sees every host on the network — including ones served by equipment oonfeeWRT does not run.'
}

/** The subject cell: state dot, 16 px glyph, name; the state word while offline; Blocked when it is. */
function ClientFace({ client: c }: { client: Client }) {
  return (
    <span className="device-face" data-client={c.mac.toLowerCase()}>
      <span className="ui-status device-face-dot" data-tone={c.online ? 'neutral' : 'critical'}><span className="ui-status-dot" aria-hidden /></span>
      <span className="device-face-glyph"><DeviceGlyph kind={c.connection === 'wireless' ? 'wireless' : 'client'} size={16} /></span>
      <strong className="device-face-name">{c.name || c.mac}</strong>
      {/* The dot is decoration: the state is a word, shown while the client is offline and read out always. */}
      {c.online
        ? <span className="dg-sr-only device-face-state">online</span>
        : <span className="ui-status device-face-state" data-tone="critical"><span className="ui-status-word">offline</span></span>}
      {c.blocked && <span className="device-face-flag">Blocked</span>}
    </span>
  )
}

/**
 * Four neutral bars and the figure. A client no managed access point reports
 * has no reading: it is unknown, never drawn as weak. An offline client has no
 * signal at all: the cell is empty.
 */
function SignalValue({ client: c }: { client: Client }) {
  if (!c.online) return null
  if (c.signal == null) return <Unknown why={c.association_ambiguous ? WHY.signalAmbiguous : WHY.signal} />
  return (
    <span className="inventory-signal">
      <span className="inventory-signal-bars" aria-hidden="true">{[-90, -80, -70, -60].map((threshold, index) =>
        <i key={threshold} data-active={c.signal! >= threshold} style={{ height: 4 + index * 4 }} />)}</span>
      <Quantity text={dbm(c.signal)} />
    </span>
  )
}

function ScopeValue({ client: c }: { client: Client }) {
  if (c.scope === 'local') return <>this network</>
  if (c.scope === 'upstream') {
    return (
      <span style={{ color: 'var(--text-muted)' }}
        title="On the subnet of the interface carrying the default route — a neighbour on the uplink, not a client of this network.">
        upstream
      </span>
    )
  }
  return <Unknown why={WHY.scope} />
}

/**
 * The client panel: Overview, Insights (the 24-hour investigation, full width
 * on request) and Manage (the client's desired policy).
 */
function ClientPanel({
  mac, client, missing, lookupFailed, onRetryLookup, apName, tab, onTab, wide, onWide, onPrevious, onNext, onPinned, focusRow, focusRequest,
  onClose, onSaved, onReviewChanges,
}: {
  mac: string
  client: Client | null
  /** The controller holds no client with this MAC (forgotten, or never seen). */
  missing: boolean
  lookupFailed?: boolean
  onRetryLookup?: () => void
  apName: (client: Client) => string
  tab: ClientTab
  onTab: (tab: ClientTab) => void
  wide: boolean
  onWide: (wide: boolean) => void
  onPrevious?: () => void
  onNext?: () => void
  onPinned: (pinned: boolean) => void
  focusRow: () => boolean
  focusRequest: number
  onClose: () => void
  onSaved: (client: PolicyClient) => void
  onReviewChanges?: () => void
}) {
  const name = client ? client.name || client.mac : mac
  // The top bar names the open client ("Clients / <name>") and links back, which closes this.
  const reportOpen = useContext(OpenPanelContext)
  const closePanel = useRef(onClose)
  closePanel.current = onClose
  useEffect(() => {
    reportOpen({ name, close: () => closePanel.current() })
  }, [name, reportOpen])
  useEffect(() => () => reportOpen(null), [reportOpen])

  const [saving, setSaving] = useState(false)
  const pin = useRef(onPinned)
  pin.current = onPinned
  useEffect(() => {
    pin.current(saving)
  }, [saving])
  // Closed or unmounted mid-save must not leave the list pinned to nothing.
  useEffect(() => () => pin.current(false), [])

  // The outcome of the last save, for this client only.
  const [saved, setSaved] = useState<{ mac: string; text: string } | null>(null)
  // Cancel puts the form back to the stored values.
  const [formRevision, setFormRevision] = useState(0)
  useEffect(() => { setSaved(null); setFormRevision(0) }, [mac])

  const panelProps = {
    name,
    glyph: <DeviceGlyph kind={client?.connection === 'wireless' ? 'wireless' : 'client'} size={20} />,
    meta: client && <>
      <Status value={client.online ? 'online' : 'offline'} />
      {client.online && <span>{client.connection === 'wireless' ? 'Wi-Fi' : 'Connection unknown'}</span>}
      {client.blocked && <span className="device-face-flag">Blocked</span>}
    </>,
    stepper: { noun: 'client', onPrevious: saving ? undefined : onPrevious, onNext: saving ? undefined : onNext },
    onClose,
    focusRow,
    focusRequest,
  }

  if (!client) {
    return (
      <PropertyPanel {...panelProps}>
        {missing
          ? <div role="status" className="panel-vitals-note">The controller holds no client with this MAC. {RETENTION_NOTE}</div>
          : lookupFailed
            ? <div role="alert" className="panel-vitals-note">
                Couldn’t look this client up. <Button onClick={onRetryLookup}>Retry</Button>
              </div>
            : <div role="status" className="panel-vitals-note">Loading…</div>}
      </PropertyPanel>
    )
  }

  const tabs = CLIENT_TABS.map((t) => ({ ...t, href: `/clients?open=${mac}${t.id === 'overview' ? '' : `&tab=${t.id}`}` }))
  const overview = (
    <>
      <PanelSection title="Connection">
        <PropList>
          <PropRow label="State"><Status value={client.online ? 'online' : 'offline'} /></PropRow>
          {client.online && <>
            <PropRow label="Connection">{client.connection === 'wireless' ? 'Wi-Fi' : <Unknown why={WHY.connection} />}</PropRow>
            <PropRow label="Access point">{client.device_id == null ? <Unknown why={whyNoAP(client)} /> : apName(client)}</PropRow>
            <PropRow label="Signal"><SignalValue client={client} /></PropRow>
            <PropRow label="TX retries">{client.tx_retry_pct == null ? <Unknown why={WHY.retry} /> : percent(client.tx_retry_pct, 1)}</PropRow>
          </>}
          <PropRow label="Network"><ScopeValue client={client} /></PropRow>
        </PropList>
      </PanelSection>
      <PanelSection title="Identity">
        <PropList>
          <PropRow label="Name">
            {client.name || <span style={{ color: 'var(--text-secondary)' }}>Unnamed client</span>}
          </PropRow>
          <PropRow label="MAC" copy>{client.mac}</PropRow>
          {client.ipv4 ? <PropRow label="IPv4" copy>{client.ipv4}</PropRow> : <PropRow label="IPv4"><Unknown why={WHY.ip} /></PropRow>}
          {client.fixed_ip && <PropRow label="Fixed IPv4" copy>{client.fixed_ip}</PropRow>}
          {client.group && <PropRow label="Group">{client.group}</PropRow>}
          <PropRow label="Policy">{client.blocked ? 'Blocked' : 'Not blocked'}</PropRow>
        </PropList>
      </PanelSection>
      <PanelSection title="Seen">
        <PropList>
          <PropRow label="First seen">
            {client.first_seen == null
              ? <Unknown why={WHY.firstSeen} />
              : <>{dateTime(client.first_seen)} (<Age seconds={client.first_seen} />)</>}
            <span className="client-prop-note">{RETENTION_NOTE}</span>
          </PropRow>
          <PropRow label="Last seen"><Age seconds={client.last_seen} /></PropRow>
        </PropList>
      </PanelSection>
    </>
  )

  const manage = (
    <PanelSection title="Client policy">
      <div style={{ color: 'var(--text-secondary)', fontSize: 12 }}>
        Block, fixed IP and group are controller desired state. Group membership feeds Object Manager.
      </div>
      {saved && sameMAC(saved.mac, mac) && (
        <div className="client-saved">
          <Banner tone="accent">{saved.text} Preview and Apply are still required.</Banner>
          {onReviewChanges && <Button onClick={onReviewChanges}>Go to Preview / Apply</Button>}
        </div>
      )}
      <ClientPolicyForm
        key={`${mac}:${formRevision}`}
        client={client}
        onBusy={setSaving}
        onCancel={() => { setSaved(null); setFormRevision((n) => n + 1) }}
        onSaved={async (updated) => {
          onSaved(updated)
          setSaved({ mac: updated.mac, text: `${updated.mac} client policy saved as desired state.` })
        }}
      />
    </PanelSection>
  )

  let body: ReactNode = null
  if (tab === 'overview') body = overview
  else if (tab === 'insights') body = <ClientObservability key={mac} client={client} />
  return (
    <PropertyPanel {...panelProps} tabs={tabs} tab={tab} onTab={(next) => { if (isClientTab(next)) onTab(next) }}
      tabsLabel="Client sections" wide={tab === 'insights' && wide} onWide={tab === 'insights' ? onWide : undefined}>
      {body}
      {/* Mounted while hidden: a save that is running keeps its outcome across tab switches. */}
      <div hidden={tab !== 'manage'}>{manage}</div>
    </PropertyPanel>
  )
}
