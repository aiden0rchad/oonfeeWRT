import { useEffect, useRef, useState } from 'react'
import { api } from '../../lib/api'
import type { Client, ClientPage, Facet } from '../../lib/api'
import { Banner, Button, PageHeader, Status, Unknown } from '../../components/ui'
import { ago } from '../../components/Chart'
import { ClientObservability } from '../ClientObservability'
import './clean.css'

const REFRESH_MS = 30_000
// One page, the Full screen's default filters: online clients of this network.
const QUERY = { limit: 100, offset: 0, presence: 'online', connection: '', scope: 'local' }

const facetCount = (facets: Facet[] | null | undefined, value: string): number | undefined =>
  (facets ?? []).find((f) => f.value === value)?.count

/**
 * The Clean view of Client Devices: one page of the clients that are online on
 * this network, as a compact list. Everything the Full screen can filter by
 * stays one click away through `onShowFull`.
 *
 * What a row does not know it does not say: connection is shown as the server
 * reports it (never inferred to be wired) and a missing signal is omitted
 * rather than shown as zero.
 */
export function CleanClients({ onShowFull, openClient = null, onOpenClientHandled }: {
  onShowFull: () => void
  /** A request from outside (the command palette) to open one client's observability. */
  openClient?: Client | null
  /** Called once when `openClient` has been taken, so the caller can clear it. */
  onOpenClientHandled?: () => void
}) {
  const [page, setPage] = useState<ClientPage | null>(null)
  const [error, setError] = useState('')
  const started = useRef(0)
  const applied = useRef(0)
  const [selected, setSelected] = useState<Client | null>(openClient)
  // The row button that opened the panel; every row button by lower-cased MAC;
  // the client shown last; the request already taken. Focus and once-only.
  const opener = useRef<HTMLElement | null>(null)
  const rows = useRef(new Map<string, HTMLElement>())
  const pageRef = useRef<HTMLDivElement>(null)
  const shown = useRef<string | null>(null)
  const takenRequest = useRef<Client | null>(null)
  const handled = useRef(onOpenClientHandled)
  handled.current = onOpenClientHandled

  useEffect(() => {
    // `cancelled` belongs to this effect run alone: once its cleanup has run,
    // nothing this run requested can be applied, even if a later run (React
    // StrictMode's setup/cleanup/setup) is already in flight.
    let cancelled = false
    // Each request takes a number when it starts. A response is used only when
    // it is newer than the newest one already used, so a slow older request
    // can never replace a newer page, whichever order they finish in.
    const load = async () => {
      const generation = ++started.current
      try {
        const next = await api.clients(QUERY)
        if (cancelled || generation <= applied.current) return
        applied.current = generation
        setPage(next)
        // Keep the open client in step with the page, as the Full screen does: a
        // client that left the page stays shown with what is no longer known cleared.
        setSelected((current) => {
          if (current == null) return null
          const now = (next.clients ?? []).find((candidate) =>
            candidate.mac.toLowerCase() === current.mac.toLowerCase())
          if (now) return now
          return {
            ...current,
            connection: 'unknown',
            device_id: undefined,
            signal: undefined,
            tx_retry_pct: undefined,
            association_ambiguous: undefined,
          }
        })
        setError('')
      } catch (e) {
        if (cancelled || generation <= applied.current) return
        applied.current = generation
        // The last good page stays on screen under the error.
        setError(e instanceof Error ? e.message : String(e))
      }
    }
    void load()
    const timer = setInterval(() => void load(), REFRESH_MS)
    return () => {
      clearInterval(timer)
      cancelled = true
    }
  }, [])

  // The panel is already present on the first render when the request is set
  // at mount; this takes a request once, including a later change, and reports it.
  useEffect(() => {
    if (openClient == null) { takenRequest.current = null; return }
    if (takenRequest.current === openClient) return
    takenRequest.current = openClient
    opener.current = null
    setSelected(openClient)
    handled.current?.()
  }, [openClient])

  // ClientObservability hands focus back to what had it when it opened, if that
  // is still there. When nothing real has focus after it closes (opened by a
  // request, the browser did not focus the row on click, or the row is gone),
  // give it to the client's row, else the page heading, never <body>.
  useEffect(() => {
    if (selected !== null) { shown.current = selected.mac.toLowerCase(); return }
    const row = opener.current
    opener.current = null
    const was = shown.current
    shown.current = null
    if (was === null) return
    const active = document.activeElement
    if (active && active !== document.body && active.isConnected) return
    const own = row?.isConnected ? row : rows.current.get(was)
    if (own?.isConnected) { own.focus(); return }
    const heading = pageRef.current?.querySelector('h1')
    if (heading) { heading.tabIndex = -1; heading.focus() }
  }, [selected])

  const open = (client: Client, row: HTMLElement) => {
    opener.current = row
    setSelected(client)
  }

  // The panel sits under the whole list. Bring its top to the top of the view
  // when a client is opened, and again when the list first arrives under an
  // already open panel (a palette request) and pushes it down. Later refreshes
  // leave the reader's scroll position alone.
  const panel = useRef<HTMLDivElement>(null)
  const selectedMAC = selected?.mac ?? null
  const listLoaded = page !== null
  useEffect(() => {
    if (selectedMAC !== null && typeof panel.current?.scrollIntoView === 'function') panel.current.scrollIntoView({ block: 'start' })
  }, [selectedMAC, listLoaded])

  const clients: Client[] = page?.clients ?? []
  // Facet counts honour every filter but their own, so the connection facets
  // already describe the online clients that are listed and the presence facet
  // is the only place the offline remainder is counted.
  const wireless = facetCount(page?.facets?.connection, 'wireless')
  const unknown = facetCount(page?.facets?.connection, 'unknown')
  const offline = facetCount(page?.facets?.presence, 'offline') ?? 0

  return (
    <div ref={pageRef} className="clean-page clean-clients">
      <PageHeader title="Client Devices" purpose="Clients online on this network right now." />
      <p className="clean-counts" aria-label="Client counts">
        <span>{page ? page.total.toLocaleString() : '—'} online</span>
        {wireless !== undefined && <span> · {wireless.toLocaleString()} wireless</span>}
        {unknown !== undefined && <span> · {unknown.toLocaleString()} connection unknown</span>}
      </p>
      {error && <div role="alert"><Banner tone="critical">{error}</Banner></div>}
      {(page?.note || page?.scope_note) && (
        <p className="clean-note">
          {page.note && <span>{page.note}</span>}
          {page.scope_note && <span>{page.scope_note}</span>}
        </p>
      )}
      <section className="clean-section" aria-labelledby="clean-clients-list">
        <h2 id="clean-clients-list">Online clients</h2>
        {page === null ? (
          <p className="clean-empty" role={error ? undefined : 'status'}>
            {error ? 'Clients could not load.' : 'Loading clients…'}
          </p>
        ) : clients.length === 0 ? (
          <p className="clean-empty">No online clients on this network right now.</p>
        ) : (
          <ul className="clean-list" data-columns="clients">
            {clients.map((c) => (
              <li key={c.mac} className="clean-item">
                <button
                  type="button"
                  className="clean-row clean-row-nav"
                  aria-label={`Open observability for ${c.name || c.mac}`}
                  onClick={(event) => open(c, event.currentTarget)}
                  ref={(el) => {
                    const key = c.mac.toLowerCase()
                    if (el) rows.current.set(key, el)
                    else rows.current.delete(key)
                  }}
                >
                  <span className="clean-row-main">
                    <span className="clean-row-status"><Status value={c.online ? 'online' : 'offline'} /></span>{' '}
                    <strong className="clean-row-name">{c.name || c.mac}</strong>{' '}
                    {c.blocked && <span className="clean-flag"><Status value="blocked" /></span>}
                  </span>{' '}
                  <span className="clean-row-meta">
                    <span data-col="address">{c.ipv4 || <Unknown why="no address seen for this client" />}</span>{' '}
                    <span data-col="connection">{c.connection === 'wireless' ? <Status value="wireless" /> : 'connection unknown'}</span>{' '}
                    {typeof c.signal === 'number' && <><span data-col="signal" className="num">{c.signal} dBm</span>{' '}</>}
                    <span data-col="seen">{ago(c.last_seen)}</span>
                  </span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </section>
      <div className="clean-footer">
        {page && <span className="clean-footer-note" role="status">Showing {clients.length.toLocaleString()} of {page.total.toLocaleString()}</span>}
        {offline > 0 && <span className="clean-footer-hint">{offline.toLocaleString()} offline client{offline === 1 ? '' : 's'} not listed</span>}
        <Button onClick={onShowFull}>Show all filters</Button>
      </div>
      {selected && (
        <div ref={panel} className="clean-client-observability" role="region" aria-label="Client observability">
          <ClientObservability key={selected.mac} client={selected} onClose={() => setSelected(null)} />
        </div>
      )}
    </div>
  )
}
