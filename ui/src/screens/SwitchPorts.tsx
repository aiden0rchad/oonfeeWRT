import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, Ref } from 'react'
import { api, ApiError } from '../lib/api'
import type { SwitchPort, SwitchPortsResult } from '../lib/api'
import { rate, volume } from '../lib/format'
import { Banner, Button, Unknown } from '../components/ui'
import { Age } from '../components/Quantity'
import { Trend } from '../components/Trend'
import { alignChartPoints, TimeChart } from '../components/Chart'
import './SwitchPorts.css'

/**
 * A switch drawn as its ports (design direction 4.7, D17): a schematic front panel in the order the controller holds
 * (name order unless the owner set one), drawn by link state only, a legend of the states present, chips, and a table.
 * Nothing here reads a router: the controller answers from the reads its polls already took.
 */

type Link = SwitchPort['link']
const LINK_WORD: Record<Link, string> = { up: 'Link up', down: 'No link', disabled: 'Disabled', unknown: 'Unknown' }
const LINK_ORDER: Link[] = ['up', 'down', 'disabled', 'unknown']
/** Full width at /devices/<id>/ports: the same view with room for a long front panel and an unfolded table. */
export function SwitchPortsPage({ deviceID, deviceName, canOrder, onBack }: {
  deviceID: number
  /** From the device list; absent while it loads or when no device has the id. */
  deviceName?: string
  canOrder: boolean
  /** Back to the device's panel on its Ports tab. */
  onBack: () => void
}) {
  const back = `/devices?open=${deviceID}&tab=ports`
  return (
    <div className="ports-page">
      <div className="ports-page-head">
        <a className="ports-page-back" href={back} onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          event.preventDefault()
          onBack()
        }}>Back to {deviceName ?? 'the device'}</a>
        <h2>{deviceName ? `${deviceName}: ports` : 'Ports'}</h2>
      </div>
      <SwitchPortsView deviceID={deviceID} full canOrder={canOrder} />
    </div>
  )
}

/** The ports are read every five minutes; the view asks the controller again each minute while it is shown. */
const REFRESH_MS = 60_000

function portLabel(port: SwitchPort) {
  return `${port.name}${port.wan ? ' (WAN)' : ''}${port.upstream ? ', towards the internet' : ''}, ${LINK_WORD[port.link].toLowerCase()}`
}

/** Seconds on a monotonic clock: a change to the system clock cannot stretch or cut a reading's life. */
const monotonic = () => performance.now() / 1000

/**
 * A held result no newer answer has replaced. Each known port carries how long its state stays fresh as of the
 * controller's answer (`fresh_for_seconds`, a duration, so no clock difference matters); once that much time has passed
 * here, on a monotonic clock, the port is shown as unknown, whether the controller has stopped answering or a request
 * is still outstanding. It errs early by the answer's time in transit, never late.
 */
function expireRetained(result: SwitchPortsResult, receivedAt: number, now: number): SwitchPortsResult {
  const held = now - receivedAt
  const expired = (p: SwitchPort) => p.link !== 'unknown' && p.fresh_for_seconds != null && held > p.fresh_for_seconds
  if (!result.ports.some(expired)) return result
  return {
    ...result,
    state: 'stale',
    reason: 'The controller has not given a newer reading, and the last one is too old to show these ports as known.',
    ports: result.ports.map((p) => expired(p)
      ? { ...p, link: 'unknown', link_reason: 'This reading is too old to rely on.', fresh_for_seconds: undefined, rx_rate: null, tx_rate: null }
      : p),
  }
}

export function SwitchPortsView({ deviceID, full = false, canOrder = false, onOpenFull }: {
  deviceID: number
  /** Full width at /devices/<id>/ports rather than the 440 px panel tab. */
  full?: boolean
  /** Admin or owner: may set the port order (saved on the controller only). */
  canOrder?: boolean
  /** Opens the full-width view; absent on the full-width view itself. */
  onOpenFull?: () => void
}) {
  const [result, setResult] = useState<SwitchPortsResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [selected, setSelected] = useState<string | null>(null)
  const [hovered, setHovered] = useState<string | null>(null)
  const [active, setActive] = useState<string | null>(null)
  const [filter, setFilter] = useState<Link | null>(null)
  const [editing, setEditing] = useState(false)
  const [announce, setAnnounce] = useState('')
  // The reading ages whether or not a request is outstanding: past its limit no port is shown as known.
  const [now, setNow] = useState(monotonic)
  const [receivedAt, setReceivedAt] = useState(monotonic)
  const generation = useRef(0)
  const editButton = useRef<HTMLButtonElement>(null)
  const chart = useRef<HTMLElement>(null)

  /** Resolves true when this request's answer was taken. */
  const load = useCallback((signal?: AbortSignal): Promise<boolean> => {
    const mine = ++generation.current
    return api.switchPorts(deviceID, signal).then((next) => {
      if (mine !== generation.current) return false
      const at = monotonic()
      setResult(next)
      setError(null)
      setReceivedAt(at)
      setNow(at)
      return true
    }).catch((e: unknown) => {
      if (mine !== generation.current || (e instanceof DOMException && e.name === 'AbortError')) return false
      setError(e instanceof Error ? e.message : String(e))
      return false
    })
  }, [deviceID])

  useEffect(() => {
    const controller = new AbortController()
    setResult(null)
    setError(null)
    setSelected(null)
    setFilter(null)
    setEditing(false)
    load(controller.signal)
    const timer = window.setInterval(() => { if (!document.hidden) load() }, REFRESH_MS)
    // Every 5 s, so a port turns unknown at most 5 s after its reading runs out.
    const clock = window.setInterval(() => setNow(monotonic()), 5_000)
    return () => { controller.abort(); window.clearInterval(timer); window.clearInterval(clock); generation.current++ }
  }, [load])

  if (error && !result) {
    return (
      <div role="alert" className="ports-load-error">
        <Banner tone="critical">The ports could not be loaded: {error}</Banner>
        <Button onClick={() => load()}>Retry</Button>
      </div>
    )
  }
  if (!result) return <div role="status" className="panel-vitals-note">Loading ports…</div>

  const shownResult = expireRetained(result, receivedAt, now)
  const expired = shownResult !== result
  const ports = shownResult.ports
  const highlighted = hovered ?? active
  const selectedPort = ports.find((p) => p.key === selected)
  const closeEditor = (saved: boolean) => {
    setEditing(false)
    if (saved) load()
    requestAnimationFrame(() => editButton.current?.focus())
  }
  // A port picked on the drawing that the table's filter hides: show every row rather than hide the selection.
  const selectFromPanel = (key: string | null) => {
    setSelected(key)
    const port = ports.find((p) => p.key === key)
    if (port && filter && port.link !== filter) {
      setFilter(null)
      setAnnounce(`Showing all ports, so ${port.name} is in the table.`)
    }
  }
  return (
    <div className="ports" data-full={full || undefined}>
      {(error || expired) && (
        <div className="ports-load-error">
          <Banner tone="warning">
            {error ? `The last refresh failed (${error}). ` : ''}
            {expired ? 'No newer reading has arrived, and ports whose last reading is too old now show as unknown.' : 'What follows is the last reading the controller gave.'}
          </Banner>
          <Button onClick={() => load()}>Retry</Button>
        </div>
      )}
      <p className="ports-visually-hidden" aria-live="polite">{announce}</p>
      <PortsHeader result={shownResult} onOpenFull={onOpenFull} />
      {ports.length > 0 && (
        <>
          <FrontPanel
            ports={ports}
            selected={selected}
            highlighted={highlighted}
            onSelect={selectFromPanel}
            onHover={setHovered}
            onActive={setActive}
            custom={shownResult.order.custom}
          />
          <Legend ports={ports} />
          {selectedPort && selectedPort.link === 'unknown' && (
            <p className="ports-note" aria-live="polite">{selectedPort.name}: unknown. {selectedPort.link_reason}</p>
          )}
          <OrderNote result={shownResult} canOrder={canOrder} editing={editing} onEdit={() => setEditing(true)} editButton={editButton} />
          {editing && (
            <OrderEditor
              deviceID={deviceID}
              result={shownResult}
              onDone={closeEditor}
              onConflict={() => load()}
            />
          )}
          <PortTable
            ports={ports}
            swconfig={shownResult.kind === 'swconfig'}
            filter={filter}
            onFilter={setFilter}
            selected={selected}
            highlighted={highlighted}
            onSelect={setSelected}
            onHover={setHovered}
            onViewTraffic={() => {
              chart.current?.scrollIntoView?.({ block: 'start' })
              chart.current?.focus()
            }}
          />
          {selectedPort && <PortChart port={selectedPort} ref={chart} />}
        </>
      )}
    </div>
  )
}

/** The read's state in words: when it was read, and anything that keeps a port's state from being known. */
function PortsHeader({ result, onOpenFull }: { result: SwitchPortsResult; onOpenFull?: () => void }) {
  const source = result.kind === 'dsa' ? 'DSA switch ports' : result.kind === 'swconfig' ? 'swconfig switch' : null
  const minutes = Math.round(result.interval_seconds / 60)
  const tone = result.state === 'access_needed' || result.state === 'unreadable' ? 'critical'
    : result.state === 'stale' || result.state === 'partial' || result.state === 'unknown' ? 'warning' : null
  return (
    <div className="ports-head">
      <div className="ports-head-line">
        <span>
          {source && <>{source} · </>}
          {result.read_at
            ? <Age seconds={result.read_at} prefix="Read " />
            : result.state === 'waiting' || result.state === 'paused' ? 'Not read yet'
              : result.state === 'access_needed' || result.state === 'unreadable' ? 'Port status is unknown' : 'Port status hasn\u2019t been read yet'}
          {minutes > 0 && <> · read every {minutes} min</>}
        </span>
        {onOpenFull && result.ports.length > 0 && (
          <a className="ports-full-link" href={`/devices/${result.device_id}/ports`}
            onClick={(event) => {
              if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
              event.preventDefault()
              onOpenFull()
            }}>Open ports page</a>
        )}
      </div>
      {tone
        ? <Banner tone={tone}>{result.reason}</Banner>
        : (result.state !== 'ok' || result.ports.length === 0 || result.paused) && <p className="ports-note">{result.reason}</p>}
    </div>
  )
}

function FrontPanel({ ports, selected, highlighted, onSelect, onHover, onActive, custom }: {
  ports: SwitchPort[]
  selected: string | null
  highlighted: string | null
  onSelect: (key: string | null) => void
  onHover: (key: string | null) => void
  onActive: (key: string | null) => void
  custom: boolean
}) {
  const base = useId()
  const [cursor, setCursor] = useState(0)
  const [focused, setFocused] = useState(false)
  const at = Math.min(cursor, ports.length - 1)
  const idOf = (index: number) => `${base}-port-${index}`
  const move = (index: number) => {
    setCursor(index)
    onActive(ports[index].key)
    document.getElementById(idOf(index))?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  }
  const onKeyDown = (event: ReactKeyboardEvent) => {
    const last = ports.length - 1
    switch (event.key) {
      case 'ArrowRight': case 'ArrowDown': move(Math.min(last, at + 1)); break
      case 'ArrowLeft': case 'ArrowUp': move(Math.max(0, at - 1)); break
      case 'Home': move(0); break
      case 'End': move(last); break
      case 'Enter': case ' ': {
        const key = ports[at].key
        onSelect(selected === key ? null : key)
        break
      }
      default: return
    }
    event.preventDefault()
  }
  return (
    <figure className="ports-figure">
      <div
        className="ports-panel"
        role="listbox"
        aria-label="Ports"
        aria-describedby={`${base}-caption`}
        tabIndex={0}
        aria-activedescendant={focused ? idOf(at) : undefined}
        onKeyDown={onKeyDown}
        onFocus={() => { setFocused(true); onActive(ports[at].key) }}
        onBlur={() => { setFocused(false); onActive(null) }}
      >
        {ports.map((port, index) => (
          <div
            key={port.key}
            id={idOf(index)}
            role="option"
            aria-selected={selected === port.key}
            aria-label={portLabel(port)}
            className="ports-port"
            data-link={port.link}
            data-selected={selected === port.key || undefined}
            data-highlight={highlighted === port.key || undefined}
            data-cursor={(focused && index === at) || undefined}
            onMouseEnter={() => onHover(port.key)}
            onMouseLeave={() => onHover(null)}
            onClick={() => { setCursor(index); onSelect(selected === port.key ? null : port.key) }}
          >
            <span className="ports-port-wan" aria-hidden>
              {port.wan ? 'WAN' : ''}{port.upstream && <span className="ports-port-up" title="Towards the internet">{'\u2191'}</span>}
            </span>
            <span className="ports-port-box" aria-hidden />
            <span className="ports-port-name" aria-hidden>{port.name}</span>
          </div>
        ))}
      </div>
      <figcaption id={`${base}-caption`} className="ports-caption">
        {custom ? 'Schematic: order set on this controller, not physical position' : 'Schematic: order by name, not physical position'}
      </figcaption>
    </figure>
  )
}

/** One line listing only the states present. */
function Legend({ ports }: { ports: SwitchPort[] }) {
  const present = LINK_ORDER.filter((link) => ports.some((p) => p.link === link))
  return (
    <ul className="ports-legend" aria-label="Legend">
      {present.map((link) => (
        <li key={link}><span className="ports-legend-mark" data-link={link} aria-hidden />{LINK_WORD[link]}</li>
      ))}
    </ul>
  )
}

function OrderNote({ result, canOrder, editing, onEdit, editButton }: {
  result: SwitchPortsResult; canOrder: boolean; editing: boolean; onEdit: () => void
  editButton: Ref<HTMLButtonElement>
}) {
  const { order } = result
  return (
    <div className="ports-order-note">
      {order.error && <Banner tone="warning">The saved port order cannot be read ({order.error}); ports are shown in name order. Saving an order replaces it.</Banner>}
      {order.custom && (
        <p className="ports-note">
          Order set by {order.changed_by || 'an account'}
          {order.changed_at ? <>, <Age seconds={order.changed_at} /></> : null}. Saved on this controller only; the router is not changed.
          {order.missing.length > 0 && <> The saved order names {order.missing.join(', ')}, which this switch no longer has; new ports follow the ordered ones.</>}
        </p>
      )}
      {canOrder && !editing && result.ports.length > 1 && (
        <Button ref={editButton} onClick={onEdit}>Change port order</Button>
      )}
    </div>
  )
}

/** The owner's correction of the drawing's order. Saved on the controller and audited; never sent to a router. */
function OrderEditor({ deviceID, result, onDone, onConflict }: {
  deviceID: number; result: SwitchPortsResult; onDone: (saved: boolean) => void
  /** Another save got there first: the parent reloads, resolving true once the current order is shown. */
  onConflict: () => Promise<boolean>
}) {
  const [keys, setKeys] = useState(() => result.ports.map((p) => p.key))
  // The revision the draft was made against. A background refresh must not move it, or a save would silently
  // replace an order someone else saved meanwhile.
  const [revision] = useState(result.order.revision)
  // The device the draft was made for: an ID since given to another device must not receive it.
  const [device] = useState(result.device_mac)
  const replaced = result.device_mac !== device
  // A refused save or reset: what the owner asked for, and whether the order now saved has been loaded to show.
  const [conflict, setConflict] = useState<{ op: 'save' | 'reset'; state: 'loading' | 'shown' | 'failed' } | null>(null)
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const list = useRef<HTMLOListElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const byKey = useMemo(() => new Map(result.ports.map((p) => [p.key, p])), [result.ports])
  const headingID = useId()
  useEffect(() => { heading.current?.focus() }, [])
  const reload = (op: 'save' | 'reset') => {
    setConflict({ op, state: 'loading' })
    onConflict().then((ok) => setConflict((c) => c && { ...c, state: ok ? 'shown' : 'failed' }))
  }
  const onKeyDown = (e: ReactKeyboardEvent<HTMLElement>) => {
    // Escape closes the editor first, not the panel it is in.
    if (e.key !== 'Escape' || saving) return
    e.preventDefault()
    e.stopPropagation()
    onDone(false)
  }
  const shift = (index: number, by: -1 | 1) => {
    const next = keys.slice()
    const [moved] = next.splice(index, 1)
    next.splice(index + by, 0, moved)
    setKeys(next)
    // Focus follows the moved port, so repeated presses keep moving it.
    requestAnimationFrame(() => {
      const own = (dir: string) => list.current?.querySelector<HTMLButtonElement>(`[data-focus="${CSS.escape(`${dir}:${moved}`)}"]`)
      const target = own(by < 0 ? 'up' : 'down')
      ;(target && !target.disabled ? target : own(by < 0 ? 'down' : 'up'))?.focus()
    })
  }
  const save = (order: string[], against = revision) => {
    setSaving(true)
    setMessage(null)
    api.setPortOrder(deviceID, order, against, device).then(() => onDone(true)).catch((e: unknown) => {
      setSaving(false)
      if (e instanceof ApiError && e.status === 409) {
        reload(order.length === 0 ? 'reset' : 'save')
        return
      }
      setMessage(e instanceof ApiError || e instanceof Error ? e.message : String(e))
    })
  }
  return (
    <section className="ports-editor" aria-labelledby={headingID} onKeyDown={onKeyDown}>
      <h3 id={headingID} ref={heading} tabIndex={-1} className="panel-section-title">Port order</h3>
      <p className="ports-note">
        Put the ports in the order they are on the case. This is saved on this controller and recorded in the audit log;
        nothing is sent to the router.
      </p>
      <ol ref={list} className="ports-editor-list">
        {keys.map((key, index) => (
          <li key={key}>
            <span className="ports-editor-name">{byKey.get(key)?.name ?? key}{byKey.get(key)?.wan ? ' (WAN)' : ''}</span>
            <Button aria-label={`Move ${byKey.get(key)?.name ?? key} earlier`} data-focus={`up:${key}`}
              disabled={saving || index === 0} onClick={() => shift(index, -1)}>Earlier</Button>
            <Button aria-label={`Move ${byKey.get(key)?.name ?? key} later`} data-focus={`down:${key}`}
              disabled={saving || index === keys.length - 1} onClick={() => shift(index, 1)}>Later</Button>
          </li>
        ))}
      </ol>
      {message && <div role="alert"><Banner tone="critical">{message}</Banner></div>}
      {replaced ? (
        <div className="ports-editor-conflict" role="status">
          <p className="ports-note">
            This device was removed and another took its place since the editor was opened. Nothing was saved; cancel
            and review the new device's ports.
          </p>
        </div>
      ) : conflict && (
        <div className="ports-editor-conflict" role="status">
          {conflict.state === 'loading' && (
            <p className="ports-note">Someone else changed the port order meanwhile; nothing was saved. Loading the order now saved…</p>
          )}
          {conflict.state === 'failed' && (
            <>
              <p className="ports-note">Someone else changed the port order meanwhile; nothing was saved. The order now saved could not be loaded.</p>
              <Button onClick={() => reload(conflict.op)}>Load it again</Button>
            </>
          )}
          {conflict.state === 'shown' && (
            <>
              <p className="ports-note">
                Someone else changed the port order meanwhile; nothing was saved. The order now saved is{' '}
                {result.ports.map((p) => p.name).join(', ')}{result.order.custom ? '' : ' (name order)'}.{' '}
                {conflict.op === 'save'
                  ? 'Replace it with yours, or cancel to keep it.'
                  : result.order.custom ? 'Reset it to name order anyway, or cancel to keep it.' : 'It is already in name order.'}
              </p>
              {(conflict.op === 'save' || result.order.custom) && (
                <Button disabled={saving} onClick={() => {
                  const op = conflict.op
                  setConflict(null)
                  save(op === 'reset' ? [] : keys, result.order.revision)
                }}>
                  {conflict.op === 'reset' ? 'Reset to name order anyway' : 'Replace with my order'}
                </Button>
              )}
            </>
          )}
        </div>
      )}
      <div className="ports-editor-actions">
        <Button kind="primary" disabled={saving || conflict != null || replaced} onClick={() => save(keys)}>Save order</Button>
        <Button disabled={saving} onClick={() => onDone(false)}>Cancel</Button>
        {result.order.custom && <Button disabled={saving || conflict != null || replaced} onClick={() => save([])}>Reset to name order</Button>}
      </div>
    </section>
  )
}

function PortTable({ ports, swconfig, filter, onFilter, selected, highlighted, onSelect, onHover, onViewTraffic }: {
  ports: SwitchPort[]
  /** A swconfig switch: no port has an interface, traffic or neighbours of its own. */
  swconfig: boolean
  filter: Link | null
  onFilter: (link: Link | null) => void
  selected: string | null
  highlighted: string | null
  onSelect: (key: string | null) => void
  onHover: (key: string | null) => void
  /** Moves to the selected port's 24-hour chart below the table. */
  onViewTraffic: () => void
}) {
  // Link up and No link always; the other states only when a port has them, or while that filter is on (a refresh
  // can empty it, and the table must never stay filtered by a chip that is gone).
  const chips = LINK_ORDER.filter((link) => link === 'up' || link === 'down' || link === filter || ports.some((p) => p.link === link))
  const shown = filter ? ports.filter((p) => p.link === filter) : ports
  const chipGroup = useRef<HTMLDivElement>(null)
  const body = useRef<HTMLTableSectionElement>(null)
  // The table is one tab stop, as DataGrid's is: Up and Down move between rows, Left and Right reach a row's controls.
  const [cursor, setCursor] = useState(0)
  const at = Math.min(cursor, Math.max(0, shown.length - 1))
  const selectedIndex = shown.findIndex((p) => p.key === selected)
  useEffect(() => { if (selectedIndex >= 0) setCursor(selectedIndex) }, [selectedIndex])
  useLayoutEffect(() => {
    body.current?.querySelectorAll<HTMLElement>('button, a[href], [tabindex]:not(tr)').forEach((el) => {
      if (el.tabIndex !== -1) el.tabIndex = -1
    })
  })
  const focusRow = (index: number) => {
    const next = Math.max(0, Math.min(shown.length - 1, index))
    setCursor(next)
    body.current?.querySelector<HTMLElement>(`tr[data-index="${next}"]`)?.focus()
  }
  const onBodyKeyDown = (event: ReactKeyboardEvent<HTMLTableSectionElement>) => {
    const target = event.target as HTMLElement
    const row = target.closest<HTMLTableRowElement>('tr[data-index]')
    if (!row) return
    const index = Number(row.dataset.index)
    if (event.key === 'Escape' && target !== row) {
      event.preventDefault()
      event.stopPropagation()
      row.focus()
      return
    }
    const jump: Record<string, number> = { ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: shown.length - 1 }
    if (event.key in jump) {
      event.preventDefault()
      focusRow(jump[event.key])
      return
    }
    if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') {
      const controls = Array.from(row.querySelectorAll<HTMLElement>('button, a[href]')).filter((el) => !el.hasAttribute('disabled'))
      const next = controls.indexOf(target) + (event.key === 'ArrowRight' ? 1 : -1)
      event.preventDefault()
      if (next < 0) row.focus()
      else controls[next]?.focus()
      return
    }
    if (target === row && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault()
      const key = shown[index].key
      onSelect(selected === key ? null : key)
    }
  }
  const showAll = () => {
    const was = filter
    onFilter(null)
    // The button removes itself: focus goes back to the chip that was on.
    requestAnimationFrame(() => chipGroup.current?.querySelector<HTMLButtonElement>(`[data-link="${was}"]`)?.focus())
  }
  // A column no port can fill for the same reason (a swconfig switch has no per-port interface, so no neighbours and
  // no rates) is said once above the table rather than as an Unknown in every row.
  const sameReason = (reasonOf: (p: SwitchPort) => string | undefined, known: (p: SwitchPort) => boolean) => {
    const first = reasonOf(ports[0])
    return first && ports.every((p) => !known(p) && reasonOf(p) === first) ? first : null
  }
  const noNeighbours = sameReason((p) => p.connected_reason, (p) => p.connected_to.length > 0)
  const noRates = sameReason((p) => p.rate_reason, (p) => p.rx_rate != null || p.tx_rate != null || p.trend.length > 0)
  const columns = 2 + (noNeighbours ? 0 : 1) + (noRates ? 0 : 3)
  return (
    <div className="ports-table-block">
      <div className="ports-chips-row">
        <div className="ports-chips" role="group" aria-label="Filter table" ref={chipGroup}>
          {chips.map((link) => {
            const count = ports.filter((p) => p.link === link).length
            return (
              <button key={link} type="button" className="ports-chip" aria-pressed={filter === link} data-link={link}
                onClick={() => onFilter(filter === link ? null : link)}>
                {LINK_WORD[link]} <span className="ports-chip-count">{count}</span>
              </button>
            )
          })}
        </div>
        {filter && <button type="button" className="ports-show-all" onClick={showAll}>Show all ports</button>}
      </div>
      {swconfig && noNeighbours && noRates
        ? <p className="ports-note">Port interfaces, traffic and connected devices are not known. This switch only reports link status for individual ports.</p>
        : (noNeighbours || noRates) && (
          <ul className="ports-table-notes">
            {noNeighbours && <li>{noNeighbours}</li>}
            {noRates && <li>Receive and transmit are unknown. {noRates}</li>}
          </ul>
        )}
      <div className="ports-table-scroll">
        <table className="ports-table">
          <thead>
            <tr>
              <th scope="col">Port</th>
              <th scope="col">State</th>
              {!noNeighbours && <th scope="col">Connected to</th>}
              {!noRates && <>
                <th scope="col" className="num">Receive</th>
                <th scope="col" className="num">Transmit</th>
                <th scope="col">24 h</th>
              </>}
            </tr>
          </thead>
          <tbody ref={body} onKeyDown={onBodyKeyDown}>
            {shown.length === 0 && (
              <tr><td colSpan={columns} className="ports-note">No port is in this state.</td></tr>
            )}
            {shown.map((port, index) => (
              <tr
                key={port.key}
                data-index={index}
                tabIndex={index === at ? 0 : -1}
                aria-label={portLabel(port)}
                data-selected={selected === port.key || undefined}
                data-highlight={highlighted === port.key || undefined}
                onMouseEnter={() => onHover(port.key)}
                onMouseLeave={() => onHover(null)}
                onFocus={() => { setCursor(index); onHover(port.key) }}
                onBlur={() => onHover(null)}
              >
                <th scope="row" data-label="Port">
                  <button type="button" className="ports-row-button" aria-pressed={selected === port.key}
                    onClick={() => onSelect(selected === port.key ? null : port.key)}>
                    {port.name}
                  </button>
                  {port.wan && <small>WAN</small>}
                  {port.upstream && <small>Towards the internet</small>}
                  {port.bridge && <small>{port.bridge}</small>}
                  {selected === port.key && !noRates && (
                    <button type="button" className="ports-view-traffic" onClick={onViewTraffic}>View traffic</button>
                  )}
                </th>
                <td data-label="State">
                  {port.link === 'unknown'
                    ? <Unknown label="Unknown" why={port.link_reason || 'The router did not report this port\u2019s link state.'} />
                    : LINK_WORD[port.link]}
                  {port.link !== 'unknown' && port.link_reason && <small>{port.link_reason}</small>}
                  {port.stp_state && <small>Spanning tree: {port.stp_state}</small>}
                </td>
                {!noNeighbours && <td data-label="Connected to"><ConnectedTo port={port} /></td>}
                {!noRates && <>
                  <td data-label="Receive" data-rate className="num">{portRate(port.rx_rate, port)}</td>
                  <td data-label="Transmit" data-rate className="num">{portRate(port.tx_rate, port)}</td>
                  <td data-label="24 h" data-rate><PortTrend port={port} /></td>
                </>}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

function portRate(value: number | null, port: SwitchPort) {
  if (value != null) return rate(value, 'B/s')
  return <Unknown why={port.rate_reason || 'No rate is recorded for this port.'} />
}

function ConnectedTo({ port }: { port: SwitchPort }) {
  if (port.connected_to.length === 0) {
    if (port.connected_reason) return <Unknown why={port.connected_reason} />
    return <span className="ports-muted">Nothing seen</span>
  }
  return (
    <>
      <ul className="ports-connected">
        {port.connected_to.map((n) => (
          <li key={n.node}>
            {n.label}
            {n.kind === 'client' && n.mac && n.label !== n.mac && <small>{n.mac}</small>}
          </li>
        ))}
      </ul>
      {/* Retained from an earlier read: said beside the names, so they do not read as current. */}
      {port.connected_reason && <small>{port.connected_reason}</small>}
    </>
  )
}

const TREND_STEP = 300

/**
 * Receive plus transmit over the same 24 hours and 5-minute grid as the detail chart, so one line says how busy the
 * port was and when; a bucket with no reading, or missing either direction, is left empty rather than bridged,
 * including at either end, so a short run of readings does not stretch across the whole row.
 */
function PortTrend({ port }: { port: SwitchPort }) {
  const values = useMemo(() => {
    if (port.trend.length === 0) return []
    const byBucket = new Map(port.trend.map((pt) => [Math.floor(pt.ts / TREND_STEP), pt]))
    const last = Math.floor(Date.now() / 1000 / TREND_STEP)
    const first = last - 86_400 / TREND_STEP + 1
    const out: Array<number | null> = []
    for (let b = first; b <= last; b++) {
      const pt = byBucket.get(b)
      out.push(pt && pt.rx != null && pt.tx != null ? pt.rx + pt.tx : null)
    }
    return out.some((v) => v != null) ? out : []
  }, [port.trend])
  return (
    <Trend
      values={values}
      label={({ min, max }) => `${port.name} traffic over 24 hours, receive plus transmit, from ${rate(min, 'B/s')} to ${rate(max, 'B/s')}`}
      empty={<Unknown why={port.rate_reason || 'No rate is recorded for this port.'} />}
    />
  )
}

/** The selected port's 24 h receive and transmit, under the table. */
function PortChart({ port, ref }: { port: SwitchPort; ref?: Ref<HTMLElement> }) {
  const to = Math.floor(Date.now() / 1000)
  const window: [number, number] = [to - 86_400, to]
  const points = (direction: 'rx' | 'tx') => alignChartPoints(
    port.trend.filter((pt) => pt[direction] != null).map((pt) => ({ ts: pt.ts, avg: pt[direction]!, min: pt[direction]!, max: pt[direction]!, cnt: 1 })),
    window, '5m')
  const plot = (direction: 'rx' | 'tx', word: string) => (
    <TimeChart points={points(direction)} label={`${port.name} ${word.toLowerCase()}`} format={(v) => rate(v, 'B/s')}
      height={140} floor="zero" window={window} note={`${word} · 5-minute averages`}
      summary={`${port.name} ${word.toLowerCase()} over the last 24 hours, as 5-minute averages.`} />
  )
  return (
    <section ref={ref} tabIndex={-1} className="ports-chart" aria-label={`${port.name} over 24 hours`}>
      <h3 className="panel-section-title">{port.name}: last 24 hours</h3>
      {/* The latest rates, which the narrow card rows leave out. */}
      <p className="ports-note">
        Latest receive {port.rx_rate != null ? rate(port.rx_rate, 'B/s') : 'unknown'}, transmit{' '}
        {port.tx_rate != null ? rate(port.tx_rate, 'B/s') : 'unknown'}
        {port.rx_rate == null || port.tx_rate == null ? `. ${port.rate_reason || 'No rate is recorded for this port.'}` : '.'}
      </p>
      {(port.rx_bytes != null || port.tx_bytes != null) && (
        <p className="ports-note">
          Counted since the router last reset its counters: received {port.rx_bytes != null ? volume(port.rx_bytes) : 'not known'},
          sent {port.tx_bytes != null ? volume(port.tx_bytes) : 'not known'}.
        </p>
      )}
      {port.trend.length > 0 && (
        <>
          <h4 className="ports-chart-title">Receive</h4>
          {plot('rx', 'Receive')}
          <h4 className="ports-chart-title">Transmit</h4>
          {plot('tx', 'Transmit')}
        </>
      )}
    </section>
  )
}
