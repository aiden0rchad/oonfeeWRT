import { useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api } from '../lib/api'
import type { Client, ClientPage, Device, PolicyClient } from '../lib/api'
import { Banner, Button, Explained, Status, Unknown } from '../components/ui'
import { PanelSection, PropertyPanel, PropList, PropRow, useWidePanelMode } from '../components/PropertyPanel'
import { DataGrid } from '../components/DataGrid'
import { useColumnPrefs, useUrlFilters } from '../components/gridHooks'
import type { Column } from '../components/DataGrid'
import { bandName, dateTime, dbm, decimal, percent } from '../lib/format'
import { evidenceSentence, evidenceShort, likely, typeOption, whyUnknownType } from '../lib/clientType'
import { Age, Quantity } from '../components/Quantity'
import { focusSubjectRow, OpenPanelContext } from '../lib/pageHeading'
import { ClientObservability } from './ClientObservability'
import { StickyCell, StickyEvidence, useSignalMatrix } from './SignalMatrix'
import type { StickyView } from '../lib/api'
import { ClientPolicyForm } from './ClientPolicyForm'
import { ClientOfflineAlert } from './ClientOfflineAlert'
import type { AlertFeed } from './ClientOfflineAlert'
import { canonicalMac } from '../lib/alerts'
import { DeviceGlyph } from '../components/DeviceGlyph'
import './Inventory.css'

/**
 * The list's filters, the open client (by MAC) and its tab, with their value on
 * a bare URL (`/clients`). `wide=1` shows the Insights tab full width.
 */
const CLIENT_QUERY = { presence: 'online', connection: '', band: '', scope: 'local', type: '', open: '', tab: '', wide: '' }
type FilterKey = 'presence' | 'connection' | 'band' | 'scope' | 'type'
const REFRESH_SECONDS = 30
/** How current an open client's live fields are: read from a current page or lookup, being read, or the latest read failed. */
type LiveState = 'current' | 'checking' | 'failed'

export type ClientTab = 'overview' | 'insights' | 'manage'
const CLIENT_TABS: { id: ClientTab; label: string }[] = [
  { id: 'overview', label: 'Overview' },
  { id: 'insights', label: 'Insights' },
  { id: 'manage', label: 'Manage' },
]
const isClientTab = (value: string): value is ClientTab => CLIENT_TABS.some((t) => t.id === value)
const sameMAC = (a: string, b: string) => a.toLowerCase() === b.toLowerCase()
/** The panel's client is the exact stored MAC. Old databases can hold two rows whose MACs differ only in case, each
 *  with its own name and so its own inferred type, so a page or a lookup is matched by the exact spelling: a filtered
 *  page that holds only the sibling must not stand in for the open client. A spelling typed by hand is resolved once
 *  by the lookup (`lookUp`), which then rewrites the address to the stored spelling. */
const findClient = (rows: Client[], mac: string) => rows.find((c) => c.mac === mac)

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
  owner = false,
  onOpenAlertRule,
  onShowOnTopology,
  alertFeed = null,
}: {
  /** A request from outside (the command palette) to open one client's panel. */
  openClient?: Client | null
  /** Called once when `openClient` has been taken, so the caller can clear it. */
  onOpenClientHandled?: () => void
  /** After a client policy save: where Preview and Apply are. */
  onReviewChanges?: () => void
  /** The signed-in account is the owner, who alone can opt a client into an offline alert. */
  owner?: boolean
  /** Opens an alert rule on Insights → Alerts. */
  onOpenAlertRule?: (id: number) => void
  /** Opens this client on the Topology screen's current map, where it can be pinned even when no router places it. */
  onShowOnTopology?: (mac: string) => void
  /** The shell's minute-by-minute alert result, which keeps an open panel's offline alert current. */
  alertFeed?: AlertFeed | null
} = {}) {
  // Network defaults to the one this controller manages.
  //
  // A gateway's neighbour tables cover every interface, so an unscoped list
  // mixes the operator's devices with whatever is on the other side of the WAN
  // port — measured 11 of 14 on the reference device, including the upstream
  // router itself. Those are not this network's clients by any definition a
  // user has. They stay reachable through the filter rather than being dropped,
  // because "where did my device go" needs an answer that is not silence.
  const [{ presence, connection, band, scope, type, open, tab, wide }, setQuery] = useUrlFilters(CLIENT_QUERY)
  const [limit, setLimit] = useState(500)
  const [offset, setOffset] = useState(0)
  const [loaded, setLoaded] = useState<{ query: string; page: ClientPage; at: number; stamp: number } | null>(null)
  const [failure, setFailure] = useState<{ query: string; message: string } | null>(null)
  const requestGeneration = useRef(0)
  const inFlight = useRef<{ query: string; generation: number } | null>(null)
  const [colPrefs, setColPrefs] = useColumnPrefs('clients')
  // Only to turn the AP id on a client row into a name. Fetched once rather
  // than per refresh: the client list reloads every 30s and the fleet roster
  // does not change on that timescale.
  const [devices, setDevices] = useState<Device[]>([])
  const pageRef = useRef<HTMLDivElement>(null)
  // Phase 31: the sticky verdicts, read from stored signals; reads no router. A failure keeps the column out rather
  // than over the client list, and the panel says the inference could not be read.
  const signal = useSignalMatrix()
  const stickyOf = (mac: string): StickyView | undefined | null => {
    // A failed refresh withholds every verdict rather than keep an undated one: the panel says it could not be read.
    if (signal.err) return undefined
    if (!signal.matrix) return null
    return signal.matrix.clients.find((c) => c.mac === mac.toLowerCase())?.sticky ?? null
  }
  const stickyOn = signal.matrix?.setting.rssi_dbm != null

  // The open client. The URL holds its MAC; `subject` holds its last known
  // record, so a client that drops off the loaded page (it went offline, a
  // filter changed) keeps its panel, degraded to what is still known.
  const requestedAtMount = useRef(openClient)
  const openMAC = open || requestedAtMount.current?.mac || ''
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
  const panelOpen = useRef(false)
  panelOpen.current = openMAC !== ''

  const show = useCallback((mac: string | null, nextTab: ClientTab | '' = '', nextWide = false) => {
    requestedAtMount.current = null
    setQuery({
      open: mac === null ? '' : mac,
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
      // A search result, not a current record: who the client is, while its
      // own record is read (as for a row kept after a failed refresh). The
      // client already open keeps its record, which is at least as new.
      if (!subjectRef.current || subjectRef.current.mac !== openClient.mac) {
        setSubject(openClient)
        setChecking(openClient.mac)
      }
      show(openClient.mac)
    }
    handled.current?.()
  }, [openClient, show])

  // Focus goes back to the open client's row (see focusSubjectRow for a client with no row on this page).
  const focusRow = useCallback(() => {
    const page = pageRef.current
    if (!page) return false
    const mac = shown.current
    const own = Array.from(page.querySelectorAll<HTMLElement>('[data-client]'))
      .find((el) => el.dataset.client === mac)?.closest<HTMLElement>('tr[data-row]')
    return focusSubjectRow(page, own ?? null, panelOpen.current)
  }, [])

  // Bind every response to the exact page and filters that started it. A slow
  // periodic refresh must not replace a newer filtered page when it completes.
  const query = JSON.stringify([limit, offset, presence, connection, band, scope, type])
  // The open client, for the refresh below; and whether it has already left the page.
  const subjectRef = useRef<Client | null>(null)
  subjectRef.current = openMAC && subject && subject.mac === openMAC ? subject : null
  // The open client whose own record could not be read on the latest refresh;
  // '' when it was read. Its panel then says so instead of a reason for no band.
  const [bandRefreshFailed, setBandRefreshFailed] = useState('')
  // One order for every response that can update the open panel: list pages
  // and lookups by MAC take a stamp from one counter when they START, and the
  // panel takes a response only if it started after the last one it took for
  // the same client, kept per MAC across closing and reopening. A slow page
  // can then never restore what a newer lookup replaced, nor an older lookup
  // what a newer page or lookup said.
  const requestStamp = useRef(0)
  const answers = useRef(new Map<string, number>())
  // The open client whose record on screen is identity only (a row kept after
  // a failed refresh, an older row than its last answer, a client that left
  // the page, a search result) while its own is read; null when none is.
  // `after` is the last stamp issued when the check began: only a response
  // started later can end it, so an earlier lookup still in flight cannot
  // clear it. Each new check is a new object, and the effect below reads it
  // by MAC again. A palette request at mount starts that way, so its first
  // paint is not current. The ref is the same value, for responses that
  // arrive before the next render.
  const initialCheck = useRef(openClient ? { mac: openClient.mac, after: 0 } : null).current
  const [checking, setCheckingState] = useState<{ mac: string; after: number } | null>(initialCheck)
  const checkingRef = useRef(initialCheck)
  const setChecking = useCallback((mac: string | null) => {
    const next = mac ? { mac, after: requestStamp.current } : null
    checkingRef.current = next
    setCheckingState(next)
  }, [])
  // Whether the open client was on the latest page that answered, so leaving
  // it (offline under "online", roamed out of a band filter) is noticed.
  const onPage = useRef('')
  // A link to a client that is not on this page (offline, another network, a
  // later page), or opened while the list itself cannot be read: looked up once
  // over every client the controller still holds. Only an answer is
  // remembered: a failure is tried again and never read as "no such client".
  const [missing, setMissing] = useState('')
  const [lookupFailed, setLookupFailed] = useState('')
  const [lookupAttempt, setLookupAttempt] = useState(0)
  const lookedUp = useRef('')
  const openRef = useRef(openMAC)
  openRef.current = openMAC
  const takeAnswer = useCallback((mac: string, stamp: number) => {
    if (openRef.current !== mac) return false
    const key = mac
    const check = checkingRef.current
    if (check && check.mac === key && stamp <= check.after) return false
    if (stamp <= (answers.current.get(key) ?? 0)) return false
    answers.current.set(key, stamp)
    return true
  }, [])
  // The one lookup by MAC for the open client, whatever started it: a link to
  // a client with no record ('open'), a record that is identity only
  // ('recheck'), or the refresh of an open client the page does not carry
  // ('refresh').
  const lookUp = useCallback((mac: string, mode: 'open' | 'recheck' | 'refresh') => {
    const stamp = ++requestStamp.current
    // The row is still who the client is; only what it said live is gone.
    const withdraw = () => setSubject((c) => (c && c.mac === mac ? withoutLiveEvidence(c) : c))
    api.clients({ all: true, mac })
      .then((all) => {
        if (!takeAnswer(mac, stamp)) return
        // A spelling typed by hand names the one stored row it matches regardless of case; the address then takes
        // the stored spelling, which every later page and lookup matches exactly. Two such rows name neither.
        const loose = (all.clients ?? []).filter((c) => sameMAC(c.mac, mac))
        const found = findClient(all.clients ?? [], mac) ?? (loose.length === 1 ? loose[0] : undefined)
        setChecking(null)
        setBandRefreshFailed('')
        setLookupFailed('')
        if (found && found.mac !== mac) { setSubject(found); setQuery({ open: found.mac }); return }
        if (found) { setSubject(found); return }
        // The controller holds no such client any more (forgotten): say so, never a cleared row as current.
        lookedUp.current = mac
        setMissing(mac)
        setSubject((c) => (c && c.mac === mac ? null : c))
      })
      .catch(() => {
        if (!takeAnswer(mac, stamp)) return
        setChecking(null)
        if (mode === 'open') { setLookupFailed(mac); return }
        setBandRefreshFailed(mac)
        withdraw()
      })
  }, [takeAnswer, setChecking, setQuery])
  const load = useCallback(async () => {
    if (inFlight.current?.query === query) return
    const generation = ++requestGeneration.current
    inFlight.current = { query, generation }
    const stamp = ++requestStamp.current
    try {
      const next = await api.clients({ limit, offset, presence, connection, band, scope, type })
      if (generation !== requestGeneration.current) return
      setLoaded({ query, page: next, at: Math.floor(Date.now() / 1000), stamp })
      const mac = openRef.current
      const row = mac ? findClient(next.clients ?? [], mac) : undefined
      const wasOnPage = mac !== '' && onPage.current === mac
      onPage.current = row ? mac : ''
      if (row) {
        if (takeAnswer(mac, stamp)) {
          setSubject(row)
          setChecking(null)
          setBandRefreshFailed('')
        }
      } else if (subjectRef.current) {
        // The open client, when it is not on this page: its own record, so the
        // panel's band and its reason move together with what the controller
        // says now. A client that has just left the page (it went offline
        // under the default "online" filter, or roamed out of a band filter)
        // is identity only until then, since this page says its row no longer
        // holds; one already off the page keeps its last answer meanwhile.
        if (wasOnPage) setChecking(subjectRef.current.mac)
        else lookUp(subjectRef.current.mac, 'refresh')
      }
      setFailure(null)
    } catch (e) {
      if (generation !== requestGeneration.current) return
      // A same-query refresh keeps its last good page. A page fetched with
      // different filters is hidden below because it does not answer this query.
      setFailure({ query, message: e instanceof Error ? e.message : String(e) })
      // The open client's record is no longer current: identity only while
      // its own is read (the recheck below).
      if (subjectRef.current) setChecking(subjectRef.current.mac)
    } finally {
      if (inFlight.current?.generation === generation) inFlight.current = null
    }
  }, [limit, offset, presence, connection, band, scope, type, query, lookUp, takeAnswer, setChecking])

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

  // The open client's record: the newest answer the panel took (a page or a
  // lookup by MAC, in the order they started), else what is still known.
  // `listed` is only the grid's selected row.
  const listed = openMAC && err === '' ? findClient(rows, openMAC) : undefined
  const record = subject && openMAC && subject.mac === openMAC ? subject : null
  const recheck = checking !== null && checking.mac === openMAC
  useEffect(() => {
    if (checking && checking.mac === openMAC) lookUp(openMAC, 'recheck')
  }, [checking, openMAC, lookUp])
  useEffect(() => {
    if (!openMAC || (!page && err === '') || record || lookedUp.current === openMAC) return
    lookUp(openMAC, 'open')
  }, [openMAC, record, page, err, lookupAttempt, lookUp])
  // How current the open record's live fields are: from a current page or
  // lookup, being read, or unread because the latest read failed.
  const live: LiveState = recheck ? 'checking' : bandRefreshFailed !== '' && bandRefreshFailed === openMAC ? 'failed' : 'current'

  // Every way of opening a row (click, keyboard, stepping, following) comes
  // through here. A row is as current as its page: after a failed refresh the
  // page on screen is the last good one, and a page older than the last answer
  // the panel took for this client (while it was open before) is older than
  // what the panel said. Either way its row gives the client's identity and
  // policy but not its live fields, and its own record is read by MAC. The
  // record already open for the same client is kept.
  const adopt = (c: Client | null) => {
    if (c == null) { setSubject(null); return }
    if (subject && subject.mac === c.mac && c.mac === openMAC) return
    const mac = c.mac
    const pageStamp = loaded?.stamp ?? 0
    setSubject(c)
    onPage.current = mac
    if (err !== '' || (answers.current.get(mac) ?? 0) > pageStamp) { setChecking(mac); return }
    answers.current.set(mac, pageStamp)
    setChecking(null)
    setBandRefreshFailed('')
  }

  const [order, setOrder] = useState<string[]>([])
  const onOrder = useCallback((drawn: Client[]) => setOrder(drawn.map((c) => c.mac)), [])
  const at = openMAC ? order.indexOf(openMAC) : -1
  const step = (delta: -1 | 1) => {
    const target = order[at + delta]
    return at < 0 || target === undefined ? undefined : () => {
      if (pinned.current) return
      adopt(rows.find((c) => c.mac === target) ?? null)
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
    { key: 'band', header: 'Band', width: 92, render: (c) => <BandValue client={c} />, sortBy: (c) => c.band ?? '' },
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
      key: 'type',
      header: 'Inferred type',
      // The longest face, "Likely smart-home device, by vendor", whole at default text size: 240 px plus the padding.
      width: 264,
      priority: 2,
      render: (c) => <TypeValue client={c} />,
      // Guesses by kind; unknown last in either direction.
      sortBy: (c) => c.inferred_type?.kind ?? 'unknown',
      sortLast: (c) => !c.inferred_type || c.inferred_type.kind === 'unknown',
    },
    {
      key: 'first',
      header: 'First seen',
      kind: 'age',
      priority: 3,
      render: (c) => c.first_seen == null ? <Unknown why={WHY.firstSeen} /> : <Age seconds={c.first_seen} />,
      sortBy: (c) => c.first_seen ?? 0,
    },
    ...(stickyOn ? [{
      key: 'sticky',
      header: 'Sticky (inferred)',
      width: 172,
      priority: 2 as const,
      render: (c: Client) => {
        if (!c.online) return null
        const v = stickyOf(c.mac)
        return v === null ? <Unknown label="Not judged" why="No access point reported this client, so it is not judged." /> : <StickyCell view={v} />
      },
      sortBy: (c: Client) => {
        const s = stickyOf(c.mac)?.state
        return s === 'sticky' ? 0 : s === 'weak_no_alternative' ? 1 : s === 'weak_short' ? 2 : 3
      },
    } satisfies Column<Client>] : []),
  ]

  return (
    <div ref={pageRef} className="inventory-page">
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
          if (pinned.current && c.mac !== openMAC) return
          adopt(c)
          show(c.mac, c.mac === openMAC ? panelTab : '', c.mac === openMAC && panelWide)
          setFocusRequest((n) => n + 1)
        }}
        // The counts come from an aggregate over the whole filtered
        // table rather than from the rows on screen.
        filters={{
          counted: 'all',
          fields: [
            { key: 'scope', label: 'Network', options: page?.facets.scope ?? [], selected: scope, onChange: setFilter('scope') },
            { key: 'presence', label: 'Presence', options: page?.facets.presence ?? [], selected: presence, onChange: setFilter('presence'), optionLabel: presenceOption },
            { key: 'connection', label: 'Connection', options: page?.facets.connection ?? [], selected: connection, onChange: setFilter('connection') },
            { key: 'band', label: 'Band', options: page?.facets.band ?? [], selected: band, onChange: setFilter('band'), optionLabel: bandOption },
            { key: 'type', label: 'Inferred type', options: page?.facets.type ?? [], selected: type, onChange: setFilter('type'), optionLabel: typeOption },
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
        list={{
          state: { header: 'State', render: (c) => <Presence online={c.online} /> },
          // DataGrid draws two facts; on a flagged row the signal and the flag take a third, full-width line (the row
          // grows: rowsWrap), so the flag is never clipped. The other verdicts stay in the panel.
          facts: ['ip', stickyOn ? { header: 'Signal', render: (c: Client) => {
            const v = c.online ? stickyOf(c.mac) : null
            return v?.state === 'sticky'
              ? <span className="sticky-fact"><SignalValue client={c} /> · <StickyCell view={v} /></span>
              : <SignalValue client={c} />
          } } : 'signal'],
        }}
        rowsWrap={stickyOn ? (c) => String(c.online && stickyOf(c.mac)?.state === 'sticky') : undefined}
        empty="No clients seen yet. The inventory is built from the baseline poll, so it fills in within a minute of a device coming online."
        panel={{
          key: listed?.mac ?? null,
          docked: mode === 'docked',
          onFollow: (c) => {
            if (pinned.current) return
            adopt(c)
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
          live={live}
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
          owner={owner}
          sticky={stickyOf(openMAC)}
          onOpenAlertRule={onOpenAlertRule}
          onShowOnTopology={onShowOnTopology}
          alertFeed={alertFeed}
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

/** A client record with every live measurement withdrawn, band reason included: what an off-page client's panel
 *  shows when its current record could not be read, so an old band or an old reason for none is never left standing. */
function withoutLiveEvidence(c: Client): Client {
  return {
    ...c,
    connection: 'unknown',
    device_id: undefined,
    signal: undefined,
    tx_retry_pct: undefined,
    association_ambiguous: undefined,
    band: undefined,
    band_unknown: undefined,
  }
}

/** Why a cell reads "—". Each says what is not known and why, never just that it is missing. */
const WHY = {
  ip: 'no address seen for this client',
  connection: 'no access point this controller manages currently reports this client. Association is read from hostapd on every baseline poll; absence of wireless evidence is still not evidence of a cable.',
  signal: "no access point this controller manages is reporting this client, so nothing has measured its signal. Associated clients are read from hostapd on every poll — a client on another network's access point will never have a reading here.",
  signalAmbiguous: 'multiple managed AP or BSS observations currently report this MAC, so no single RSSI is attributed',
  retry: "the retry rate is the one radio figure hostapd does not report, so it comes from the focused poll tier. Open this client's access point from the Devices screen to start one; the figure appears after the next five-minute flush.",
  scope: 'placement is unknown because no address was seen, the address matched none of the successfully read subnets, a device\'s network-interface or installed-route evidence could not be read, or no gateway is adopted and this device is only a neighbour of an access point, so it may be a wired client or the router. Open Devices and check ‘What the controller cannot read here’; re-probe transient failures and re-adopt only for a permanent permission gap.',
  firstSeen: 'the controller has no first-seen time stored for this client',
  // Band, by the controller's band_unknown reason. Short enough to print in the panel as well as the tooltip.
  band: "No access point this controller manages reported this client at the latest check, so no band is known.",
  bandHistory: "No access point reported this client at the latest check. Its Wi‑Fi readings come from earlier checks, which do not say which band it was on.",
  bandAmbiguous: 'The latest check found this client on more than one Wi‑Fi connection.',
  bandIncomplete: "The latest check of the access point reporting this client didn't reach all of its Wi‑Fi networks, so the band isn't certain.",
  bandUnjoined: "The latest Wi‑Fi report couldn't be matched to a known band.",
  bandExpired: "The access point's radio information is out of date. The band will appear once a later check confirms the connection.",
  bandRefreshFailed: "Couldn't refresh this client's band. The controller will try again on the next refresh.",
  liveFailed: "Couldn't read this client's current connection. Its connection, access point, signal and band are hidden until a later refresh reads them.",
}

function whyNoAP(c: Client) {
  return c.association_ambiguous
    ? 'multiple managed access points currently report this MAC; no single access point is selected'
    : 'no access point this controller manages is reporting this client. It reached this list through ARP or DHCP, which sees every host on the network — including ones served by equipment oonfeeWRT does not run.'
}

/** Presence labels for the filter, as the rows word them: no fresh sighting is not proof that a client is gone. */
function presenceOption(value: string) {
  return value === 'offline' ? 'No current sighting' : value
}

/** Band labels for the filter: the stored codes are not words. "unknown" also
 *  counts offline clients, whose cells are blank, so it names what they share. */
function bandOption(value: string) {
  return bandName(value) ?? (value === 'unknown' ? 'No current band' : value)
}

function whyNoBand(c: Client) {
  switch (c.band_unknown) {
    case 'ambiguous': return WHY.bandAmbiguous
    case 'incomplete_read': return WHY.bandIncomplete
    case 'unjoined': return WHY.bandUnjoined
    case 'expired': return WHY.bandExpired
    case 'no_live_association': return c.connection === 'wireless' ? WHY.bandHistory : WHY.band
  }
  // A controller from before the reason existed: the closest the row itself can say.
  return c.connection !== 'wireless' ? WHY.band : c.association_ambiguous ? WHY.bandAmbiguous : WHY.bandUnjoined
}

/**
 * The band of the client's one current association. Offline: empty, it does
 * not apply. Otherwise a band or "—" with the reason it is not known (printed
 * in full where `inline`); never a band inferred from signal or from the
 * access point's other radios.
 */
function BandValue({ client: c, inline = false }: { client: Client; inline?: boolean }) {
  if (!c.online) return null
  const name = bandName(c.band)
  if (name) return <Quantity text={name} />
  return <Unknown why={whyNoBand(c)} inline={inline} />
}

/**
 * The inferred type: a glyph, "Likely …" and the evidence it came from, never
 * the kind alone. Unknown is the hollow unknown mark and the word, never a
 * guess. In the table the full evidence, or the reason, opens on hover, focus
 * or a tap, as an unknown's reason does; `inline` (the panel) prints it.
 */
function TypeValue({ client: c, inline = false }: { client: Client; inline?: boolean }) {
  const t = c.inferred_type
  if (!t || t.kind === 'unknown') {
    const why = whyUnknownType(t)
    const face = (
      <span className="client-type" data-evidence="none">
        <span className="client-type-glyph"><i className="client-type-hollow" /></span>
        <span className="client-type-kind">Unknown</span>
      </span>
    )
    return inline
      ? <span className="client-type-detail">{face}<Unknown why={why} inline /></span>
      : <Explained label="Unknown" why={why}>{face}</Explained>
  }
  const why = evidenceSentence(t)
  const face = (
    <span className="client-type" data-evidence={t.evidence}>
      <span className="client-type-glyph"><DeviceGlyph kind={t.kind} size={16} strokeWidth={6} /></span>
      <span className="client-type-kind">{likely(t.kind)}</span>
      <span className="client-type-evidence"><span className="dg-sr-only">, </span>{evidenceShort(t)}</span>
    </span>
  )
  if (!inline) return <Explained label={`${likely(t.kind)}, ${evidenceShort(t)}`} why={why} inferred>{face}</Explained>
  return <span className="client-type-detail">{face}<span className="unknown-inline">{why}</span></span>
}

/** The subject cell: state dot, 16 px glyph, name; the state word while offline; Blocked when it is. */
function ClientFace({ client: c }: { client: Client }) {
  return (
    <span className="device-face" data-client={c.mac}>
      <span className="ui-status device-face-dot" data-tone={c.online ? 'neutral' : 'unknown'}><span className="ui-status-dot" aria-hidden /></span>
      <span className="device-face-glyph"><DeviceGlyph kind={c.connection === 'wireless' ? 'wireless' : 'client'} size={16} /></span>
      <strong className="device-face-name">{c.name || c.mac}</strong>
      {/* The dot is decoration: the state is words, shown while there is no current sighting and read out always.
        * No sighting is not "offline": the device that would see the client may be the one that cannot be read. */}
      {c.online
        ? <span className="dg-sr-only device-face-state">online</span>
        : <span className="ui-status device-face-state" data-tone="unknown" title="No current sighting"><span className="ui-status-word">No current sighting</span></span>}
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
 * Presence in the panel, which also shows the offline alert: no fresh sighting is not proof that a client is gone
 * (nobody may be able to look), so it is a neutral "No current sighting", never a red "offline".
 */
function Presence({ online }: { online: boolean }) {
  return online ? <Status value="online" /> : <Status value="offline" word="No current sighting" tone="unknown" />
}

/**
 * The client panel: Overview, Insights (the 24-hour investigation, full width
 * on request) and Manage (the client's desired policy).
 */
function ClientPanel({
  mac, client, missing, lookupFailed, live = 'current', onRetryLookup, apName, tab, onTab, wide, onWide, onPrevious, onNext, onPinned, focusRow, focusRequest,
  onClose, onSaved, onReviewChanges, owner, onOpenAlertRule, onShowOnTopology, alertFeed, sticky,
}: {
  mac: string
  client: Client | null
  /** The controller holds no client with this MAC (forgotten, or never seen). */
  missing: boolean
  lookupFailed?: boolean
  /** Whether the record's live fields (presence, connection, AP, signal, band, retries) are current. */
  live?: LiveState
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
  owner: boolean
  onOpenAlertRule?: (id: number) => void
  onShowOnTopology?: (mac: string) => void
  alertFeed: AlertFeed | null
  /** The client's inferred sticky verdict; undefined when it could not be read, null when there is none to show. */
  sticky?: StickyView | null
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
    glyph: <DeviceGlyph kind={live === 'current' && client?.connection === 'wireless' ? 'wireless' : 'client'} size={20} />,
    meta: client && <>
      {live === 'current'
        ? <>
            <Presence online={client.online} />
            {client.online && <span>{client.connection === 'wireless' ? 'Wi-Fi' : 'Connection unknown'}</span>}
          </>
        : <span>{live === 'checking' ? 'Checking…' : 'Not current'}</span>}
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
        {live === 'checking' && <div role="status" className="panel-vitals-note">Checking this client’s current connection…</div>}
        {live === 'failed' && <div role="alert" className="panel-vitals-note">{WHY.liveFailed}</div>}
        <PropList>
          {live === 'current'
            ? <PropRow label="State"><Presence online={client.online} /></PropRow>
            : <PropRow label="State">
                <span style={{ color: 'var(--text-secondary)' }}>
                  Last observed {client.online ? 'online' : 'with no current sighting'}, <Age seconds={client.last_seen} />
                </span>
              </PropRow>}
          {live === 'current' && client.online && <>
            <PropRow label="Connection">{client.connection === 'wireless' ? 'Wi-Fi' : <Unknown why={WHY.connection} />}</PropRow>
            <PropRow label="Access point">{client.device_id == null ? <Unknown why={whyNoAP(client)} /> : apName(client)}</PropRow>
            <PropRow label="Signal"><SignalValue client={client} /></PropRow>
            <PropRow label="Band"><BandValue client={client} inline /></PropRow>
            <PropRow label="TX retries">{client.tx_retry_pct == null ? <Unknown why={WHY.retry} /> : percent(client.tx_retry_pct, 1)}</PropRow>
          </>}
          {live !== 'current' && (
            <PropRow label="Band">
              {live === 'checking'
                ? <span style={{ color: 'var(--text-muted)' }}>Checking…</span>
                : <Unknown why={WHY.bandRefreshFailed} inline />}
            </PropRow>
          )}
          <PropRow label="Network"><ScopeValue client={client} /></PropRow>
        </PropList>
        {onShowOnTopology && (
          <div className="client-panel-actions">
            <Button onClick={() => onShowOnTopology(canonicalMac(client.mac))}>Show on topology map</Button>
          </div>
        )}
      </PanelSection>
      {client.online && <StickyEvidence view={sticky} />}
      <PanelSection title="Identity">
        <PropList>
          <PropRow label="Name">
            {client.name || <span style={{ color: 'var(--text-secondary)' }}>Unnamed client</span>}
          </PropRow>
          <PropRow label="MAC" copy>{client.mac}</PropRow>
          <PropRow label="Inferred type"><TypeValue client={client} inline /></PropRow>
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
          </PropRow>
          <PropRow label="Last seen"><Age seconds={client.last_seen} /></PropRow>
        </PropList>
        <p className="client-prop-note">{RETENTION_NOTE}</p>
      </PanelSection>
      <ClientOfflineAlert key={canonicalMac(client.mac)} mac={client.mac} name={client.name} owner={owner} feed={alertFeed} onOpenRule={onOpenAlertRule} />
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
          {onReviewChanges && <Button onClick={onReviewChanges}>Review changes</Button>}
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
